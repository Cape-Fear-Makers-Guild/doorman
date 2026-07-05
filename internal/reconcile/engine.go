// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package reconcile contains the desired-state engine: it reads entitlement from
// Wix and converges Google Workspace + UniFi Access to match. Every pass is
// idempotent and isolates per-member failures so one bad member never aborts the cycle.
package reconcile

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/onboarding"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/unifi"
	"github.com/cfmakers/doorman/internal/wix"
	admin "google.golang.org/api/admin/directory/v1"
)

// Consumer-defined interfaces keep the engine decoupled from the concrete clients
// and trivially fakeable in tests.

// WixClient reads entitlement from Wix.
type WixClient interface {
	ListEntitlementOrders(ctx context.Context) ([]domain.Order, error)
	GetMember(ctx context.Context, memberID string) (wix.Member, error)
}

// Directory is the Google Workspace surface the engine needs.
type Directory interface {
	CreateUser(ctx context.Context, first, last, email, tempPassword, recoveryEmail string) (string, error)
	SetPassword(ctx context.Context, email, password string) error
	SuspendUser(ctx context.Context, email string) error
	Reactivate(ctx context.Context, email string) error
	UserExists(ctx context.Context, email string) (bool, error)
	// LookupUserID returns the immutable id for an email; used to adopt an existing
	// account after CreateUser returns a 409 conflict.
	LookupUserID(ctx context.Context, email string) (string, error)
	// ListUsers returns every domain user; used only by the read-only dashboard
	// snapshot step, never during provisioning/deprovisioning.
	ListUsers(ctx context.Context) ([]*admin.User, error)
}

// Mailer delivers the welcome email.
type Mailer interface {
	SendWelcome(ctx context.Context, toPersonal, username, tempPassword string) error
}

// DoorAccess is the UniFi Access surface the engine needs.
type DoorAccess interface {
	CreateUser(ctx context.Context, first, last, email string) (string, error)
	AssignPolicy(ctx context.Context, userID, policyID string) error
	Deactivate(ctx context.Context, userID string) error
	Reactivate(ctx context.Context, userID string) error
	// FindUserByEmail returns the id of a door user by email and whether one was
	// found; used to adopt an existing account after CreateUser returns a conflict.
	FindUserByEmail(ctx context.Context, email string) (string, bool, error)
	// ListUsers returns every door user; used only by the read-only dashboard
	// snapshot step, never during provisioning/deprovisioning.
	ListUsers(ctx context.Context) ([]unifi.User, error)
}

// Options configures an Engine.
type Options struct {
	WorkspaceDomain    string
	BaseAccessPolicyID string
	DryRun             bool
	Now                func() time.Time // injectable clock; defaults to time.Now

	// WorkspaceAdminEmail is the impersonated automation account (GOOGLE_IMPERSONATE).
	// The dashboard snapshot step excludes it from "orphan Google account" findings,
	// since it legitimately has no members row.
	WorkspaceAdminEmail string
	// EndingSoonDays is how many days out a CANCELED-but-still-entitled Wix order
	// is flagged as "ending soon" on the dashboard. Defaults to 14.
	EndingSoonDays int
}

// Engine performs reconcile passes.
type Engine struct {
	wix   WixClient
	dir   Directory
	mail  Mailer
	door  DoorAccess
	store store.Store
	log   *slog.Logger
	opt   Options
}

// New builds an Engine. A nil logger defaults to slog.Default; a nil clock defaults
// to time.Now.
func New(w WixClient, dir Directory, mail Mailer, door DoorAccess, st store.Store, log *slog.Logger, opt Options) *Engine {
	if log == nil {
		log = slog.Default()
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.EndingSoonDays <= 0 {
		opt.EndingSoonDays = 14
	}
	return &Engine{wix: w, dir: dir, mail: mail, door: door, store: st, log: log, opt: opt}
}

// Summary reports the outcome of a single reconcile pass.
type Summary struct {
	Entitled    int
	Provisioned int
	Reactivated int
	Suspended   int
	WelcomeSent int
	Errors      int
	Duration    time.Duration
}

// ReconcileOnce runs one full pass: provision/reactivate everyone entitled,
// deprovision Wix-managed actives no longer entitled, and retry pending welcomes.
func (e *Engine) ReconcileOnce(ctx context.Context) (Summary, error) {
	start := e.opt.Now()
	var sum Summary

	orders, err := retry(ctx, e.log, "wix.ListEntitlementOrders", func() ([]domain.Order, error) {
		return e.wix.ListEntitlementOrders(ctx)
	})
	if err != nil {
		return sum, err // can't reconcile without the source of truth
	}
	entitled := EntitledBuyers(orders, e.opt.Now())
	sum.Entitled = len(entitled)

	planByBuyer := planNameByBuyer(orders)

	// 1. provision / reactivate everyone entitled
	for wixID := range entitled {
		row, err := e.store.GetByWixID(ctx, wixID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			if e.provisionNew(ctx, wixID, planByBuyer[wixID], &sum) {
				sum.Provisioned++
			} else {
				sum.Errors++
			}
		case err != nil:
			e.log.Error("lookup failed", "wix_member_id", wixID, "err", err)
			sum.Errors++
		case row.Status == domain.StatusMemberSuspended:
			if e.reactivate(ctx, row) {
				sum.Reactivated++
			} else {
				sum.Errors++
			}
		default:
			// already active and complete; ensure any partial provisioning finishes
			if row.UnifiUserID == "" {
				e.completeUnifi(ctx, row, &sum)
			}
		}
	}

	// 2. deprovision wix-managed actives no longer entitled.
	// ListManagedActive("wix") structurally excludes manual rows (PLAN §11).
	actives, err := e.store.ListManagedActive(ctx, domain.ManagedByWix)
	if err != nil {
		e.log.Error("list managed active failed", "err", err)
		sum.Errors++
	}
	for _, row := range actives {
		if _, ok := entitled[row.WixMemberID]; !ok {
			if e.deprovision(ctx, row) {
				sum.Suspended++
			} else {
				sum.Errors++
			}
		}
	}

	// 3. retry any pending welcome emails (delivery failed or was deferred).
	e.retryWelcomes(ctx, &sum)

	// 4. refresh the cached cross-system status for the web dashboard. Entirely
	// read-only against Wix/Google/UniFi; skipped in dry-run so a debugging pass
	// never touches the live dashboard cache.
	if !e.opt.DryRun {
		e.snapshot(ctx, orders, &sum)
	}

	sum.Duration = e.opt.Now().Sub(start)
	e.log.Info("reconcile complete",
		"entitled", sum.Entitled, "provisioned", sum.Provisioned,
		"reactivated", sum.Reactivated, "suspended", sum.Suspended,
		"welcome_sent", sum.WelcomeSent, "errors", sum.Errors,
		"duration", sum.Duration.String(), "dry_run", e.opt.DryRun)

	if err := e.store.SaveReconcileRun(ctx, domain.ReconcileRun{
		StartedAt: start, Duration: sum.Duration, Entitled: sum.Entitled,
		Provisioned: sum.Provisioned, Reactivated: sum.Reactivated, Suspended: sum.Suspended,
		WelcomeSent: sum.WelcomeSent, Errors: sum.Errors, DryRun: e.opt.DryRun,
	}); err != nil {
		e.log.Error("save reconcile run history failed", "err", err)
	}
	return sum, nil
}

// provisionNew creates a brand-new member across Google + UniFi + welcome email.
// Order matters for safe partial failure (PLAN §8.3): the row is persisted right
// after the Google account exists so a later crash leaves a recoverable state.
// Returns true on success.
func (e *Engine) provisionNew(ctx context.Context, wixID, planName string, sum *Summary) bool {
	wm, err := retry(ctx, e.log, "wix.GetMember", func() (wix.Member, error) {
		return e.wix.GetMember(ctx, wixID)
	})
	if err != nil {
		e.log.Error("get wix member failed", "wix_member_id", wixID, "err", err)
		return false
	}

	email, err := PickUsername(ctx, wm.FirstName, wm.LastName, e.opt.WorkspaceDomain, e.dir.UserExists)
	if err != nil {
		e.log.Error("pick username failed", "wix_member_id", wixID, "err", err)
		return false
	}
	personal := wm.PersonalEmail()
	tempPW := onboarding.GenerateRandomPassword()

	if e.opt.DryRun {
		e.log.Info("DRY RUN would provision", "wix_member_id", wixID, "email", email, "personal", personal)
		return true
	}

	// Google first; persist immediately after so a crash can't orphan the account.
	googleID, err := e.createGoogleUser(ctx, wm.FirstName, wm.LastName, email, tempPW, personal)
	if err != nil {
		e.log.Error("create google user failed", "email", email, "err", err)
		return false
	}

	row := &domain.Member{
		WixMemberID:   wixID,
		GoogleEmail:   email,
		GoogleUserID:  googleID,
		FirstName:     wm.FirstName,
		LastName:      wm.LastName,
		PersonalEmail: personal,
		PlanName:      planName,
		ManagedBy:     domain.ManagedByWix,
		Status:        domain.StatusMemberActive,
		WelcomeSent:   false,
	}
	if err := e.store.Upsert(ctx, row); err != nil {
		e.log.Error("persist new member failed", "email", email, "err", err)
		return false
	}

	// UniFi side; recoverable next cycle if it fails (row already exists).
	e.completeUnifi(ctx, row, sum)

	// Welcome email; on failure leave welcome_sent=0 for the retry path.
	if e.sendWelcome(ctx, row, email, tempPW) {
		sum.WelcomeSent++
	}
	return true
}

// createGoogleUser creates the Workspace account, adopting an existing one on a 409
// conflict. A conflict means a prior create already succeeded server-side but its
// response was lost; without adoption the retry fails, no row is stored, and the
// next pass provisions a fresh username (jsmith2) — orphaning the first account.
func (e *Engine) createGoogleUser(ctx context.Context, first, last, email, tempPW, personal string) (string, error) {
	id, err := retry(ctx, e.log, "google.CreateUser", func() (string, error) {
		return e.dir.CreateUser(ctx, first, last, email, tempPW, personal)
	})
	if err == nil {
		return id, nil
	}
	if !isConflict(err) {
		return "", err
	}
	existing, lookErr := e.dir.LookupUserID(ctx, email)
	if lookErr != nil {
		return "", fmt.Errorf("adopt google user %s after create conflict: %w", email, lookErr)
	}
	e.log.Warn("adopted existing google account after create conflict",
		"email", email, "google_user_id", existing)
	return existing, nil
}

// createUnifiUser creates the door user, adopting an existing one on a conflict —
// same lost-response hazard as createGoogleUser. Adoption keys on the personal
// email; a member without one (manual, no --personal-email) cannot be adopted and
// the conflict surfaces as an error.
func (e *Engine) createUnifiUser(ctx context.Context, first, last, email string) (string, error) {
	id, err := retry(ctx, e.log, "unifi.CreateUser", func() (string, error) {
		return e.door.CreateUser(ctx, first, last, email)
	})
	if err == nil {
		return id, nil
	}
	if !isConflict(err) {
		return "", err
	}
	existing, found, lookErr := e.door.FindUserByEmail(ctx, email)
	if lookErr != nil {
		return "", fmt.Errorf("adopt unifi user %q after create conflict: %w", email, lookErr)
	}
	if !found {
		return "", fmt.Errorf("unifi create conflict for %q but no matching user found: %w", email, err)
	}
	e.log.Warn("adopted existing unifi account after create conflict",
		"email", email, "unifi_user_id", existing)
	return existing, nil
}

// completeUnifi creates + policies the UniFi door user for a row that lacks one.
// The door user's email is the member's personal email, not their Google/org
// address: it's the one Wix carries, it's what the audit/dashboard cross-reference
// matches on (an org-domain UniFi email is treated as stale/unmatchable), and it
// avoids exposing the org address on a physical door PIN/NFC credential. If
// PersonalEmail is empty (e.g. a manual member added with no --personal-email),
// the UniFi user is simply created with no email — better to surface that as a
// "no email" finding than to paper over it with the org address.
func (e *Engine) completeUnifi(ctx context.Context, row *domain.Member, sum *Summary) {
	if e.opt.DryRun {
		e.log.Info("DRY RUN would create unifi user", "email", row.GoogleEmail)
		return
	}
	unifiID, err := e.createUnifiUser(ctx, row.FirstName, row.LastName, row.PersonalEmail)
	if err != nil {
		e.log.Error("create unifi user failed", "email", row.GoogleEmail, "err", err)
		sum.Errors++
		return
	}
	if err := e.door.AssignPolicy(ctx, unifiID, e.opt.BaseAccessPolicyID); err != nil {
		e.log.Error("assign unifi policy failed", "email", row.GoogleEmail, "err", err)
		sum.Errors++
		// fall through to persist the id so we don't recreate the user next cycle
	}
	row.UnifiUserID = unifiID
	if err := e.store.Upsert(ctx, row); err != nil {
		e.log.Error("persist unifi id failed", "email", row.GoogleEmail, "err", err)
		sum.Errors++
	}
}

// sendWelcome sends the welcome email and marks it sent on success.
func (e *Engine) sendWelcome(ctx context.Context, row *domain.Member, username, tempPW string) bool {
	if err := e.mail.SendWelcome(ctx, row.PersonalEmail, username, tempPW); err != nil {
		e.log.Warn("welcome email failed; will retry", "email", row.GoogleEmail, "err", err)
		return false
	}
	if err := e.store.MarkWelcomeSent(ctx, row.ID); err != nil {
		e.log.Error("mark welcome sent failed", "email", row.GoogleEmail, "err", err)
		return false
	}
	return true
}

// reactivate brings a suspended member back. Returns true on success.
func (e *Engine) reactivate(ctx context.Context, row *domain.Member) bool {
	if e.opt.DryRun {
		e.log.Info("DRY RUN would reactivate", "email", row.GoogleEmail)
		return true
	}
	if err := retryErr(ctx, e.log, "google.Reactivate", func() error {
		return e.dir.Reactivate(ctx, row.GoogleEmail)
	}); err != nil {
		e.log.Error("reactivate google failed", "email", row.GoogleEmail, "err", err)
		return false
	}
	if row.UnifiUserID != "" {
		if err := retryErr(ctx, e.log, "unifi.Reactivate", func() error {
			return e.door.Reactivate(ctx, row.UnifiUserID)
		}); err != nil {
			e.log.Error("reactivate unifi failed", "email", row.GoogleEmail, "err", err)
			return false
		}
	}
	if err := e.store.SetStatus(ctx, row.ID, domain.StatusMemberActive); err != nil {
		e.log.Error("set status active failed", "email", row.GoogleEmail, "err", err)
		return false
	}
	return true
}

// deprovision suspends (never deletes — PLAN §7) a member across both systems.
func (e *Engine) deprovision(ctx context.Context, row *domain.Member) bool {
	if e.opt.DryRun {
		e.log.Info("DRY RUN would deprovision", "email", row.GoogleEmail)
		return true
	}
	if err := retryErr(ctx, e.log, "google.SuspendUser", func() error {
		return e.dir.SuspendUser(ctx, row.GoogleEmail)
	}); err != nil {
		e.log.Error("suspend google failed", "email", row.GoogleEmail, "err", err)
		return false
	}
	if row.UnifiUserID != "" {
		if err := retryErr(ctx, e.log, "unifi.Deactivate", func() error {
			return e.door.Deactivate(ctx, row.UnifiUserID)
		}); err != nil {
			e.log.Error("deactivate unifi failed", "email", row.GoogleEmail, "err", err)
			return false
		}
	}
	if err := e.store.SetStatus(ctx, row.ID, domain.StatusMemberSuspended); err != nil {
		e.log.Error("set status suspended failed", "email", row.GoogleEmail, "err", err)
		return false
	}
	return true
}

// retryWelcomes resets the password and re-sends for any active row still pending.
func (e *Engine) retryWelcomes(ctx context.Context, sum *Summary) {
	pending, err := e.store.ListWelcomePending(ctx)
	if err != nil {
		e.log.Error("list welcome pending failed", "err", err)
		sum.Errors++
		return
	}
	for _, row := range pending {
		if e.opt.DryRun {
			e.log.Info("DRY RUN would resend welcome", "email", row.GoogleEmail)
			continue
		}
		// the original temp password is gone (never persisted) → reset to a fresh one.
		fresh := onboarding.GenerateRandomPassword()
		if err := e.dir.SetPassword(ctx, row.GoogleEmail, fresh); err != nil {
			e.log.Error("reset password for welcome retry failed", "email", row.GoogleEmail, "err", err)
			sum.Errors++
			continue
		}
		if e.sendWelcome(ctx, row, row.GoogleEmail, fresh) {
			sum.WelcomeSent++
		}
	}
}

func planNameByBuyer(orders []domain.Order) map[string]string {
	out := make(map[string]string)
	for _, o := range orders {
		if o.BuyerMemberID != "" && o.PlanName != "" {
			if _, ok := out[o.BuyerMemberID]; !ok {
				out[o.BuyerMemberID] = o.PlanName
			}
		}
	}
	return out
}
