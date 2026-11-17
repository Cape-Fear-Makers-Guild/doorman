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
	"sync"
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
	// EnsurePolicy adds policyID to user's existing access policies without
	// removing any others; used to repair members who lack the base policy.
	EnsurePolicy(ctx context.Context, user unifi.User, policyID string) error
	// GetAccessPolicy fetches one policy; used to validate the configured base
	// policy id before anything depends on it.
	GetAccessPolicy(ctx context.Context, policyID string) (unifi.AccessPolicy, error)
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
	// MaxSuspendPerPass is the floor of the mass-suspension guard: a pass may
	// always suspend up to this many members. Beyond it, suspensions are capped
	// at MaxSuspendFraction of the active Wix-managed members. Defaults to 5.
	MaxSuspendPerPass int
	// MaxSuspendFraction is the largest share of active non-manual members a
	// single pass may suspend (above the MaxSuspendPerPass floor). Defaults to 0.10.
	MaxSuspendFraction float64

	// NoGoogleProvisioning runs the loop UniFi-only (GOOGLE_PROVISIONING=off):
	// no Google account is created for a new member, nor suspended, reactivated,
	// or password-reset for an existing one. The snapshot still reads the
	// directory (read-only) to report orphans and drift, but no longer flags a
	// member for lacking an account the loop was told not to create. Negative so
	// the zero value keeps today's behaviour.
	NoGoogleProvisioning bool
	// NoWelcomeEmail turns the welcome email off (WELCOME_EMAIL=off): a new
	// member is stored as already welcomed, and no pass resets a password to
	// retry a pending one. Implied by NoGoogleProvisioning, since the email
	// exists to deliver a Google login.
	NoWelcomeEmail bool
}

// googleOn reports whether the loop may mutate Google Workspace accounts.
func (e *Engine) googleOn() bool { return !e.opt.NoGoogleProvisioning }

// welcomeOn reports whether the loop sends (and retries) welcome emails. It
// needs Google too: the email carries the member's Google username and a
// temporary password, and a retry resets that password.
func (e *Engine) welcomeOn() bool { return !e.opt.NoWelcomeEmail && e.googleOn() }

// googleSkipped is appended to the plan reason of a reactivate/suspend for a
// member who has a Google account the loop has been told to leave alone.
const googleSkipped = "; Google account left as is (GOOGLE_PROVISIONING=off)"

// suspendGuard decides whether a pass's planned suspensions look like real
// lapses or like a bad Wix read (empty/truncated order list, schema change).
// It returns a non-empty reason when suspensions must be withheld.
func (e *Engine) suspendGuard(orderCount, planned, active int) string {
	if planned == 0 {
		return ""
	}
	if orderCount == 0 {
		return fmt.Sprintf("Wix returned no orders but %d active members would be suspended", planned)
	}
	limit := e.opt.MaxSuspendPerPass
	if f := int(float64(active) * e.opt.MaxSuspendFraction); f > limit {
		limit = f
	}
	if planned > limit {
		return fmt.Sprintf("%d suspensions planned exceeds the safety limit of %d (of %d active members)", planned, limit, active)
	}
	return ""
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

	policyMu sync.Mutex
	policy   policyState // last definitive base-policy validation (see policy.go)

	// notifier receives each pass's report (see notify.go). Nil means passes
	// report nothing. Set by SetNotifier before the first pass.
	notifier Notifier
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
	if opt.MaxSuspendPerPass <= 0 {
		opt.MaxSuspendPerPass = 5
	}
	if opt.MaxSuspendFraction <= 0 {
		opt.MaxSuspendFraction = 0.10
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
		// can't reconcile without the source of truth. A cancelled context is a
		// shutdown, not a Wix failure worth recording or reporting.
		if ctx.Err() == nil {
			e.recordFailedPass(ctx, start, apply, "wix read failed: "+err.Error())
		}
		return sum, err
	}
	now := e.opt.Now()
	idx := IndexOrders(orders, now)
	sum.Entitled = idx.EntitledBuyerCount()
	e.logOrderAnomalies(orders)
	e.log.Debug("reconcile start", "apply", apply, "wix_orders", len(orders),
		"wix_orders_by_status", countBy(orders, func(o domain.Order) string { return string(o.Status) }),
		"wix_entitled_buyers", sum.Entitled,
		"wix_open_ended_orders", countIf(orders, func(o domain.Order) bool { return o.EndDate == nil }))

	planByBuyer := planNameByBuyer(orders)

	// Validate the base policy once per pass (ignoring the cache) before any
	// mutation that depends on it. An invalid id withholds only the actions that
	// create or repair door users; suspend/reactivate/drift/name/welcome don't
	// depend on the policy and still run.
	policyErr := e.revalidatePolicy(ctx)
	if policyErr != nil {
		e.recordErr(&sum, "unifi base access policy invalid; UniFi-dependent actions withheld", policyErr,
			"policy_id", e.opt.BaseAccessPolicyID)
	}

	// 1. provision anyone entitled with no row yet. Everyone who already has a
	// row (however entitled) is decided below, in the unified walk.
	for _, wixID := range idx.EntitledIDs() {
		_, err := e.store.GetByWixID(ctx, wixID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			// Label is enriched with the resolved Wix name after the snapshot; the
			// plan name is a sensible fallback if resolution fails.
			reason := "entitled Wix member with no account yet"
			if !e.googleOn() {
				reason += "; UniFi door user only (GOOGLE_PROVISIONING=off)"
			} else if !e.welcomeOn() {
				reason += "; no welcome email (WELCOME_EMAIL=off)"
			}
			if policyErr != nil {
				reason += policyWithheld
			}
			plan = append(plan, domain.PlannedAction{
				Type: domain.ActionProvision, WixMemberID: wixID, Label: planByBuyer[wixID],
				Reason: reason, WixSubscriptionID: subscriptionFor(wixID, idx),
			})
			if apply && policyErr == nil {
				if e.provisionNew(ctx, wixID, planByBuyer[wixID], &sum) {
					sum.Provisioned++
					plan[len(plan)-1].Done = true
				}
			}
		case err != nil:
			e.recordErr(&sum, "lookup failed", err, "wix_member_id", wixID)
		}
	}

	// 2. unified cascade: every existing row's entitlement is resolved once via
	// Resolve's own-OR-sponsor rule — replacing what used to be three separate
	// walks (deprovision-if-unentitled, family-dependent cascade, and
	// sponsor-fallback cascade) that each re-derived the same invariant. Manual
	// rows are structurally excluded (PLAN §11): they carry no Wix order and
	// never take a SponsorID, so they'd never resolve entitled and would
	// otherwise be deprovisioned outright.
	all, err := e.store.ListAll(ctx)
	if err != nil {
		e.recordErr(&sum, "list members failed", err)
	}
	byID := make(map[string]*domain.Member, len(all))
	for _, row := range all {
		byID[row.ID] = row
	}
	look := LookupIn(byID)
	endingSoon := time.Duration(e.opt.EndingSoonDays) * 24 * time.Hour
	e.log.Debug("local members loaded", "members", len(all),
		"by_status", countBy(all, func(m *domain.Member) string { return string(m.Status) }),
		"by_managed_by", countBy(all, func(m *domain.Member) string { return m.ManagedBy }),
		"by_status_and_managed_by", countBy(all, func(m *domain.Member) string { return string(m.Status) + "/" + m.ManagedBy }))

	// Mass-suspension guard: count what this pass would suspend before doing
	// any of it. A bad Wix read (empty or truncated list, unknown status enum)
	// looks like "everyone lapsed"; withhold suspensions rather than act on it.
	var plannedSuspends, activeNonManual int
	for _, row := range all {
		if row.ManagedBy == domain.ManagedByManual || row.Status != domain.StatusMemberActive {
			continue
		}
		activeNonManual++
		if !Resolve(row, look, idx, now, endingSoon).Entitled {
			plannedSuspends++
		}
	}
	blockReason := e.suspendGuard(len(orders), plannedSuspends, activeNonManual)
	e.log.Debug("suspend guard evaluated", "wix_orders", len(orders), "active_non_manual", activeNonManual,
		"planned_suspensions", plannedSuspends, "floor", e.opt.MaxSuspendPerPass,
		"fraction", e.opt.MaxSuspendFraction, "withheld", blockReason != "", "reason", blockReason)
	if blockReason != "" {
		e.recordErr(&sum, "suspensions withheld by safety guard", errors.New(blockReason))
	}
	applySuspend := apply && blockReason == ""

	for _, row := range all {
		if row.ManagedBy == domain.ManagedByManual {
			continue
		}
		ent := Resolve(row, look, idx, now, endingSoon)
		switch {
		case ent.Entitled && row.Status == domain.StatusMemberSuspended:
			reason := "entitled again; reactivate"
			if ent.Source == SourceSponsor {
				reason = "sponsor entitled again; reactivate"
			}
			if row.GoogleEmail != "" && !e.googleOn() {
				reason += googleSkipped
			}
			e.log.Debug("decision: reactivate", append([]any{"member_id", row.ID, "managed_by", row.ManagedBy}, entitlementAttrs(ent, now)...)...)
			plan = append(plan, planAction(domain.ActionReactivate, row, reason))
			if apply {
				if e.reactivate(ctx, row, &sum) {
					sum.Reactivated++
					plan[len(plan)-1].Done = true
				}
			}
		case !ent.Entitled && row.Status == domain.StatusMemberActive:
			reason := "no longer entitled; suspend"
			if row.SponsorID != "" {
				reason = "sponsor no longer entitled; suspend"
			}
			if row.GoogleEmail != "" && !e.googleOn() {
				reason += googleSkipped
			}
			if blockReason != "" {
				reason += " (WITHHELD: " + blockReason + ")"
			}
			e.log.Debug("decision: suspend", append([]any{"member_id", row.ID, "managed_by", row.ManagedBy,
				"withheld", blockReason != ""}, entitlementAttrs(ent, now)...)...)
			plan = append(plan, planAction(domain.ActionDeprovision, row, reason))
			if applySuspend {
				if e.deprovision(ctx, row, &sum) {
					sum.Suspended++
					plan[len(plan)-1].Done = true
				}
			}
		case ent.Entitled && ent.Source == SourceOwn && row.UnifiUserID == "":
			// already active and complete except UniFi; ensure any partial
			// provisioning finishes. Gated on SourceOwn: a dependent or
			// sponsor-fallback row with no UniFi user is a missing_unifi_account
			// problem for the operator to link, not something auto-provisioned.
			e.log.Debug("decision: complete unifi", append([]any{"member_id", row.ID, "managed_by", row.ManagedBy}, entitlementAttrs(ent, now)...)...)
			reason := "active but missing UniFi door user"
			if policyErr != nil {
				reason += policyWithheld
			}
			plan = append(plan, planAction(domain.ActionCompleteUnifi, row, reason))
			if apply && policyErr == nil {
				plan[len(plan)-1].Done = e.completeUnifi(ctx, row, &sum)
			}
		}
	}

	// 3. pending welcome emails (delivery failed or was deferred). With the
	// welcome email off there is nothing to retry — and a retry resets the
	// member's Google password — so pending rows are left untouched (and
	// unplanned) until it's turned back on.
	var pending []*domain.Member
	if e.welcomeOn() {
		pending, err = e.store.ListWelcomePending(ctx)
		if err != nil {
			e.recordErr(&sum, "list welcome pending failed", err)
		}
	}
	for _, row := range pending {
		plan = append(plan, planAction(domain.ActionResendWelcome, row, "welcome email not yet delivered"))
		if apply {
			if e.resendWelcome(ctx, row, &sum) {
				sum.WelcomeSent++
				plan[len(plan)-1].Done = true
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
	e.log.Debug("unifi users fetched", "ok", err == nil, "users", len(unifiUsers),
		"by_status", countBy(unifiUsers, func(u unifi.User) string { return u.Status }))
	// unifiOK gates stale_unifi_id: an empty list after a failed fetch says
	// nothing about whether stored ids are still on the controller.
	unifiOK := err == nil
	byWixID, driftFixes, nameFixes, policyFixes := e.snapshot(ctx, orders, unifiUsers, unifiOK, &sum)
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
				plan[len(plan)-1].Done = true
			}
		}
	}

	// 5b. repair members whose door user lacks the base access policy (a failed
	// AssignPolicy at create time, or a policy changed on the controller). The
	// policy is added alongside whatever else the user already has.
	for _, fix := range policyFixes {
		reason := "active but UniFi door user lacks the base access policy"
		if policyErr != nil {
			reason += policyWithheld
		}
		plan = append(plan, planAction(domain.ActionFixUnifiPolicy, fix.row, reason))
		if apply && policyErr == nil {
			if err := retryErr(ctx, e.log, "unifi.EnsurePolicy", func() error {
				return e.door.EnsurePolicy(ctx, fix.user, e.opt.BaseAccessPolicyID)
			}); err != nil {
				e.recordErr(&sum, "assign missing unifi policy failed", err, "email", fix.row.GoogleEmail,
					"member_id", fix.row.ID, "unifi_user_id", fix.row.UnifiUserID, "policy_id", e.opt.BaseAccessPolicyID)
			} else {
				e.log.Debug("member policy repaired", "member_id", fix.row.ID, "unifi_user_id", fix.row.UnifiUserID)
				plan[len(plan)-1].Done = true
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
			} else {
				plan[len(plan)-1].Done = true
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
	e.log.Debug("plan built", "actions", len(plan),
		"by_type", countBy(plan, func(a domain.PlannedAction) string { return string(a.Type) }),
		"withheld", blockReason != "", "errors", sum.Errors)
	e.log.Info("reconcile complete",
		"entitled", sum.Entitled, "provisioned", sum.Provisioned,
		"reactivated", sum.Reactivated, "suspended", sum.Suspended,
		"welcome_sent", sum.WelcomeSent, "errors", sum.Errors,
		"duration", sum.Duration.String(), "apply", apply)

	setSubscriptionIDs(plan, byID, idx)
	e.saveAndNotify(ctx, domain.ReconcileRun{
		StartedAt: start, Duration: sum.Duration, Entitled: sum.Entitled,
		Provisioned: sum.Provisioned, Reactivated: sum.Reactivated, Suspended: sum.Suspended,
		WelcomeSent: sum.WelcomeSent, Errors: sum.Errors, ErrorMessages: sum.ErrorMessages, DryRun: !apply,
	}, plan)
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
// With Google provisioning off the member gets a row and a UniFi door user only,
// and makes no Directory or Gmail call; with the welcome email off the row is
// stored as already welcomed so no later pass resets its password to retry.
// Returns true on success.
func (e *Engine) provisionNew(ctx context.Context, wixID, planName string, sum *Summary) bool {
	// Before the first side effect: a bad policy id would otherwise leave an
	// orphan Google account and a door user with no access.
	if err := e.requirePolicy(ctx); err != nil {
		e.recordErr(sum, "provision withheld", err, "wix_member_id", wixID)
		return false
	}
	wm, err := retry(ctx, e.log, "wix.GetMember", func() (wix.Member, error) {
		return e.wix.GetMember(ctx, wixID)
	})
	if err != nil {
		e.recordErr(sum, "get wix member failed", err, "wix_member_id", wixID)
		return false
	}

	personal := wm.PersonalEmail()
	if !e.googleOn() {
		row := &domain.Member{
			WixMemberID:   wixID,
			FirstName:     wm.FirstName,
			LastName:      wm.LastName,
			PersonalEmail: personal,
			PlanName:      planName,
			ManagedBy:     domain.ManagedByWix,
			Status:        domain.StatusMemberActive,
			// Nothing to welcome them to: the email delivers a Google login.
			WelcomeSent: true,
		}
		if err := e.store.Upsert(ctx, row); err != nil {
			e.recordErr(sum, "persist new member failed", err, "wix_member_id", wixID)
			return false
		}
		e.log.Debug("member provisioned without google (GOOGLE_PROVISIONING=off)", "member_id", row.ID, "wix_member_id", wixID)
		e.completeUnifi(ctx, row, sum)
		return true
	}

	email, err := PickUsername(ctx, wm.FirstName, wm.LastName, e.opt.WorkspaceDomain, e.dir.UserExists)
	if err != nil {
		e.recordErr(sum, "pick username failed", err, "wix_member_id", wixID)
		return false
	}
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
		// With the welcome email off the temp password is simply discarded; the
		// dashboard's "Resend welcome email" action can still reset and send one.
		WelcomeSent: !e.welcomeOn(),
	}
	if err := e.store.Upsert(ctx, row); err != nil {
		e.recordErr(sum, "persist new member failed", err, "email", email)
		return false
	}
	e.log.Debug("member provisioned in google", "member_id", row.ID, "wix_member_id", wixID, "google_user_id", googleID)

	// UniFi side; recoverable next cycle if it fails (row already exists).
	e.completeUnifi(ctx, row, sum)

	// Welcome email; on failure leave welcome_sent=0 for the retry path.
	if e.welcomeOn() && e.sendWelcome(ctx, row, email, tempPW) {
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
func (e *Engine) completeUnifi(ctx context.Context, row *domain.Member, sum *Summary) bool {
	if err := e.requirePolicy(ctx); err != nil {
		e.recordErr(sum, "create unifi user withheld", err, "email", row.GoogleEmail)
		return false
	}
	unifiID, err := e.createUnifiUser(ctx, row.FirstName, row.LastName, row.PersonalEmail)
	if err != nil {
		e.recordErr(sum, "create unifi user failed", err, "email", row.GoogleEmail)
		return false
	}
	if err := e.door.AssignPolicy(ctx, unifiID, e.opt.BaseAccessPolicyID); err != nil {
		e.recordErr(sum, "assign unifi policy failed; member has no door access until repaired", err,
			"email", row.GoogleEmail, "member_id", row.ID, "unifi_user_id", unifiID, "policy_id", e.opt.BaseAccessPolicyID)
		// Fall through and persist the id so we don't recreate the door user next
		// cycle; the fix_unifi_policy repair step assigns the policy later.
	} else {
		e.log.Debug("unifi policy assigned", "member_id", row.ID, "unifi_user_id", unifiID, "policy_id", e.opt.BaseAccessPolicyID)
	}
	row.UnifiUserID = unifiID
	if err := e.store.Upsert(ctx, row); err != nil {
		e.recordErr(sum, "persist unifi id failed", err, "email", row.GoogleEmail)
		return false
	}
	e.log.Debug("unifi door user linked", "member_id", row.ID, "unifi_user_id", unifiID)
	return true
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
	e.log.Debug("welcome email sent", "member_id", row.ID)
	return true
}

// welcomeCreated handles the welcome for a Google account the dashboard just
// created on an operator's explicit request (manual member, dependent). It
// sends the email unless WELCOME_EMAIL=off, in which case the row is marked
// welcomed so the loop never treats it as pending. Unlike welcomeOn it ignores
// GOOGLE_PROVISIONING: the operator asked for this account, so they get its
// login.
func (e *Engine) welcomeCreated(ctx context.Context, row *domain.Member, username, tempPW string) {
	if !e.opt.NoWelcomeEmail {
		e.sendWelcome(ctx, row, username, tempPW)
		return
	}
	if err := e.store.MarkWelcomeSent(ctx, row.ID); err != nil {
		e.log.Error("mark welcome sent failed", "email", row.GoogleEmail, "err", err)
	}
}

// reactivate brings a suspended member back. Returns true on success.
func (e *Engine) reactivate(ctx context.Context, row *domain.Member, sum *Summary) bool {
	if row.GoogleEmail != "" && e.googleOn() {
		if err := retryErr(ctx, e.log, "google.Reactivate", func() error {
			return e.dir.Reactivate(ctx, row.GoogleEmail)
		}); err != nil {
			e.recordErr(sum, "reactivate google failed", err, "email", row.GoogleEmail)
			return false
		}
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
	e.log.Debug("member reactivated", "member_id", row.ID, "google", row.GoogleEmail != "" && e.googleOn(), "unifi", row.UnifiUserID != "")
	return true
}

// deprovision suspends (never deletes — PLAN §7) a member across both systems.
func (e *Engine) deprovision(ctx context.Context, row *domain.Member, sum *Summary) bool {
	if row.GoogleEmail != "" && e.googleOn() {
		if err := retryErr(ctx, e.log, "google.SuspendUser", func() error {
			return e.dir.SuspendUser(ctx, row.GoogleEmail)
		}); err != nil {
			e.recordErr(sum, "suspend google failed", err, "email", row.GoogleEmail)
			return false
		}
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
	e.log.Debug("member suspended", "member_id", row.ID, "google", row.GoogleEmail != "" && e.googleOn(), "unifi", row.UnifiUserID != "")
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
	e.log.Debug("google password reset for welcome retry", "member_id", row.ID)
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

// countBy tallies items by key, for debug logging of per-state counts. slog
// prints the map with sorted keys, so lines are stable and greppable.
func countBy[T any](items []T, key func(T) string) map[string]int {
	m := make(map[string]int)
	for _, it := range items {
		m[key(it)]++
	}
	return m
}

func countIf[T any](items []T, pred func(T) bool) int {
	n := 0
	for _, it := range items {
		if pred(it) {
			n++
		}
	}
	return n
}

// entitlementAttrs explains why Resolve decided what it did: which side (own
// order or sponsor) entitles the member and the order status/end date behind
// each. Used by the per-member decision lines.
func entitlementAttrs(ent Entitlement, now time.Time) []any {
	a := []any{"entitled", ent.Entitled, "entitled_source", ent.Source, "has_own_order", ent.HasOwn}
	if ent.HasOwn {
		a = append(a, "own_status", string(ent.Own.Status), "own_entitled", ent.Own.Entitled, "own_end", fmtEnd(ent.Own.EndDate, now))
	}
	if ent.Sponsor != nil {
		a = append(a, "sponsor_id", ent.Sponsor.ID)
	}
	if ent.HasSponsorOrder {
		a = append(a, "sponsor_status", string(ent.SponsorOrder.Status),
			"sponsor_entitled", ent.SponsorOrder.Entitled, "sponsor_end", fmtEnd(ent.SponsorOrder.EndDate, now))
	}
	if ent.SponsorMissing {
		a = append(a, "sponsor_missing", true)
	}
	return a
}

func fmtEnd(t *time.Time, now time.Time) string {
	if t == nil {
		return "open-ended"
	}
	return t.Format("2006-01-02") + fmt.Sprintf(" (%+.1fd)", t.Sub(now).Hours()/24)
}

// logOrderAnomalies flags Wix orders that could silently skew entitlement: an
// unrecognized status (a Wix enum change would read as "not entitled" and
// trigger suspensions) or no buyer id (it can never match a member).
func (e *Engine) logOrderAnomalies(orders []domain.Order) {
	known := map[domain.OrderStatus]bool{
		domain.StatusActive: true, domain.StatusCanceled: true, domain.StatusPaused: true,
		domain.StatusEnded: true, domain.StatusPending: true,
	}
	var unknown, noBuyer []string
	for _, o := range orders {
		if !known[o.Status] {
			unknown = append(unknown, o.ID+":"+string(o.Status))
		}
		if o.BuyerMemberID == "" {
			noBuyer = append(noBuyer, o.ID)
		}
	}
	if len(unknown) > 0 {
		e.log.Warn("wix orders with unrecognized status; they will not entitle anyone",
			"count", len(unknown), "orders", capIDs(unknown))
	}
	if len(noBuyer) > 0 {
		e.log.Debug("wix orders with no buyer member id", "count", len(noBuyer), "orders", capIDs(noBuyer))
	}
}

// capIDs bounds a logged id list so a pathological read can't flood the log.
func capIDs(ids []string) []string {
	const max = 20
	if len(ids) > max {
		return append(ids[:max:max], fmt.Sprintf("…and %d more", len(ids)-max))
	}
	return ids
}
