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
	"strings"
	"time"

	"github.com/cfmakers/doorman/internal/audit"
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
	// UpdateUserEmail corrects a door user's email; used only when linking a
	// pre-existing account whose address doesn't match the member's (see
	// LinkAccounts), never during ordinary provisioning.
	UpdateUserEmail(ctx context.Context, userID, email string) error
	// ListUsers returns every door user; used only by the read-only dashboard
	// snapshot step, never during provisioning/deprovisioning.
	ListUsers(ctx context.Context) ([]unifi.User, error)
	// GetUser fetches a single door user by id; used only by Diagnose's
	// connectivity probe.
	GetUser(ctx context.Context, userID string) (unifi.User, error)
}

// Options configures an Engine.
type Options struct {
	WorkspaceDomain    string
	BaseAccessPolicyID string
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
	// ErrorMessages holds one human-readable line per error counted above, in the
	// order they occurred — persisted alongside the run so the dashboard can show
	// *why* a pass failed, not just how many times (issue #51).
	ErrorMessages []string
	Duration      time.Duration
}

// recordErr logs the error (as before) and also appends a display line to sum,
// so the failure text — not just a count — survives into the persisted run and
// the web dashboard. kv are additional slog-style key/value pairs for context
// (e.g. "email", row.GoogleEmail); err is always appended last, to both the log
// and the display line.
func (e *Engine) recordErr(sum *Summary, msg string, err error, kv ...any) {
	e.log.Error(msg, append(append([]any{}, kv...), "err", err)...)
	sum.Errors++
	var b strings.Builder
	b.WriteString(msg)
	for i := 0; i+1 < len(kv); i += 2 {
		fmt.Fprintf(&b, " %v=%v", kv[i], kv[i+1])
	}
	fmt.Fprintf(&b, ": %v", err)
	sum.ErrorMessages = append(sum.ErrorMessages, b.String())
}

// ReconcileOnce runs one pass. It always reads every system, refreshes the
// dashboard snapshot, and records the plan of pending actions. When apply is
// true it also performs those actions (provision/reactivate entitled, deprovision
// Wix-managed actives no longer entitled, retry pending welcomes); when false the
// pass is read-only — it mutates nothing and the recorded plan describes what a
// full pass would do. The plan is built in the same walk that applies it, so what
// the dashboard shows is exactly what an applied pass performs.
func (e *Engine) ReconcileOnce(ctx context.Context, apply bool) (Summary, error) {
	start := e.opt.Now()
	var sum Summary
	var plan []domain.PlannedAction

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
			// Label is enriched with the resolved Wix name after the snapshot; the
			// plan name is a sensible fallback if resolution fails.
			plan = append(plan, domain.PlannedAction{
				Type: domain.ActionProvision, WixMemberID: wixID, Label: planByBuyer[wixID],
				Reason: "entitled Wix member with no account yet",
			})
			if apply {
				if e.provisionNew(ctx, wixID, planByBuyer[wixID], &sum) {
					sum.Provisioned++
				}
			}
		case err != nil:
			e.recordErr(&sum, "lookup failed", err, "wix_member_id", wixID)
		case row.Status == domain.StatusMemberSuspended:
			plan = append(plan, planAction(domain.ActionReactivate, row, "entitled again; reactivate"))
			if apply {
				if e.reactivate(ctx, row, &sum) {
					sum.Reactivated++
				}
			}
		default:
			// already active and complete; ensure any partial provisioning finishes
			if row.UnifiUserID == "" {
				plan = append(plan, planAction(domain.ActionCompleteUnifi, row, "active but missing UniFi door user"))
				if apply {
					e.completeUnifi(ctx, row, &sum)
				}
			}
		}
	}

	// 2. deprovision wix-managed actives no longer entitled.
	// ListManagedActive("wix") structurally excludes manual rows (PLAN §11).
	actives, err := e.store.ListManagedActive(ctx, domain.ManagedByWix)
	if err != nil {
		e.recordErr(&sum, "list managed active failed", err)
	}
	for _, row := range actives {
		if row.SponsorID != "" {
			// Has a sponsor fallback (a Wix member also linked to a family plan
			// — see LinkExistingDependent); the cascade below decides its fate
			// from own-OR-sponsor entitlement instead of own alone.
			continue
		}
		if _, ok := entitled[row.WixMemberID]; !ok {
			plan = append(plan, planAction(domain.ActionDeprovision, row, "no longer entitled; suspend"))
			if apply {
				if e.deprovision(ctx, row, &sum) {
					sum.Suspended++
				}
			}
		}
	}

	// 2b. cascade dependents and sponsor-fallback members:
	// entitled(member) := entitled(own Wix orders, if any) OR entitled(sponsor).
	// A sponsor must be ManagedByWix (enforced at link time); a member whose
	// sponsor row is gone or no longer Wix-managed falls back to not-entitled
	// rather than being left orphaned-active (issue #57). Covers both
	// ManagedByFamily dependents (no orders of their own) and ManagedByWix
	// members that also carry a SponsorID as a fallback (LinkExistingDependent).
	familyRows, err := e.store.ListByManagedBy(ctx, domain.ManagedByFamily)
	if err != nil {
		e.recordErr(&sum, "list family dependents failed", err)
	}
	wixRows, err := e.store.ListByManagedBy(ctx, domain.ManagedByWix)
	if err != nil {
		e.recordErr(&sum, "list wix members failed", err)
	}
	cascadeRows := append([]*domain.Member{}, familyRows...)
	for _, row := range wixRows {
		if row.SponsorID != "" {
			cascadeRows = append(cascadeRows, row)
		}
	}
	for _, row := range cascadeRows {
		sponsorEntitled := false
		if row.SponsorID != "" {
			if sponsor, err := e.store.GetByID(ctx, row.SponsorID); err == nil && sponsor.ManagedBy == domain.ManagedByWix {
				_, sponsorEntitled = entitled[sponsor.WixMemberID]
			}
		}
		ownEntitled := false
		if row.ManagedBy == domain.ManagedByWix {
			_, ownEntitled = entitled[row.WixMemberID]
		}
		finalEntitled := ownEntitled || sponsorEntitled
		switch {
		case finalEntitled && row.Status == domain.StatusMemberSuspended:
			plan = append(plan, planAction(domain.ActionReactivate, row, "sponsor entitled again; reactivate"))
			if apply {
				if e.reactivate(ctx, row, &sum) {
					sum.Reactivated++
				}
			}
		case !finalEntitled && row.Status == domain.StatusMemberActive:
			plan = append(plan, planAction(domain.ActionDeprovision, row, "sponsor no longer entitled; suspend"))
			if apply {
				if e.deprovision(ctx, row, &sum) {
					sum.Suspended++
				}
			}
		}
	}

	// 3. pending welcome emails (delivery failed or was deferred).
	pending, err := e.store.ListWelcomePending(ctx)
	if err != nil {
		e.recordErr(&sum, "list welcome pending failed", err)
	}
	for _, row := range pending {
		plan = append(plan, planAction(domain.ActionResendWelcome, row, "welcome email not yet delivered"))
		if apply {
			if e.resendWelcome(ctx, row, &sum) {
				sum.WelcomeSent++
			}
		}
	}

	// 4. refresh the cached cross-system status for the web dashboard — always,
	// even on a read-only pass, since that cache is the whole point of reading.
	// Entirely read-only against Wix/Google/UniFi. Returns the resolved Wix
	// members so provision-action labels can be enriched with real names, plus
	// the entitled active rows whose UniFi door user has drifted inactive.
	unifiUsers, err := retry(ctx, e.log, "unifi.ListUsers", func() ([]unifi.User, error) {
		return e.door.ListUsers(ctx)
	})
	if err != nil {
		e.recordErr(&sum, "list unifi users failed", err)
	}
	byWixID, driftFixes, nameFixes := e.snapshot(ctx, orders, unifiUsers, &sum)
	enrichProvisionLabels(plan, byWixID)

	// 5. fix UniFi drift: an entitled, active member whose door user was left
	// deactivated by something other than reconcile (a stale link, a manual
	// change in the UniFi console) gets it restored here rather than by
	// whatever adopted the account — this is the one place that revisits an
	// already-linked UnifiUserID's live status.
	for _, row := range driftFixes {
		plan = append(plan, planAction(domain.ActionFixUnifiDrift, row, "entitled and active; UniFi door user deactivated"))
		if apply {
			if err := retryErr(ctx, e.log, "unifi.Reactivate", func() error {
				return e.door.Reactivate(ctx, row.UnifiUserID)
			}); err != nil {
				e.recordErr(&sum, "reactivate drifted unifi user failed", err, "email", row.GoogleEmail)
			} else {
				sum.Reactivated++
			}
		}
	}

	// 6. sync name from Wix: a row's name is only ever set at link/provision
	// time, so a later edit to the Wix contact — or a link made while the
	// contact still had no name — otherwise never catches up (see nameFix).
	for _, fix := range nameFixes {
		oldName := strings.TrimSpace(fix.row.FirstName + " " + fix.row.LastName)
		if oldName == "" {
			oldName = "(no name)"
		}
		newName := strings.TrimSpace(fix.firstName + " " + fix.lastName)
		action := planAction(domain.ActionUpdateName, fix.row, fmt.Sprintf("name changed in Wix: %q → %q", oldName, newName))
		action.Label = newName
		plan = append(plan, action)
		if apply {
			fix.row.FirstName = fix.firstName
			fix.row.LastName = fix.lastName
			if err := e.store.Upsert(ctx, fix.row); err != nil {
				e.recordErr(&sum, "update name from wix failed", err, "member_id", fix.row.ID)
			}
		}
	}

	// On a read-only pass the summary counts describe what a full pass would do
	// (so the overview "recent runs" row still reads meaningfully). On an applied
	// pass the counts above already reflect what actually happened.
	if !apply {
		sum.Provisioned, sum.Reactivated, sum.Suspended, sum.WelcomeSent = countPlan(plan)
	}

	sum.Duration = e.opt.Now().Sub(start)
	e.log.Info("reconcile complete",
		"entitled", sum.Entitled, "provisioned", sum.Provisioned,
		"reactivated", sum.Reactivated, "suspended", sum.Suspended,
		"welcome_sent", sum.WelcomeSent, "errors", sum.Errors,
		"duration", sum.Duration.String(), "apply", apply)

	if err := e.store.SaveReconcileRun(ctx, domain.ReconcileRun{
		StartedAt: start, Duration: sum.Duration, Entitled: sum.Entitled,
		Provisioned: sum.Provisioned, Reactivated: sum.Reactivated, Suspended: sum.Suspended,
		WelcomeSent: sum.WelcomeSent, Errors: sum.Errors, ErrorMessages: sum.ErrorMessages, DryRun: !apply,
	}, plan); err != nil {
		e.log.Error("save reconcile run history failed", "err", err)
	}
	return sum, nil
}

// planAction builds a PlannedAction for an existing member row.
func planAction(typ string, row *domain.Member, reason string) domain.PlannedAction {
	email := row.GoogleEmail
	if email == "" {
		email = row.PersonalEmail
	}
	return domain.PlannedAction{
		Type:     typ,
		MemberID: row.ID,
		Label:    strings.TrimSpace(row.FirstName + " " + row.LastName),
		Email:    email,
		Reason:   reason,
	}
}

// enrichProvisionLabels fills provision actions (whose members have no store row
// yet) with the name/email resolved from Wix during the snapshot.
func enrichProvisionLabels(plan []domain.PlannedAction, byWixID map[string]audit.WixMember) {
	for i := range plan {
		if plan[i].Type != domain.ActionProvision {
			continue
		}
		if wm, ok := byWixID[plan[i].WixMemberID]; ok {
			if wm.Name != "" {
				plan[i].Label = wm.Name
			}
			plan[i].Email = wm.Email
		}
	}
}

// countPlan tallies planned actions by type, for a read-only pass's summary.
func countPlan(plan []domain.PlannedAction) (provision, reactivate, suspend, welcome int) {
	for _, a := range plan {
		switch a.Type {
		case domain.ActionProvision:
			provision++
		case domain.ActionReactivate, domain.ActionFixUnifiDrift:
			reactivate++
		case domain.ActionDeprovision:
			suspend++
		case domain.ActionResendWelcome:
			welcome++
		}
	}
	return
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
		e.recordErr(sum, "get wix member failed", err, "wix_member_id", wixID)
		return false
	}

	email, err := PickUsername(ctx, wm.FirstName, wm.LastName, e.opt.WorkspaceDomain, e.dir.UserExists)
	if err != nil {
		e.recordErr(sum, "pick username failed", err, "wix_member_id", wixID)
		return false
	}
	personal := wm.PersonalEmail()
	tempPW := onboarding.GenerateRandomPassword()

	// Google first; persist immediately after so a crash can't orphan the account.
	googleID, err := e.createGoogleUser(ctx, wm.FirstName, wm.LastName, email, tempPW, personal)
	if err != nil {
		e.recordErr(sum, "create google user failed", err, "email", email)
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
		e.recordErr(sum, "persist new member failed", err, "email", email)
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
	unifiID, err := e.createUnifiUser(ctx, row.FirstName, row.LastName, row.PersonalEmail)
	if err != nil {
		e.recordErr(sum, "create unifi user failed", err, "email", row.GoogleEmail)
		return
	}
	if err := e.door.AssignPolicy(ctx, unifiID, e.opt.BaseAccessPolicyID); err != nil {
		e.recordErr(sum, "assign unifi policy failed", err, "email", row.GoogleEmail)
		// fall through to persist the id so we don't recreate the user next cycle
	}
	row.UnifiUserID = unifiID
	if err := e.store.Upsert(ctx, row); err != nil {
		e.recordErr(sum, "persist unifi id failed", err, "email", row.GoogleEmail)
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
func (e *Engine) reactivate(ctx context.Context, row *domain.Member, sum *Summary) bool {
	if err := retryErr(ctx, e.log, "google.Reactivate", func() error {
		return e.dir.Reactivate(ctx, row.GoogleEmail)
	}); err != nil {
		e.recordErr(sum, "reactivate google failed", err, "email", row.GoogleEmail)
		return false
	}
	if row.UnifiUserID != "" {
		if err := retryErr(ctx, e.log, "unifi.Reactivate", func() error {
			return e.door.Reactivate(ctx, row.UnifiUserID)
		}); err != nil {
			e.recordErr(sum, "reactivate unifi failed", err, "email", row.GoogleEmail)
			return false
		}
	}
	if err := e.store.SetStatus(ctx, row.ID, domain.StatusMemberActive); err != nil {
		e.recordErr(sum, "set status active failed", err, "email", row.GoogleEmail)
		return false
	}
	return true
}

// deprovision suspends (never deletes — PLAN §7) a member across both systems.
func (e *Engine) deprovision(ctx context.Context, row *domain.Member, sum *Summary) bool {
	if err := retryErr(ctx, e.log, "google.SuspendUser", func() error {
		return e.dir.SuspendUser(ctx, row.GoogleEmail)
	}); err != nil {
		e.recordErr(sum, "suspend google failed", err, "email", row.GoogleEmail)
		return false
	}
	if row.UnifiUserID != "" {
		if err := retryErr(ctx, e.log, "unifi.Deactivate", func() error {
			return e.door.Deactivate(ctx, row.UnifiUserID)
		}); err != nil {
			e.recordErr(sum, "deactivate unifi failed", err, "email", row.GoogleEmail)
			return false
		}
	}
	if err := e.store.SetStatus(ctx, row.ID, domain.StatusMemberSuspended); err != nil {
		e.recordErr(sum, "set status suspended failed", err, "email", row.GoogleEmail)
		return false
	}
	return true
}

// resendWelcome resets the Google password and re-sends the welcome email for one
// pending row. The original temp password is gone (never persisted), so a fresh
// one is generated. Returns true on success.
func (e *Engine) resendWelcome(ctx context.Context, row *domain.Member, sum *Summary) bool {
	fresh := onboarding.GenerateRandomPassword()
	if err := e.dir.SetPassword(ctx, row.GoogleEmail, fresh); err != nil {
		e.recordErr(sum, "reset password for welcome retry failed", err, "email", row.GoogleEmail)
		return false
	}
	return e.sendWelcome(ctx, row, row.GoogleEmail, fresh)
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
