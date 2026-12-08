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
	// UpdateUserEmail corrects a door user's email; used only when linking a
	// pre-existing account whose address doesn't match the member's (see
	// LinkAccounts), never during ordinary provisioning.
	UpdateUserEmail(ctx context.Context, userID, email string) error
	// ListUsers returns every door user; used by the dashboard snapshot step,
	// by completeUnifi to adopt an existing user before creating one, and by
	// ClearStaleUnifi to confirm an id is really gone.
	ListUsers(ctx context.Context) ([]unifi.User, error)
	// ListUserGroups, ListUserGroupPolicies, and ListUserGroupUsers read UniFi
	// user groups: a group carrying the base access policy is a role, which
	// entitles its members (see LoadRoles).
	ListUserGroups(ctx context.Context) ([]unifi.UserGroup, error)
	ListUserGroupPolicies(ctx context.Context, groupID string) ([]unifi.AccessPolicy, error)
	ListUserGroupUsers(ctx context.Context, groupID string) ([]unifi.User, error)
	// GetUser fetches a single door user by id; used only by Diagnose's
	// connectivity probe.
	GetUser(ctx context.Context, userID string) (unifi.User, error)
	// SetPIN gives a door user with no PIN the one from their waiver (see
	// pin.go). The console replaces an existing PIN without asking, so it's
	// only called for a user whose HasPIN is false.
	SetPIN(ctx context.Context, userID, pin string) error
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
	// MaxProvisionPerPass is the floor of the mass-creation guard: a pass may
	// always create up to this many members (new Wix members plus new role
	// members). Beyond it, creations are capped at MaxProvisionFraction of the
	// entitled non-manual members. Defaults to 5.
	MaxProvisionPerPass int
	// MaxProvisionFraction is the largest share of entitled non-manual members
	// a single pass may create (above the MaxProvisionPerPass floor). Defaults
	// to 0.10.
	MaxProvisionFraction float64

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
	// GoogleRoles are the roles (UNIFI_GOOGLE_ROLES) whose role members get a
	// Google account; see Roles.WantsGoogle.
	GoogleRoles []string
	// WaiverPINSync applies set_pin actions (WAIVER_PIN_SYNC): a door user
	// with no PIN gets the one from their waiver. Off, they're only planned,
	// so the Plan page shows who would get one.
	WaiverPINSync bool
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
// It returns a non-empty reason when suspensions must be withheld. untrusted
// is why this pass's Wix read can't be trusted at all (see orderAnomalies),
// "" when it can; it withholds every suspension, not just a mass of them.
// allow is a person's override (PassOptions.AllowSuspensions): up to that
// many planned suspensions go ahead whatever the limit.
func (e *Engine) suspendGuard(orderCount, planned, active, allow int, untrusted string) string {
	if planned == 0 || planned <= allow {
		return ""
	}
	if untrusted != "" {
		return untrusted
	}
	if orderCount == 0 {
		return fmt.Sprintf("Wix returned no orders but %d active members would be suspended", planned)
	}
	limit := max(e.opt.MaxSuspendPerPass, int(float64(active)*e.opt.MaxSuspendFraction))
	if planned > limit {
		return fmt.Sprintf("%d suspensions planned exceeds the safety limit of %d (of %d active members)", planned, limit, active)
	}
	return ""
}

// createGuard decides whether a pass's planned creations (new Wix members and
// new role members) look like real sign-ups or like lost state: an empty,
// missing, or wrong members database makes every entitled person look new.
// It returns a non-empty reason when creations must be withheld. rows is the
// number of member rows of any kind, entitled the number of entitled
// non-manual rows, and allow a person's override (PassOptions.AllowCreations).
func (e *Engine) createGuard(rows, planned, entitled, allow int) string {
	if planned == 0 || planned <= allow {
		return ""
	}
	if rows == 0 {
		return fmt.Sprintf("the members database is empty but %d members would be created", planned)
	}
	limit := max(e.opt.MaxProvisionPerPass, int(float64(entitled)*e.opt.MaxProvisionFraction))
	if planned > limit {
		return fmt.Sprintf("%d creations planned exceeds the safety limit of %d (of %d entitled members)", planned, limit, entitled)
	}
	return ""
}

// evalCreateGuard counts the creations this pass plans and runs createGuard
// on them, recording an error when it fires. It returns the guard's reason
// ("" when creations may go ahead) and whether this pass applies creations.
// Its counts come from the members table as it stands before step 1, so a
// Wix member who is also an unclaimed role door user may be counted twice:
// the guard only needs to be close.
func (e *Engine) evalCreateGuard(ctx context.Context, idx Orders, roles Roles, now time.Time,
	po PassOptions, sum *Summary) (reason string, apply bool) {
	rows, err := e.store.ListAll(ctx)
	if err != nil {
		// Without the table there's no telling what's new: withhold.
		e.recordErr(sum, "list members for creation guard failed", err)
		return "the members table couldn't be read", false
	}
	byID := make(map[string]*domain.Member, len(rows))
	byWix := make(map[string]bool, len(rows))
	for _, row := range rows {
		byID[row.ID] = row
		if row.WixMemberID != "" {
			byWix[row.WixMemberID] = true
		}
	}
	look := LookupIn(byID)
	endingSoon := time.Duration(e.opt.EndingSoonDays) * 24 * time.Hour
	var entitled int
	for _, row := range rows {
		if row.ManagedBy == domain.ManagedByManual {
			continue
		}
		if Resolve(row, look, idx, roles, now, endingSoon).Entitled {
			entitled++
		}
	}
	planned := len(unclaimedRoleUsers(rows, roles))
	for _, wixID := range idx.EntitledIDs() {
		if !byWix[wixID] {
			planned++
		}
	}
	reason = e.createGuard(len(rows), planned, entitled, po.AllowCreations)
	e.log.Debug("create guard evaluated", "rows", len(rows), "entitled_non_manual", entitled,
		"planned_creations", planned, "floor", e.opt.MaxProvisionPerPass,
		"fraction", e.opt.MaxProvisionFraction, "allow", po.AllowCreations,
		"withheld", reason != "", "reason", reason)
	if reason != "" {
		e.recordErr(sum, CreateGuardError, errors.New(reason))
		sum.WithheldCreations = planned
	}
	return reason, po.Apply && reason == ""
}

// Guard error prefixes: the run's error line for a guard that fired starts
// with one of these, followed by ": " and the guard's reason.
const (
	SuspendGuardError = "suspensions withheld by safety guard"
	CreateGuardError  = "creations withheld by safety guard"
)

// withheldNote is appended to a planned action's reason when a guard
// withholds it.
func withheldNote(reason string) string { return " (WITHHELD: " + reason + ")" }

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

	// waivers pulls signed waivers (see waiver.go). Nil leaves waivers out.
	waivers WaiverSource

	// notifier receives each pass's report (see notify.go). Nil means passes
	// report nothing. Set by SetNotifier before the first pass.
	notifier Notifier

	// auditedLast holds the failures and guard trips the last applied pass
	// recorded (or would have, had the one before not), so a stuck one gets
	// one audit row, not one per pass. See auditApplied.
	auditMu     sync.Mutex
	auditedLast map[string]bool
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
	if opt.MaxProvisionPerPass <= 0 {
		opt.MaxProvisionPerPass = 5
	}
	if opt.MaxProvisionFraction <= 0 {
		opt.MaxProvisionFraction = 0.10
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
	// WithheldCreations and WithheldSuspensions are how many creations and
	// suspensions a safety guard withheld this pass (0 when it didn't fire):
	// the count a person approves to override it (see PassOptions).
	WithheldCreations   int
	WithheldSuspensions int
	// WithheldPINs is how many door PINs from waivers the PIN guard withheld.
	WithheldPINs int
	// RoleOnly is how many people are entitled only by a UniFi role this pass;
	// see domain.ReconcileRun.RoleOnly.
	RoleOnly int
	Duration time.Duration
	// Plan is the pass's plan, as saved with the run: what a read-only pass
	// would do, or what an applied pass attempted (Done marks what went
	// through). Nil when the pass couldn't run. The Discord bot lists it in
	// its reply to /doorman check.
	Plan []domain.PlannedAction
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
	return e.Reconcile(ctx, PassOptions{Apply: apply})
}

// PassOptions is how one pass runs. The zero value is a read-only pass with
// every safety guard in force.
type PassOptions struct {
	// Apply performs the planned actions; false only plans them.
	Apply bool
	// AllowCreations overrides the mass-creation guard (and the empty-database
	// tripwire) for a pass that plans at most this many creations. A person
	// sets it after reviewing what the guard withheld; if the pass plans more
	// than they approved, the guard applies as usual and asks again.
	AllowCreations int
	// AllowSuspensions is the same override for the mass-suspension guard.
	AllowSuspensions int
	// AllowPINs is the same override for the PIN guard (see pinGuard).
	AllowPINs int
}

// Reconcile is ReconcileOnce with per-pass options.
func (e *Engine) Reconcile(ctx context.Context, po PassOptions) (Summary, error) {
	apply := po.Apply
	start := e.opt.Now()
	var sum Summary
	var plan []domain.PlannedAction
	// created maps a plan index to the member id a creation action stored,
	// since a provision's PlannedAction has no member id of its own.
	created := map[int]string{}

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
	untrusted := e.checkOrderAnomalies(orders, &sum)
	e.log.Debug("reconcile start", "apply", apply, "wix_orders", len(orders),
		"wix_orders_by_status", countBy(orders, func(o domain.Order) string { return string(o.Status) }),
		"wix_entitled_buyers", sum.Entitled,
		"wix_open_ended_orders", countIf(orders, func(o domain.Order) bool { return o.EndDate == nil }))

	planByBuyer := planNameByBuyer(orders)

	// UniFi is read up front too, and a failed read aborts the pass just as a
	// failed Wix read does. Without the door users and the role groups the
	// pass can't tell who a role still entitles, and an unreachable controller
	// would otherwise turn every role member into a planned suspension.
	unifiUsers, roles, err := e.readUnifi(ctx)
	if err != nil {
		if ctx.Err() == nil {
			e.recordFailedPass(ctx, start, apply, "unifi read failed: "+err.Error())
		}
		return sum, err
	}

	// Validate the base policy once per pass (ignoring the cache) before any
	// mutation that depends on it. An invalid id withholds only the actions that
	// create or repair door users; suspend/reactivate/drift/name/welcome don't
	// depend on the policy and still run.
	policyErr := e.revalidatePolicy(ctx)
	if policyErr != nil {
		e.recordErr(&sum, "unifi base access policy invalid; UniFi-dependent actions withheld", policyErr,
			"policy_id", e.opt.BaseAccessPolicyID)
	}

	// Mass-creation guard: count what this pass would create, Wix members and
	// role members alike, before creating any of it. A lost, empty, or
	// wrong-path members database makes every entitled person look new.
	createBlock, applyCreate := e.evalCreateGuard(ctx, idx, roles, now, po, &sum)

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
			if createBlock != "" {
				reason += withheldNote(createBlock)
			}
			plan = append(plan, domain.PlannedAction{
				Type: domain.ActionProvision, WixMemberID: wixID, Label: planByBuyer[wixID],
				Reason: reason, WixSubscriptionID: subscriptionFor(wixID, idx),
			})
			if applyCreate && policyErr == nil {
				var id string
				if e.attempt(&plan[len(plan)-1], &sum, func() bool {
					id = e.provisionNew(ctx, wixID, planByBuyer[wixID], &sum)
					return id != ""
				}) {
					sum.Provisioned++
					created[len(plan)-1] = id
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
	doors := &doorPlan{e: e, rows: all}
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
		if ent := Resolve(row, look, idx, roles, now, endingSoon); !ent.Entitled && !ent.RoleUnknown {
			plannedSuspends++
		}
	}
	blockReason := e.suspendGuard(len(orders), plannedSuspends, activeNonManual, po.AllowSuspensions, untrusted)
	e.log.Debug("suspend guard evaluated", "wix_orders", len(orders), "active_non_manual", activeNonManual,
		"planned_suspensions", plannedSuspends, "floor", e.opt.MaxSuspendPerPass,
		"fraction", e.opt.MaxSuspendFraction, "allow", po.AllowSuspensions,
		"withheld", blockReason != "", "reason", blockReason)
	if blockReason != "" {
		e.recordErr(&sum, SuspendGuardError, errors.New(blockReason))
		sum.WithheldSuspensions = plannedSuspends
	}
	applySuspend := apply && blockReason == ""

	for _, row := range all {
		if row.ManagedBy == domain.ManagedByManual {
			if roles.Has(row.UnifiUserID) {
				sum.RoleOnly++
				plan = e.planConvertToRole(ctx, plan, row, roles, apply, &sum)
				continue
			}
			if row.Status == domain.StatusMemberActive && row.UnifiUserID == "" {
				plan = e.planAdopt(ctx, plan, row, doors, policyErr, apply, &sum)
			}
			continue
		}
		ent := Resolve(row, look, idx, roles, now, endingSoon)
		if ent.Source == SourceRole {
			sum.RoleOnly++
		}
		switch {
		case ent.Entitled && row.Status == domain.StatusMemberSuspended:
			reason := "entitled again; reactivate"
			switch ent.Source {
			case SourceSponsor:
				reason = "sponsor entitled again; reactivate"
			case SourceRole:
				reason = "in role " + strings.Join(ent.Roles, ", ") + " again; reactivate"
			}
			if row.GoogleEmail != "" && !e.googleOn() {
				reason += googleSkipped
			}
			e.log.Debug("decision: reactivate", append([]any{"member_id", row.ID, "managed_by", row.ManagedBy}, entitlementAttrs(ent, now)...)...)
			createDoor := ent.Source == SourceOwn
			if row.UnifiUserID == "" && createDoor {
				reason += "; no UniFi door user, " + doors.note(ctx, row)
				if policyErr != nil {
					reason += policyWithheld
				}
			}
			plan = append(plan, planAction(domain.ActionReactivate, row, reason))
			if apply && e.attempt(&plan[len(plan)-1], &sum, func() bool {
				return e.reactivate(ctx, row, &sum, createDoor)
			}) {
				sum.Reactivated++
			}
		case !ent.Entitled && row.Status == domain.StatusMemberActive:
			reason := "no longer entitled; suspend"
			switch {
			case row.ManagedBy == domain.ManagedByUnifi:
				reason = "no longer in a role; suspend"
			case row.SponsorID != "":
				reason = "sponsor no longer entitled; suspend"
			}
			if row.GoogleEmail != "" && !e.googleOn() {
				reason += googleSkipped
			}
			withheld := blockReason
			// A pass that can't read the role groups aborts before this walk,
			// so roles are known here; this stays so that no later change can
			// suspend someone a role might still entitle.
			if ent.RoleUnknown {
				withheld = "UniFi user groups couldn't be read, so a role may still entitle them"
			}
			if withheld != "" {
				reason += withheldNote(withheld)
			}
			e.log.Debug("decision: suspend", append([]any{"member_id", row.ID, "managed_by", row.ManagedBy,
				"withheld", blockReason != ""}, entitlementAttrs(ent, now)...)...)
			plan = append(plan, planAction(domain.ActionDeprovision, row, reason))
			if applySuspend && !ent.RoleUnknown && e.attempt(&plan[len(plan)-1], &sum, func() bool {
				return e.deprovision(ctx, row, &sum)
			}) {
				sum.Suspended++
			}
		case ent.Entitled && ent.Source == SourceOwn && row.UnifiUserID == "":
			// already active and complete except UniFi; ensure any partial
			// provisioning finishes. Gated on SourceOwn: a dependent or
			// sponsor-fallback row with no UniFi user is never given a new one;
			// the next case only links an existing one (planAdopt). A role
			// member always has a door user, by construction.
			e.log.Debug("decision: complete unifi", append([]any{"member_id", row.ID, "managed_by", row.ManagedBy}, entitlementAttrs(ent, now)...)...)
			reason := "active but missing UniFi door user; " + doors.note(ctx, row)
			if policyErr != nil {
				reason += policyWithheld
			}
			plan = append(plan, planAction(domain.ActionCompleteUnifi, row, reason))
			if apply && policyErr == nil {
				e.attempt(&plan[len(plan)-1], &sum, func() bool { return e.completeUnifi(ctx, row, &sum) })
			}
		case ent.Entitled && row.Status == domain.StatusMemberActive && row.UnifiUserID == "":
			// A dependent or sponsor-covered row: doorman doesn't create a door
			// user for it, but links one that's plainly theirs.
			plan = e.planAdopt(ctx, plan, row, doors, policyErr, apply, &sum)
		}
		if row.ManagedBy == domain.ManagedByUnifi && ent.Entitled && row.Status == domain.StatusMemberActive {
			plan = e.planRoleGoogle(ctx, plan, row, roles, apply, &sum)
		}
	}

	// 2b. create a role member for each door user in a role that no row
	// claims yet.
	sum.RoleOnly += len(unclaimedRoleUsers(all, roles))
	plan = e.planProvisionRoles(ctx, plan, all, roles, applyCreate, createBlock, created, &sum)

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
		if apply && e.attempt(&plan[len(plan)-1], &sum, func() bool { return e.resendWelcome(ctx, row, &sum) }) {
			sum.WelcomeSent++
		}
	}

	// 4. refresh the cached cross-system status for the web dashboard — always,
	// even on a read-only pass, since that cache is the whole point of reading.
	// Entirely read-only against Wix/Google/UniFi. Returns the resolved Wix
	// members so provision-action labels can be enriched with real names, plus
	// the entitled active rows whose UniFi door user has drifted inactive.
	// An applied pass may have just created or changed door users, so it reads
	// them again; a read-only pass changed nothing since the read above.
	unifiOK := true
	if apply {
		unifiUsers, err = retry(ctx, e.log, "unifi.ListUsers", func() ([]unifi.User, error) {
			return e.door.ListUsers(ctx)
		})
		if err != nil {
			e.recordErr(&sum, "list unifi users failed", err)
		}
		e.log.Debug("unifi users refetched", "ok", err == nil, "users", len(unifiUsers))
		// unifiOK gates stale_unifi_id: an empty list after a failed fetch says
		// nothing about whether stored ids are still on the controller.
		unifiOK = err == nil
	}
	// Signed waivers: the new pull, or the last good one if it failed.
	waiverSnap, waiverPINs, waiversOK, waiversStale := e.pullWaivers(ctx, &sum)
	if !waiversOK {
		waiverSnap.Waivers = nil
	}
	byWixID, driftFixes, nameFixes, policyFixes, pinFixes := e.snapshot(ctx, orders, unifiUsers, unifiOK, roles,
		waiverInput{ok: waiversOK, stale: waiversStale, waivers: waiverSnap.Waivers, pins: waiverPINs}, &sum)
	waiverPINs = nil
	enrichProvisionLabels(plan, byWixID)

	// 5. fix UniFi drift: an entitled, active member whose door user was left
	// deactivated by something other than reconcile (a stale link, a manual
	// change in the UniFi console) gets it restored here rather than by
	// whatever adopted the account — this is the one place that revisits an
	// already-linked UnifiUserID's live status.
	for _, row := range driftFixes {
		plan = append(plan, planAction(domain.ActionFixUnifiDrift, row, "entitled and active; UniFi door user deactivated"))
		if apply && e.attempt(&plan[len(plan)-1], &sum, func() bool {
			if err := retryErr(ctx, e.log, "unifi.Reactivate", func() error {
				return e.door.Reactivate(ctx, row.UnifiUserID)
			}); err != nil {
				e.recordErr(&sum, "reactivate drifted unifi user failed", err, "email", row.GoogleEmail)
				return false
			}
			return true
		}) {
			sum.Reactivated++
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
			e.attempt(&plan[len(plan)-1], &sum, func() bool {
				if err := retryErr(ctx, e.log, "unifi.EnsurePolicy", func() error {
					return e.door.EnsurePolicy(ctx, fix.user, e.opt.BaseAccessPolicyID)
				}); err != nil {
					e.recordErr(&sum, "assign missing unifi policy failed", err, "email", fix.row.GoogleEmail,
						"member_id", fix.row.ID, "unifi_user_id", fix.row.UnifiUserID, "policy_id", e.opt.BaseAccessPolicyID)
					return false
				}
				e.log.Debug("member policy repaired", "member_id", fix.row.ID, "unifi_user_id", fix.row.UnifiUserID)
				return true
			})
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
			e.attempt(&plan[len(plan)-1], &sum, func() bool {
				if err := e.store.Upsert(ctx, fix.row); err != nil {
					e.recordErr(&sum, "update name from wix failed", err, "member_id", fix.row.ID)
					return false
				}
				return true
			})
		}
	}

	// 7. door PINs from waivers, for door users with no PIN (see pin.go).
	activeMembers := countIf(all, func(m *domain.Member) bool { return m.Status == domain.StatusMemberActive })
	plan, pinBlock := e.planPINs(ctx, plan, pinFixes, activeMembers, po, &sum)
	pinFixes = nil

	// On a read-only pass the summary counts describe what a full pass would do
	// (so the overview "recent runs" row still reads meaningfully). On an applied
	// pass the counts above already reflect what actually happened.
	if !apply {
		sum.Provisioned, sum.Reactivated, sum.Suspended, sum.WelcomeSent = countPlan(plan)
	}

	sum.Duration = e.opt.Now().Sub(start)
	e.log.Debug("plan built", "actions", len(plan),
		"by_type", countBy(plan, func(a domain.PlannedAction) string { return string(a.Type) }),
		"suspensions_withheld", blockReason != "", "creations_withheld", createBlock != "", "errors", sum.Errors)
	e.log.Info("reconcile complete",
		"entitled", sum.Entitled, "provisioned", sum.Provisioned,
		"reactivated", sum.Reactivated, "suspended", sum.Suspended,
		"welcome_sent", sum.WelcomeSent, "errors", sum.Errors,
		"duration", sum.Duration.String(), "apply", apply)

	setSubscriptionIDs(plan, byID, idx)
	if apply {
		for i := range plan {
			plan[i].SetOutcome()
		}
		e.auditApplied(ctx, plan, created, guardTrips(createBlock, sum.WithheldCreations, blockReason, sum.WithheldSuspensions,
			pinBlock, sum.WithheldPINs))
	}
	e.saveAndNotify(ctx, domain.ReconcileRun{
		StartedAt: start, Duration: sum.Duration, Entitled: sum.Entitled,
		Provisioned: sum.Provisioned, Reactivated: sum.Reactivated, Suspended: sum.Suspended,
		WelcomeSent: sum.WelcomeSent, Errors: sum.Errors, ErrorMessages: sum.ErrorMessages, DryRun: !apply,
		WithheldCreations: sum.WithheldCreations, WithheldSuspensions: sum.WithheldSuspensions,
		WithheldPINs: sum.WithheldPINs, RoleOnly: sum.RoleOnly,
	}, plan)
	sum.Plan = plan
	return sum, nil
}

// readUnifi reads every door user and the role groups (see LoadRoles): what a
// pass needs from UniFi before it can decide anyone's entitlement.
func (e *Engine) readUnifi(ctx context.Context) ([]unifi.User, Roles, error) {
	users, err := retry(ctx, e.log, "unifi.ListUsers", func() ([]unifi.User, error) {
		return e.door.ListUsers(ctx)
	})
	if err != nil {
		return nil, Roles{}, fmt.Errorf("list unifi users failed: %w", err)
	}
	e.log.Debug("unifi users fetched", "users", len(users),
		"by_status", countBy(users, func(u unifi.User) string { return u.Status }))
	roles, err := e.LoadRoles(ctx)
	if err != nil {
		return nil, Roles{}, err
	}
	return users, roles, nil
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
// Returns the new member's id on success, or "" on failure.
func (e *Engine) provisionNew(ctx context.Context, wixID, planName string, sum *Summary) string {
	// Before the first side effect: a bad policy id would otherwise leave an
	// orphan Google account and a door user with no access.
	if err := e.requirePolicy(ctx); err != nil {
		e.recordErr(sum, "provision withheld", err, "wix_member_id", wixID)
		return ""
	}
	wm, err := retry(ctx, e.log, "wix.GetMember", func() (wix.Member, error) {
		return e.wix.GetMember(ctx, wixID)
	})
	if err != nil {
		e.recordErr(sum, "get wix member failed", err, "wix_member_id", wixID)
		return ""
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
			return ""
		}
		e.log.Debug("member provisioned without google (GOOGLE_PROVISIONING=off)", "member_id", row.ID, "wix_member_id", wixID)
		e.completeUnifi(ctx, row, sum)
		return row.ID
	}

	email, err := PickUsername(ctx, wm.FirstName, wm.LastName, e.opt.WorkspaceDomain, e.dir.UserExists)
	if err != nil {
		e.recordErr(sum, "pick username failed", err, "wix_member_id", wixID)
		return ""
	}
	tempPW := onboarding.GenerateRandomPassword()

	// Google first; persist immediately after so a crash can't orphan the account.
	googleID, err := e.createGoogleUser(ctx, wm.FirstName, wm.LastName, email, tempPW, personal)
	if err != nil {
		e.recordErr(sum, "create google user failed", err, "email", email)
		return ""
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
		return ""
	}
	e.log.Debug("member provisioned in google", "member_id", row.ID, "wix_member_id", wixID, "google_user_id", googleID)

	// UniFi side; recoverable next cycle if it fails (row already exists).
	e.completeUnifi(ctx, row, sum)

	// Welcome email; on failure leave welcome_sent=0 for the retry path.
	if e.welcomeOn() && e.sendWelcome(ctx, row, email, tempPW) {
		sum.WelcomeSent++
	}
	return row.ID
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

// createUnifiUser creates the door user. A 409 conflict is returned as is:
// completeUnifi handles it (see adoptAfterConflict), since whether the
// conflicting user may be adopted depends on the member rows, not just the
// email.
func (e *Engine) createUnifiUser(ctx context.Context, first, last, email string) (string, error) {
	return retry(ctx, e.log, "unifi.CreateUser", func() (string, error) {
		return e.door.CreateUser(ctx, first, last, email)
	})
}

// completeUnifi gives a row that lacks one a UniFi door user: it adopts an
// existing door user with the member's personal email when one is free (see
// findAdoptableUnifiUser), else creates one, and makes sure it has the base
// access policy. The door user's email is the member's personal email, not their Google/org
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
	match, err := e.findAdoptableUnifiUser(ctx, row)
	if err != nil {
		// Creating blind could duplicate a door user the listing would have
		// found; the next pass retries.
		e.recordErr(sum, "look up existing unifi user failed", err, "email", row.GoogleEmail)
		return false
	}
	if match.Ambiguous > 1 {
		e.recordAmbiguous(sum, row, match.Ambiguous)
		return false
	}
	existing, found := match.User, match.Found
	var unifiID string
	if !found {
		id, err := e.createUnifiUser(ctx, row.FirstName, row.LastName, row.PersonalEmail)
		switch {
		case err == nil:
			unifiID = id
			if err := e.door.AssignPolicy(ctx, unifiID, e.opt.BaseAccessPolicyID); err != nil {
				e.recordErr(sum, "assign unifi policy failed; member has no door access until repaired", err,
					"email", row.GoogleEmail, "member_id", row.ID, "unifi_user_id", unifiID, "policy_id", e.opt.BaseAccessPolicyID)
				// Fall through and persist the id so we don't recreate the door user next
				// cycle; the fix_unifi_policy repair step assigns the policy later.
			} else {
				e.log.Debug("unifi policy assigned", "member_id", row.ID, "unifi_user_id", unifiID, "policy_id", e.opt.BaseAccessPolicyID)
			}
		case isConflict(err):
			if existing, found = e.adoptAfterConflict(ctx, row, err, sum); !found {
				return false
			}
		default:
			e.recordErr(sum, "create unifi user failed", err, "email", row.GoogleEmail)
			return false
		}
	}
	if found {
		unifiID = existing.ID
		if !e.adoptUnifiUser(ctx, row, existing, sum) {
			return false
		}
	}
	return e.linkUnifiID(ctx, row, unifiID, found, sum)
}

// linkUnifiID stores unifiID as row's door user.
func (e *Engine) linkUnifiID(ctx context.Context, row *domain.Member, unifiID string, adopted bool, sum *Summary) bool {
	row.UnifiUserID = unifiID
	if err := e.store.Upsert(ctx, row); err != nil {
		row.UnifiUserID = ""
		e.recordErr(sum, "persist unifi id failed", err, "email", row.GoogleEmail)
		return false
	}
	e.log.Debug("unifi door user linked", "member_id", row.ID, "unifi_user_id", unifiID, "adopted", adopted)
	return true
}

// planAdopt plans (and on an applied pass does) linking an active row that
// doorman doesn't create door users for — a manual member, a family
// dependent, a sponsor-covered Wix row — to the existing door user that
// matchAdoptable picks for it. Nothing is planned when there's no such user:
// the row stays a missing_unifi_account for an operator, as before. It never
// creates a door user.
func (e *Engine) planAdopt(ctx context.Context, plan []domain.PlannedAction, row *domain.Member, doors *doorPlan,
	policyErr error, apply bool, sum *Summary) []domain.PlannedAction {
	m, ok := doors.match(ctx, row)
	if !ok || !m.Found {
		return plan
	}
	reason := "active but missing UniFi door user; " + adoptNote(m.User)
	if policyErr != nil {
		reason += policyWithheld
	}
	e.log.Debug("decision: adopt unifi", "member_id", row.ID, "managed_by", row.ManagedBy, "unifi_user_id", m.User.ID)
	plan = append(plan, planAction(domain.ActionAdoptUnifi, row, reason))
	if apply && policyErr == nil {
		e.attempt(&plan[len(plan)-1], sum, func() bool { return e.adoptOnly(ctx, row, sum) })
	}
	return plan
}

// adoptOnly links row to its adoptable door user, re-checking the controller
// and the member rows first (an earlier action in the pass may have claimed
// it). Unlike completeUnifi it never creates one.
func (e *Engine) adoptOnly(ctx context.Context, row *domain.Member, sum *Summary) bool {
	match, err := e.findAdoptableUnifiUser(ctx, row)
	switch {
	case err != nil:
		e.recordErr(sum, "look up existing unifi user failed", err, "email", row.GoogleEmail)
		return false
	case match.Ambiguous > 1:
		e.recordAmbiguous(sum, row, match.Ambiguous)
		return false
	case !match.Found:
		e.log.Info("unifi user to adopt is gone or claimed; not linking", "member_id", row.ID)
		return false
	}
	if !e.adoptUnifiUser(ctx, row, match.User, sum) {
		return false
	}
	return e.linkUnifiID(ctx, row, match.User.ID, true, sum)
}

// adoptMatch is what matchAdoptable found for one member.
type adoptMatch struct {
	User  unifi.User // the door user to adopt, when Found
	Found bool
	// Owner is set when no user was adoptable but one with the member's email
	// belongs to another member, so a caller can say who has it.
	Owner *domain.Member
	// Ambiguous counts the unlinked users with the member's email when there
	// is more than one; none of them is adopted then (Found is false).
	Ambiguous int
}

// matchAdoptable picks the door user, among users, that row should adopt
// instead of getting a new one: the one whose email matches row's personal
// email (case-insensitively) and that no other row in rows points at — e.g. a
// returning member whose stale id was cleared, or someone migrated to a new
// controller but never relinked. Creating a second door user for them would
// leave two credentials for one person.
//
//   - A row with no personal email never matches.
//   - A user another row points at is never adopted, so two members don't
//     share one door user (Owner names that row).
//   - Two or more unlinked users with the email are ambiguous: picking one
//     would be a guess, so none is adopted (ambiguous matches are never guessed).
//
// It is the single rule behind the plan's wording (doorPlan), the check
// before creating (completeUnifi), and the 409 fallback (adoptAfterConflict).
func matchAdoptable(row *domain.Member, users []unifi.User, rows []*domain.Member) adoptMatch {
	var m adoptMatch
	if row.PersonalEmail == "" {
		return m
	}
	claimedBy := make(map[string]*domain.Member, len(rows))
	for _, r := range rows {
		if r.ID != row.ID && r.UnifiUserID != "" {
			claimedBy[r.UnifiUserID] = r
		}
	}
	var free []unifi.User
	for _, u := range users {
		if !strings.EqualFold(strings.TrimSpace(u.Email), strings.TrimSpace(row.PersonalEmail)) {
			continue
		}
		if other := claimedBy[u.ID]; other != nil {
			if m.Owner == nil {
				m.Owner = other
			}
			continue
		}
		free = append(free, u)
	}
	switch len(free) {
	case 0:
	case 1:
		m.User, m.Found, m.Owner = free[0], true, nil
	default:
		m.Ambiguous, m.Owner = len(free), nil
	}
	return m
}

// findAdoptableUnifiUser runs matchAdoptable against a fresh controller
// listing and the current member rows.
func (e *Engine) findAdoptableUnifiUser(ctx context.Context, row *domain.Member) (adoptMatch, error) {
	if row.PersonalEmail == "" {
		return adoptMatch{}, nil
	}
	users, err := retry(ctx, e.log, "unifi.ListUsers", func() ([]unifi.User, error) {
		return e.door.ListUsers(ctx)
	})
	if err != nil {
		return adoptMatch{}, err
	}
	rows, err := e.store.ListAll(ctx)
	if err != nil {
		return adoptMatch{}, err
	}
	return matchAdoptable(row, users, rows), nil
}

// recordAmbiguous reports n unlinked door users sharing row's email: nothing
// is adopted or created until an operator removes or re-emails the extras.
func (e *Engine) recordAmbiguous(sum *Summary, row *domain.Member, n int) {
	e.recordErr(sum, fmt.Sprintf("%d unlinked UniFi users have this member's personal email; not adopting or "+
		"creating one until the extras are removed or given another email in UniFi", n),
		errors.New("ambiguous unifi user match"), "member_id", row.ID, "email", row.PersonalEmail)
}

// adoptAfterConflict handles a 409 from CreateUser: UniFi already has a user
// with this email. That's usually our own create whose response was lost (so
// the retry conflicted), or a user made in the console since completeUnifi's
// first listing. Either way it goes through the same rules as that listing:
// a user no other member points at is returned for adoptUnifiUser, and one
// another member owns is never linked or changed — almost certainly the same
// person with two member rows, which needs an operator. Records an error and
// returns false when there is nothing to adopt.
func (e *Engine) adoptAfterConflict(ctx context.Context, row *domain.Member, conflict error, sum *Summary) (unifi.User, bool) {
	match, err := e.findAdoptableUnifiUser(ctx, row)
	owner := match.Owner
	switch {
	case err != nil:
		e.recordErr(sum, "look up unifi user after create conflict failed", err, "email", row.GoogleEmail)
		return unifi.User{}, false
	case match.Found:
		e.log.Warn("unifi create conflict; adopting the existing door user", "member_id", row.ID, "unifi_user_id", match.User.ID)
		return match.User, true
	case match.Ambiguous > 1:
		e.recordAmbiguous(sum, row, match.Ambiguous)
		return unifi.User{}, false
	case owner != nil:
		e.recordErr(sum, fmt.Sprintf("unifi create conflict: the door user with this member's personal email already "+
			"belongs to member %s %s (%s); same person with two member rows? Not linked", owner.FirstName, owner.LastName, owner.ID),
			conflict, "member_id", row.ID, "other_member_id", owner.ID, "unifi_user_id", owner.UnifiUserID)
		return unifi.User{}, false
	default:
		e.recordErr(sum, "unifi create conflict but no matching door user found", conflict,
			"member_id", row.ID, "email", row.PersonalEmail)
		return unifi.User{}, false
	}
}

// adoptUnifiUser readies an existing door user for row: reactivates it if it
// was deactivated (completeUnifi only runs for a row meant to have door
// access) and adds the base policy alongside any it already has. A failed
// reactivate returns false so nothing is linked; a failed policy add is left
// for the fix_unifi_policy repair step, like a failed AssignPolicy on create.
func (e *Engine) adoptUnifiUser(ctx context.Context, row *domain.Member, u unifi.User, sum *Summary) bool {
	e.log.Warn("adopting existing unifi user by personal email instead of creating one",
		"member_id", row.ID, "unifi_user_id", u.ID, "unifi_status", u.Status)
	if !u.IsActive() {
		if err := retryErr(ctx, e.log, "unifi.Reactivate", func() error {
			return e.door.Reactivate(ctx, u.ID)
		}); err != nil {
			e.recordErr(sum, "reactivate adopted unifi user failed", err, "email", row.GoogleEmail, "unifi_user_id", u.ID)
			return false
		}
	}
	if !u.HasPolicy(e.opt.BaseAccessPolicyID) {
		if err := e.door.EnsurePolicy(ctx, u, e.opt.BaseAccessPolicyID); err != nil {
			e.recordErr(sum, "add unifi policy to adopted user failed; member has no door access until repaired", err,
				"email", row.GoogleEmail, "member_id", row.ID, "unifi_user_id", u.ID, "policy_id", e.opt.BaseAccessPolicyID)
		}
	}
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
//
// A row with no UniFi id (never had one, or a stale one was cleared) has no
// door user to reactivate. With createDoor set it gets one via completeUnifi
// in the same call — adopted by email if the person is already on the
// controller — rather than coming back active with no door access. createDoor
// is for rows doorman provisions doors for on its own (own-plan Wix members,
// and manual members on an operator's explicit Reactivate); a family
// dependent without one is only linked to an existing door user, by a later
// pass's adopt step (planAdopt). A failed door user doesn't undo the reactivation: the row is still
// marked active and the error is recorded in sum, and for own-plan members
// the next pass's "complete UniFi" step retries.
func (e *Engine) reactivate(ctx context.Context, row *domain.Member, sum *Summary, createDoor bool) bool {
	// A role member's Google account comes back only if a Google role is
	// what held it open (planRoleGoogle decides the rest).
	var done []string // steps already carried out, for a later step's error
	if row.GoogleEmail != "" && e.googleOn() && (row.ManagedBy != domain.ManagedByUnifi || row.GoogleFromRole) {
		if err := retryErr(ctx, e.log, "google.Reactivate", func() error {
			return e.dir.Reactivate(ctx, row.GoogleEmail)
		}); err != nil {
			e.recordErr(sum, "reactivate google failed", err, "email", row.GoogleEmail)
			return false
		}
		done = append(done, "Google reactivated")
	}
	if row.UnifiUserID != "" {
		if err := retryErr(ctx, e.log, "unifi.Reactivate", func() error {
			return e.door.Reactivate(ctx, row.UnifiUserID)
		}); err != nil {
			e.recordErr(sum, "reactivate unifi failed"+alreadyDone(done), err, "email", row.GoogleEmail)
			return false
		}
		done = append(done, "UniFi reactivated")
	}
	if err := e.store.SetStatus(ctx, row.ID, domain.StatusMemberActive); err != nil {
		e.recordErr(sum, "set status active failed"+alreadyDone(done), err, "email", row.GoogleEmail)
		return false
	}
	row.Status = domain.StatusMemberActive
	if row.UnifiUserID == "" && createDoor {
		e.completeUnifi(ctx, row, sum)
	}
	e.log.Debug("member reactivated", "member_id", row.ID, "google", row.GoogleEmail != "" && e.googleOn(), "unifi", row.UnifiUserID != "")
	return true
}

// deprovision suspends (never deletes — PLAN §7) a member across both systems.
func (e *Engine) deprovision(ctx context.Context, row *domain.Member, sum *Summary) bool {
	var done []string // steps already carried out, for a later step's error
	if row.GoogleEmail != "" && e.googleOn() {
		if err := retryErr(ctx, e.log, "google.SuspendUser", func() error {
			return e.dir.SuspendUser(ctx, row.GoogleEmail)
		}); err != nil {
			e.recordErr(sum, "suspend google failed", err, "email", row.GoogleEmail)
			return false
		}
		done = append(done, "Google suspended")
	}
	if row.UnifiUserID != "" {
		if err := retryErr(ctx, e.log, "unifi.Deactivate", func() error {
			return e.door.Deactivate(ctx, row.UnifiUserID)
		}); err != nil {
			e.recordErr(sum, "deactivate unifi failed"+alreadyDone(done), err, "email", row.GoogleEmail)
			return false
		}
		done = append(done, "UniFi deactivated")
	}
	if err := e.store.SetStatus(ctx, row.ID, domain.StatusMemberSuspended); err != nil {
		e.recordErr(sum, "set status suspended failed"+alreadyDone(done), err, "email", row.GoogleEmail)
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

// Order anomaly error prefixes: the run's error line for each starts with one
// of these, followed by the order ids.
const (
	UnknownStatusError = "wix orders with unrecognized status"
	BadEndDateError    = "wix orders with an unparseable end date; read as open-ended"
)

// checkOrderAnomalies flags Wix orders that could silently skew entitlement,
// recording a pass error for each kind it finds:
//
//   - an unrecognized status entitles no one, so a Wix enum change would read
//     as "these people lapsed". It returns a reason that withholds all of the
//     pass's suspensions (see suspendGuard); "" when every status is known.
//   - an end date that didn't parse reads as open-ended, which for a CANCELED
//     order means entitled indefinitely. That errs toward keeping access, so
//     it's recorded but withholds nothing.
//
// An order with no buyer id can never match a member; that's only logged.
func (e *Engine) checkOrderAnomalies(orders []domain.Order, sum *Summary) (untrusted string) {
	var unknown, badEnd, noBuyer []string
	for _, o := range orders {
		if !o.Status.Known() {
			unknown = append(unknown, o.ID+":"+string(o.Status))
		}
		if o.BadEndDate != "" {
			badEnd = append(badEnd, fmt.Sprintf("%s:%q", o.ID, o.BadEndDate))
		}
		if o.BuyerMemberID == "" {
			noBuyer = append(noBuyer, o.ID)
		}
	}
	if len(unknown) > 0 {
		e.recordErr(sum, UnknownStatusError, errors.New(strings.Join(capIDs(unknown), ", ")))
		untrusted = fmt.Sprintf("Wix sent an order status doorman doesn't recognize (%s), so this read can't be trusted",
			strings.Join(capIDs(unknown), ", "))
	}
	if len(badEnd) > 0 {
		e.recordErr(sum, BadEndDateError, errors.New(strings.Join(capIDs(badEnd), ", ")))
	}
	if len(noBuyer) > 0 {
		e.log.Debug("wix orders with no buyer member id", "count", len(noBuyer), "orders", capIDs(noBuyer))
	}
	return untrusted
}

// capIDs bounds a logged id list so a pathological read can't flood the log.
func capIDs(ids []string) []string {
	const max = 20
	if len(ids) > max {
		return append(ids[:max:max], fmt.Sprintf("…and %d more", len(ids)-max))
	}
	return ids
}

// doorPlan words the plan for a member about to get a door user: whether the
// pass will adopt an existing UniFi user or create one (see matchAdoptable).
// It lists the controller at most once per pass, and only if some action
// needs it. It's for the plan text only: completeUnifi re-lists before acting,
// since an earlier action in the same pass may have created or claimed a user.
type doorPlan struct {
	e      *Engine
	rows   []*domain.Member
	users  []unifi.User
	err    error
	listed bool
}

// match runs matchAdoptable for row against the pass's one listing. ok is
// false when the listing failed.
func (d *doorPlan) match(ctx context.Context, row *domain.Member) (adoptMatch, bool) {
	if !d.listed {
		d.listed = true
		d.users, d.err = retry(ctx, d.e.log, "unifi.ListUsers", func() ([]unifi.User, error) {
			return d.e.door.ListUsers(ctx)
		})
	}
	if d.err != nil {
		return adoptMatch{}, false
	}
	return matchAdoptable(row, d.users, d.rows), true
}

// adoptNote words adopting u in the plan.
func adoptNote(u unifi.User) string {
	state := ""
	if !u.IsActive() {
		state = ", deactivated, will reactivate"
	}
	return fmt.Sprintf("will adopt existing UniFi user %s (%s%s)",
		strings.TrimSpace(u.FirstName+" "+u.LastName), u.Email, state)
}

func (d *doorPlan) note(ctx context.Context, row *domain.Member) string {
	m, ok := d.match(ctx, row)
	if !ok {
		return "will adopt or create one (couldn't list UniFi users to say which)"
	}
	switch {
	case m.Found:
		return adoptNote(m.User)
	case m.Ambiguous > 1:
		return fmt.Sprintf("won't adopt or create one (WITHHELD: %d unlinked UniFi users have %s; "+
			"remove or re-email the extras in UniFi)", m.Ambiguous, row.PersonalEmail)
	case m.Owner != nil:
		return fmt.Sprintf("will create a new UniFi user (the one with %s belongs to %s %s, so it won't be adopted)",
			row.PersonalEmail, m.Owner.FirstName, m.Owner.LastName)
	default:
		return "will create a new UniFi user"
	}
}
