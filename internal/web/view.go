// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/link"
	"github.com/cfmakers/doorman/internal/reconcile"
	"github.com/cfmakers/doorman/internal/unifi"
)

// memberView pairs a member row with its cached cross-system status for
// rendering. HasStatus is false when no snapshot pass has run yet for this
// member (e.g. it was just provisioned).
type memberView struct {
	Member    *domain.Member
	Status    domain.MemberStatus
	HasStatus bool
	// SponsorName is the resolved display name of Member.SponsorID, set only for
	// ManagedByFamily rows. Empty means the sponsor row is gone or invalid — the
	// same condition the reconcile snapshot flags as the "sponsor_missing"
	// problem (see internal/reconcile/snapshot.go).
	SponsorName string
	// SponsorExists is true when Member.SponsorID names a member row that
	// still exists (valid sponsor or not) — distinguishing "sponsor row gone"
	// (an orphan on /families) from a sponsor that merely has no name on file.
	SponsorExists bool
	// Dependents lists the family-managed members whose SponsorID points at
	// this member, for the member detail page's "Dependents" section. Only
	// ever populated for ManagedByWix rows; nil for everyone else, which is
	// also what a Wix member with no dependents gets, so member.templ needs
	// only a single len() check.
	Dependents []dependentView
	// CanWrite mirrors linksView.HasRunner: true when this process owns the
	// state database and can mutate a manual member (create/edit/deprovision/
	// reactivate/delete), so the detail page can show or hide those actions.
	CanWrite bool
	// Notice is a one-off confirmation shown above the page, read from the
	// redirect's query (see clearNotice, waiverNotice).
	Notice string
	// WaiverLinks and Exemption are the member's manual waiver links and
	// waiver exemption (see waivers.go). Set only on the member page.
	WaiverLinks []waiverLinkView
	Exemption   *domain.WaiverExemption
	// Activity is the member's latest audit rows, newest first, and
	// ActivityMore says there are older ones than these (see memberActivity).
	// Set only on the member page.
	Activity     []auditView
	ActivityMore bool
}

// dependentView is one row under a sponsor's Dependents section: a
// family-managed member whose access rides on the sponsor's entitlement.
type dependentView struct {
	ID     string
	Name   string
	Status string // domain.StatusMemberActive | domain.StatusMemberSuspended
}

// problemLabelText maps a machine problem code (see internal/audit and
// internal/reconcile/snapshot.go) to the text shown on the dashboard.
var problemLabelText = map[string]string{
	"no_access_method":         "No access method",
	"missing_policy":           "Missing access policy",
	"org_domain_email":         "Org-domain email on UniFi",
	"no_email":                 "No email (UniFi)",
	"no_name":                  "No name (UniFi)",
	"missing_unifi_account":    "Missing UniFi account",
	"stale_unifi_id":           "Stale UniFi id (not on controller)",
	"missing_google_account":   "Missing Google account",
	"google_suspended_drift":   "Google suspended (member active)",
	"unifi_inactive_drift":     "UniFi deactivated (member active)",
	"unentitled_still_active":  "Unentitled but still active",
	"wix_ending_soon":          "Wix plan ending soon",
	"entitled_not_provisioned": "Entitled, not yet provisioned",
	"orphan_account":           "Orphan Google account",
	"orphan_active_door":       "Orphan active door user",
	"orphan_inactive_door":     "Orphan deactivated door user",
	"orphan_account_suspended": "Orphan suspended Google account",
	"wix_canceled_unlinked":    "Canceled Wix member, not linked",
	"sponsor_missing":          "Family sponsor missing or no longer Wix-managed",
	"missing_waiver":           "No signed waiver",
	"underage_waiver":          "Waiver not valid (signed under 18, or no readable date of birth)",
	"minor_now_adult":          "Covered as a minor but has turned 18",
	"waiver_pin_unusable":      "Waiver PIN can't be used (set a PIN by hand in UniFi)",
}

// waiverProblemCodes are the problems whose Problems-page group shows how the
// member's waiver matched (MemberStatus.WaiverVia).
var waiverProblemCodes = map[string]bool{
	"missing_waiver": true, "underage_waiver": true, "minor_now_adult": true, "waiver_pin_unusable": true,
}

// memberFormView is the "add/edit manual member" form's state: the current
// field values (repopulated on a validation error so the operator doesn't
// retype everything) plus which mode it's in.
type memberFormView struct {
	Editing                    bool // false = create (/members/new), true = edit (/members/{id}/edit)
	ID                         string
	First, Last, PersonalEmail string
	WithGoogle, WithUnifi      bool // create-only toggles; ignored when Editing
	Error                      string
}

// dependentFormView is the "add family member" form's state, scoped to one
// sponsor: the sponsor's identity, the current field values (repopulated on
// a validation error), and whether the cached snapshot positively shows the
// sponsor isn't currently entitled.
type dependentFormView struct {
	SponsorID   string
	SponsorName string
	// SponsorKnownUnentitled is true only when the sponsor has a snapshot AND
	// it says WixEntitled==false — not merely "no snapshot yet" (e.g. a
	// sponsor just linked, before the first reconcile pass) — driving the
	// "starts suspended" warning. It's advisory only: ProvisionDependent
	// re-checks live Wix data at submit time regardless, so a stale/missing
	// cache here never causes a wrong provisioning decision, only a
	// possibly-missing warning.
	SponsorKnownUnentitled     bool
	First, Last, PersonalEmail string
	WithGoogle, WithUnifi      bool
	Error                      string
}

// dependentFormConfirm is the onsubmit confirm text for the "add family
// member" form — spelling out the "starts suspended" consequence when the
// sponsor is known not to be currently entitled, matching linkConfirm's
// wix_canceled_unlinked case.
func dependentFormConfirm(fv dependentFormView) string {
	name := fv.First + " " + fv.Last
	if fv.SponsorKnownUnentitled {
		return fmt.Sprintf("Add %s as %s's dependent? %s is not currently entitled, so %s's Google/UniFi "+
			"access will start suspended. Continue?", name, fv.SponsorName, fv.SponsorName, name)
	}
	return fmt.Sprintf("Add %s as %s's dependent? This provisions their Google/UniFi access now.", name, fv.SponsorName)
}

// linkExistingCandidate is one selectable option in the "link existing
// member" form's dropdown: an existing manual member, or a non-entitled
// Wix-managed member (e.g. a lapsed individual subscriber), who could become
// this sponsor's dependent. Note, when set, distinguishes the latter in the
// dropdown label.
type linkExistingCandidate struct {
	ID   string
	Name string
	Note string
}

// linkExistingFormView is the "link existing member" form's state, scoped to
// one sponsor: the sponsor's identity, the manual members available to pick
// from, and the currently-selected one (repopulated on a validation error).
type linkExistingFormView struct {
	SponsorID   string
	SponsorName string
	Candidates  []linkExistingCandidate
	SelectedID  string
	Error       string
}

// linkExistingConfirm is the onsubmit confirm text for the "link existing
// member" form, naming the picked candidate when one is selected.
func linkExistingConfirm(fv linkExistingFormView) string {
	name := "this member"
	for _, c := range fv.Candidates {
		if c.ID == fv.SelectedID {
			name = c.Name
			break
		}
	}
	return fmt.Sprintf("Link %s as %s's family dependent? Their Google/UniFi access will be entitled by %s's "+
		"membership whenever their own Wix subscription isn't active. This only updates doorman's own records.",
		name, fv.SponsorName, fv.SponsorName)
}

// overviewView is everything the overview page and its polling panel need.
type overviewView struct {
	LastRun        *domain.ReconcileRun  // latest completed pass, nil if none yet
	Runs           []domain.ReconcileRun // recent passes, newest first
	ProblemCount   int
	UnmatchedCount int
	// OrphanCount is the number of dependents whose sponsor row no longer
	// exists (the /families page's orphans section).
	OrphanCount int
}

// planView is everything the /plan page (and its polling panel fragment) needs:
// the most recent pass and its pending actions, a short history of recent passes,
// and the runner state that decides whether the trigger buttons show.
type planView struct {
	LatestRun *domain.ReconcileRun   // nil until at least one pass has run
	Actions   []domain.PlannedAction // actions recorded for LatestRun
	Recent    []domain.ReconcileRun  // recent passes, newest first (for the history table)
	HasRunner bool                   // reconcile credentials present → show trigger buttons
	// ApplyEnabled reports whether the periodic loop itself applies (sync mode).
	// It does NOT gate the "Run full sync" button — a human can trigger a
	// full, mutating pass from this page even when the loop is passive (check
	// mode); this only drives the explanatory copy around that asymmetry.
	ApplyEnabled bool
	Running      bool                           // a pass is in flight right now
	Statuses     map[string]domain.MemberStatus // latest cached cross-system status, keyed by member id
}

// diagnosticsView is everything the /diagnostics page (and its results
// fragment) needs: whether this process can run probes at all, and the
// outcome of the last run, if any.
type diagnosticsView struct {
	HasRunner bool // reconcile credentials present → show the "Run checks" button
	Ran       bool // probes have been run this page load
	Checks    []domain.Check
}

// linksView is everything the /links page needs: the proposals split by
// confidence tier, plus what this process is allowed to do about them.
type linksView struct {
	EmailMatches  []link.Candidate       // exact email match — linking is local-only
	NameMatches   []link.Candidate       // name match, emails differ — may correct a UniFi email
	FamilyMatches []link.FamilyCandidate // shared last name with an existing sponsor — always local-only
	HasRunner     bool                   // this process owns the state database → links can be applied
	ApplyEnabled  bool                   // …and may mutate UniFi, which the name-match tier needs
	Bulk          *linkBulkResult        // set only right after a bulk apply, to report the outcome
	Waivers       []waiverEntryView      // unmatched waivers, with suggested members
	Notice        string                 // a waiver action's confirmation (see waiverNotice)
}

// Total is the number of proposals on offer, for the page's summary line.
func (lv linksView) Total() int {
	return len(lv.EmailMatches) + len(lv.NameMatches) + len(lv.FamilyMatches)
}

// linkBulkResult reports the outcome of a POST /links/apply-bulk request, so the
// re-rendered list can tell the operator which of their selections landed
// instead of the failures just silently staying in the list.
type linkBulkResult struct {
	Attempted int // how many ids were posted, after de-duping
	Applied   int
	Failed    []linkFailure
}

// linkFailure is one proposal a bulk apply couldn't link. Label is empty for
// the aggregated "no longer current" bucket, since a stale id carries no
// candidate to read a name off of.
type linkFailure struct {
	Label  string
	Reason string
}

// linkSide is one system's entry in a proposal row, flattened for rendering.
type linkSide struct {
	System string // "Wix" | "Google" | "UniFi" | "Sponsor"
	Label  string
	Email  string
	Detail string
	Found  bool // false renders a "nothing to link" placeholder
	// BadgeText, when non-empty, flags the account's own current status —
	// canceled/suspended/deactivated — as opposed to the link-confirm area's
	// badges, which describe what confirming the link is about to do.
	BadgeClass, BadgeText string
	// Href, when non-empty, makes Label a link to /members/{id} — set only for
	// the family tier's Sponsor side, which (unlike the Wix/Google/UniFi
	// sides) names a real doorman member row. Empty renders Label as plain
	// text, as every other side does.
	Href string
}

// sideStatusBadge reports the (class, text) pill for an unmatched entry's own
// account status, or ("", "") if it's in the ordinary state for its source.
func sideStatusBadge(e domain.UnmatchedEntry) (class, text string) {
	switch e.Problem {
	case "wix_canceled_unlinked":
		return "warn", "canceled"
	case "orphan_account_suspended":
		return "warn", "suspended"
	case "orphan_inactive_door":
		return "warn", "deactivated"
	}
	return "", ""
}

// linkSides flattens a candidate into the fixed Wix/Google/UniFi column order.
func linkSides(c link.Candidate) []linkSide {
	wix := linkSide{System: "Wix", Label: c.Wix.Label, Email: c.Wix.Email, Detail: c.Wix.Detail, Found: true}
	wix.BadgeClass, wix.BadgeText = sideStatusBadge(c.Wix)
	sides := []linkSide{wix}
	if c.Google != nil {
		g := linkSide{System: "Google", Label: c.Google.Label, Email: c.Google.Email, Found: true}
		g.BadgeClass, g.BadgeText = sideStatusBadge(*c.Google)
		sides = append(sides, g)
	} else {
		sides = append(sides, linkSide{System: "Google"})
	}
	if c.Unifi != nil {
		u := linkSide{System: "UniFi", Label: c.Unifi.Label, Email: c.Unifi.Email, Found: true}
		if c.EmailFix != nil {
			u.Detail = "email → " + c.EmailFix.Wanted
		}
		u.BadgeClass, u.BadgeText = sideStatusBadge(*c.Unifi)
		sides = append(sides, u)
	} else {
		sides = append(sides, linkSide{System: "UniFi"})
	}
	return sides
}

// familySides flattens a family candidate into the fixed Sponsor/Google/UniFi
// column order, mirroring linkSides — the sponsor takes the anchor column Wix
// occupies for the other two tiers, since a family candidate isn't anchored on
// a Wix orphan at all.
func familySides(c link.FamilyCandidate) []linkSide {
	sides := []linkSide{{System: "Sponsor", Label: c.SponsorName, Found: true, Href: "/members/" + c.SponsorID}}
	if c.Google != nil {
		g := linkSide{System: "Google", Label: c.Google.Label, Email: c.Google.Email, Found: true}
		g.BadgeClass, g.BadgeText = sideStatusBadge(*c.Google)
		sides = append(sides, g)
	} else {
		sides = append(sides, linkSide{System: "Google"})
	}
	if c.Unifi != nil {
		u := linkSide{System: "UniFi", Label: c.Unifi.Label, Email: c.Unifi.Email, Found: true}
		u.BadgeClass, u.BadgeText = sideStatusBadge(*c.Unifi)
		sides = append(sides, u)
	} else {
		sides = append(sides, linkSide{System: "UniFi"})
	}
	return sides
}

// familySelectableCount mirrors linkSelectableCount for the family tier, which
// never needs apply mode (no UniFi email correction) — every proposal counts
// as long as this process can write to the store at all.
func familySelectableCount(candidates []link.FamilyCandidate, lv linksView) int {
	if !lv.HasRunner {
		return 0
	}
	return len(candidates)
}

// familyConfirm is the hx-confirm text for a family-match proposal.
func familyConfirm(c link.FamilyCandidate) string {
	return fmt.Sprintf("Link these accounts as %s's dependent? Their Google/UniFi access will follow %s's "+
		"membership from now on. This only updates doorman's own records.", c.SponsorName, c.SponsorName)
}

// linkSelectableCount is how many of the given proposals can currently be
// checked for a bulk apply — mirrors the per-row Link button's own enabled
// condition, so a row that can't be linked alone can't be bulk-selected either.
func linkSelectableCount(candidates []link.Candidate, lv linksView) int {
	if !lv.HasRunner {
		return 0
	}
	n := 0
	for _, c := range candidates {
		if !c.NeedsApply() || lv.ApplyEnabled {
			n++
		}
	}
	return n
}

// linkConfirm is the hx-confirm text for a proposal: the name-match tier spells
// out the UniFi email rewrite, since that one edits a live door user.
func linkConfirm(c link.Candidate) string {
	if c.Wix.Problem == "wix_canceled_unlinked" {
		return fmt.Sprintf("This Wix subscription is canceled. Linking will cause the next sync pass to "+
			"suspend %s's Google account and remove UniFi door access. Continue?", c.Wix.Label)
	}
	if c.EmailFix != nil {
		return fmt.Sprintf("This changes the UniFi user's email from %s to %s, then links these accounts to %s. Continue?",
			c.EmailFix.Current, c.EmailFix.Wanted, c.Wix.Label)
	}
	return fmt.Sprintf("Link these accounts to %s? This only updates doorman's own records.", c.Wix.Label)
}

// deprovisionConfirm, reactivateConfirm, and deleteConfirm are the hx-confirm
// texts for the three manual-member action buttons on the member detail
// page. Each states exactly what will and won't happen, per the split
// between deprovisioning (suspend access, keep the row) and deleting
// (remove the row, don't touch access) — see reconcile.DeprovisionManual/
// ReactivateManual/DeleteManual.
func deprovisionConfirm(name string) string {
	return fmt.Sprintf("Suspend %s's Google account and remove UniFi door access? "+
		"They will stay in the member list as suspended — this does not delete their record.", name)
}

func reactivateConfirm(name string) string {
	return fmt.Sprintf("Restore %s's Google account and UniFi door access?", name)
}

func deleteConfirm(name string) string {
	return fmt.Sprintf("Permanently delete %s from doorman's database? This does NOT suspend or remove "+
		"their Google account or UniFi door access — deprovision them first if you want those removed too.", name)
}

func resendWelcomeConfirm(name string) string {
	return fmt.Sprintf("Reset %s's Google password and re-send the welcome email to their personal address?", name)
}

// planActionOrder fixes the display order and heading for each action type.
var planActionOrder = []struct{ typ, label string }{
	{domain.ActionProvision, "Provision new member"},
	{domain.ActionProvisionRole, "Add role member from UniFi group"},
	{domain.ActionConvertToRole, "Convert manual member to role member"},
	{domain.ActionReactivate, "Reactivate member"},
	{domain.ActionCompleteUnifi, "Create missing UniFi door user"},
	{domain.ActionAdoptUnifi, "Link existing UniFi door user"},
	{domain.ActionFixUnifiDrift, "Restore UniFi door access (drift)"},
	{domain.ActionFixUnifiPolicy, "Assign missing UniFi access policy"},
	{domain.ActionUpdateName, "Update name from Wix"},
	{domain.ActionSetPIN, "Set door PIN from waiver"},
	{domain.ActionCreateGoogle, "Create Google account (role)"},
	{domain.ActionRestoreGoogle, "Reactivate Google account (role)"},
	{domain.ActionSuspendGoogle, "Suspend Google account, keep door access (role)"},
	{domain.ActionDeprovision, "Suspend (no longer entitled)"},
	{domain.ActionResendWelcome, "Resend welcome email"},
}

type actionGroup struct {
	Type    string
	Label   string
	Actions []domain.PlannedAction
	// HasOutcome is set when any action records what an applied pass did
	// with it, so the group shows a Result column.
	HasOutcome bool
}

// groupActions buckets planned actions by type into the fixed display order,
// omitting empty groups.
func groupActions(actions []domain.PlannedAction) []actionGroup {
	byType := make(map[string][]domain.PlannedAction)
	outcome := make(map[string]bool)
	for _, a := range actions {
		byType[a.Type] = append(byType[a.Type], a)
		if a.Outcome != "" {
			outcome[a.Type] = true
		}
	}
	out := make([]actionGroup, 0, len(planActionOrder))
	for _, g := range planActionOrder {
		if len(byType[g.typ]) > 0 {
			out = append(out, actionGroup{Type: g.typ, Label: g.label, Actions: byType[g.typ], HasOutcome: outcome[g.typ]})
		}
	}
	return out
}

// outcomeBadge returns the (class, text) pill for what an applied pass did
// with an action. An action that went through with an error in a later step
// is "applied, with errors".
func outcomeBadge(a domain.PlannedAction) (class, text string) {
	switch a.Outcome {
	case domain.OutcomeApplied:
		if a.Err != "" {
			return "warn", "applied, with errors"
		}
		return "ok", "applied"
	case domain.OutcomeFailed:
		return "bad", "failed"
	case domain.OutcomeNotAttempted:
		return "muted", "not attempted"
	}
	return "muted", "unknown"
}

// outcomeSummary says what an applied pass did with its plan, e.g. "This
// pass applied 2; 6 failed." It is "" when the actions record no outcome (a
// read-only pass, or one saved before outcomes were recorded).
func outcomeSummary(actions []domain.PlannedAction) string {
	var applied, failed, skipped int
	known := false
	for _, a := range actions {
		switch a.Outcome {
		case domain.OutcomeApplied:
			applied++
		case domain.OutcomeFailed:
			failed++
		case domain.OutcomeNotAttempted:
			skipped++
		default:
			continue
		}
		known = true
	}
	if !known {
		return ""
	}
	out := fmt.Sprintf("This pass applied %d", applied)
	if failed > 0 {
		out += fmt.Sprintf("; %d failed", failed)
	}
	if skipped > 0 {
		out += fmt.Sprintf("; %d not attempted", skipped)
	}
	return out + "."
}

// runModeBadge returns the (class, text) pill describing whether a pass mutated.
func runModeBadge(run domain.ReconcileRun) (class, text string) {
	if run.Failed {
		return "bad", "failed"
	}
	if run.DryRun {
		return "muted", "read-only"
	}
	return "ok", "applied"
}

// modeBadge returns the (class, text) pill for the process's run mode (see
// config.Mode), shown in the header. An unrecognized/empty mode renders
// nothing distinctive rather than failing — the header badge is informational.
func modeBadge(mode string) (class, text string) {
	switch mode {
	case "check":
		return "accent", "check"
	case "sync":
		return "warn", "sync"
	default:
		return "muted", "viewer"
	}
}

// planPoll is the panel's hx-trigger: poll fast while a pass runs, slowly when
// idle (to catch a pass triggered elsewhere).
func planPoll(running bool) string {
	if running {
		return "every 2s"
	}
	return "every 30s"
}

func problemLabels(codes []string) []string {
	out := make([]string, 0, len(codes))
	for _, c := range codes {
		if label, ok := problemLabelText[c]; ok {
			out = append(out, label)
		} else {
			out = append(out, c)
		}
	}
	return out
}

// ago renders a coarse, human-scale duration ("5m", "3h", "2d") since t, by
// the dashboard's clock (see withClock).
func ago(ctx context.Context, t time.Time) string {
	d := nowFrom(ctx).Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// planCell is the members table's Plan column as text — the Wix plan, the
// member's role from their UniFi user groups, or both ("Maker · Wired
// Wizards Mentor") — used as the column's sort key and search text, so
// manual members (who have no Wix plan) sort and search by role instead of
// all landing blank. MemberRows renders the role on its own line rather than
// this joined string.
func planCell(v memberView) string {
	plan, role := v.Status.WixPlanName, v.Status.UnifiRole
	switch {
	case plan == "":
		return role
	case role == "":
		return plan
	default:
		return plan + " · " + role
	}
}

// wixBadge, googleBadge, and unifiBadge return the (class, text) pair for the
// badge templ component. Keeping the decision logic as plain Go — rather than
// building markup here — keeps it unit-testable independent of rendering.
func wixBadge(v memberView) (class, text string) {
	if v.Member.ManagedBy == domain.ManagedByManual {
		return "muted", "N/A (manual)"
	}
	if v.Member.ManagedBy == domain.ManagedByUnifi {
		if !v.HasStatus {
			return "muted", "unknown"
		}
		if !v.Status.WixEntitled {
			return "bad", "no role"
		}
		return "ok", "N/A (role)"
	}
	if v.Member.ManagedBy == domain.ManagedByFamily {
		if !v.HasStatus {
			return "muted", "unknown"
		}
		if !v.Status.WixEntitled {
			return "bad", "unentitled (family)"
		}
		return "ok", "active (family)"
	}
	if !v.HasStatus {
		return "muted", "unknown"
	}
	if !v.Status.WixEntitled {
		status := v.Status.WixOrderStatus
		if status == "" {
			status = "unentitled"
		}
		return "bad", status
	}
	// A paused order keeps access (it's how admins comp free months; see
	// reconcile.IsEntitled), but say so: Wix has no resume date, so a
	// forgotten pause is free access with no end.
	if v.Status.WixOrderStatus == string(domain.StatusPaused) {
		return "warn", "paused (access kept)"
	}
	for _, p := range v.Status.Problems {
		if p == "wix_ending_soon" {
			return "warn", "ending soon"
		}
	}
	return "ok", "active"
}

// displayEmail is the dashboard's Email column: the Wix personal email, since
// that's the address a human actually recognizes, falling back to the
// generated Google email only when there's no personal email on file.
func displayEmail(m *domain.Member) string {
	if m.PersonalEmail != "" {
		return m.PersonalEmail
	}
	return m.GoogleEmail
}

func googleBadge(v memberView) (class, text string) {
	if !v.HasStatus || !v.Status.GoogleExists {
		return "muted", "none"
	}
	if v.Status.GoogleSuspended {
		return "bad", "suspended"
	}
	return "ok", "active"
}

func unifiBadge(v memberView) (class, text string) {
	if !v.HasStatus || !v.Status.UnifiExists {
		return "muted", "none"
	}
	if v.Status.UnifiStatus != unifi.StatusActive {
		return "bad", "deactivated"
	}
	return "ok", "active"
}

// waiverBadge returns the (class, text) pill for a member's waiver state
// (domain.WaiverState*).
func waiverBadge(state string) (class, text string) {
	switch state {
	case domain.WaiverStateValid:
		return "ok", "signed"
	case domain.WaiverStateMinor:
		return "ok", "covered as a minor"
	case domain.WaiverStateUnderage:
		return "bad", "not valid"
	case domain.WaiverStateExempt:
		return "accent", "exempt"
	default:
		return "warn", "no waiver"
	}
}

// waiverListBadge is waiverBadge for the members list, where a member with
// no waiver state yet (added since the last pass) shows as unknown rather
// than as missing a waiver.
func waiverListBadge(state string) (class, text string) {
	if state == "" {
		return "muted", "unknown"
	}
	return waiverBadge(state)
}

// anyWaiverState reports whether any member has a waiver state, i.e.
// waivers are on and have been pulled: the members list shows its Waiver
// column only then.
func anyWaiverState(views []memberView) bool {
	for _, v := range views {
		if v.Status.WaiverState != "" {
			return true
		}
	}
	return false
}

// memberColumns is the members table's column count, for the empty row's
// colspan.
func memberColumns(showWaivers bool) string {
	if showWaivers {
		return "8"
	}
	return "7"
}

// dependentStatusBadge returns the (class, text) pill for a family
// dependent's own Status on the sponsor's Dependents list (member.templ).
// Unlike wixBadge/googleBadge/unifiBadge this reads the plain Member.Status
// field directly — a dependent has no cross-system snapshot of its own to
// weigh, since its entitlement rides on the sponsor's.
// The Problems page reuses it for the stale_unifi_id group's Status column,
// where active vs suspended decides what clearing the id does next.
func dependentStatusBadge(status string) (class, text string) {
	if status == domain.StatusMemberActive {
		return "ok", "active"
	}
	return "bad", "suspended"
}

// auditView pairs an audit_log row with the member it targets, when that's
// knowable, for the audit page's Detail-cell link.
type auditView struct {
	Entry    domain.AuditEntry
	MemberID string // "" when the row doesn't target a still-existing member
	// Outcome marks a row that records something not done: "failed" for a
	// sync-pass action that errored, "withheld" for a safety guard that held
	// changes back, "" for everything else.
	Outcome string
}

// auditOutcome classifies a row for auditView.Outcome.
func auditOutcome(e domain.AuditEntry) string {
	switch {
	case e.Actor == reconcile.AuditActor && strings.HasSuffix(e.Action, reconcile.AuditFailedSuffix):
		return "failed"
	case e.Action == reconcile.AuditCreationsWithheld || e.Action == reconcile.AuditSuspensionsWithheld ||
		e.Action == reconcile.AuditPINsWithheld:
		return "withheld"
	}
	return ""
}

// auditViews wraps entries for rendering, linking TargetID to /members/{id}
// only for actions that actually record a member id there. That's every
// "member.*" action (member.create, member.deprovision, …) — but NOT
// "link.apply"/"link.apply_bulk", whose TargetID is a Wix external id for the
// email/name tiers (a member.SponsorID only for the family tier, which
// doesn't get a "member." prefix either) — so prefix-matching those would
// build a link to a Wix id, not a member id. memberIDs additionally guards
// against a "member.*" row whose target has since been deleted
// (member.delete's own row, most obviously).
func auditViews(entries []domain.AuditEntry, memberIDs map[string]bool) []auditView {
	out := make([]auditView, len(entries))
	for i, e := range entries {
		v := auditView{Entry: e, Outcome: auditOutcome(e)}
		if strings.HasPrefix(e.Action, "member.") && memberIDs[e.TargetID] {
			v.MemberID = e.TargetID
		}
		out[i] = v
	}
	return out
}

// memberAuditIDs lists the audit_log target ids that mean m: its own id, and
// the Wix, Google and UniFi ids it's linked to now, since a Links page apply
// and the unmatched list's dismiss/restore key their rows on an external id.
// Rows written under an id the member has since been unlinked from don't
// match. Emails aren't included: one can be reused or edited, so a failed
// creation keyed on an email could belong to someone else.
func memberAuditIDs(m *domain.Member) []string {
	var out []string
	for _, id := range []string{m.ID, m.WixMemberID, m.GoogleUserID, m.UnifiUserID} {
		if id != "" {
			out = append(out, id)
		}
	}
	return out
}

// statusView adapts the plan page's member-id-keyed status cache into the
// memberView shape googleBadge/unifiBadge expect, so a plan row can reuse the
// same badges as the member list without needing the full Member row.
func statusView(statuses map[string]domain.MemberStatus, memberID string) memberView {
	st, ok := statuses[memberID]
	return memberView{Status: st, HasStatus: ok}
}

// guardReasons picks the safety guards' lines out of a run's error messages
// (see reconcile.CreateGuardError and SuspendGuardError).
func guardReasons(messages []string) []string {
	var out []string
	for _, m := range messages {
		if strings.HasPrefix(m, reconcile.CreateGuardError+": ") || strings.HasPrefix(m, reconcile.SuspendGuardError+": ") ||
			strings.HasPrefix(m, reconcile.PINGuardError+": ") {
			out = append(out, m)
		}
	}
	return out
}

// createOverrideConfirm is the confirmation shown before overriding the
// mass-creation guard.
func createOverrideConfirm(n int) string {
	return fmt.Sprintf("This creates up to %d %s: Google accounts, UniFi door users, and welcome emails. "+
		"If the members database was lost or points at the wrong file, cancel and restore it first, "+
		"or every one of them becomes a duplicate. Continue?", n, plural(n, "member", "members"))
}

// pinOverrideConfirm is the confirmation shown before overriding the PIN
// guard.
func pinOverrideConfirm(n int) string {
	return fmt.Sprintf("This sets up to %d door %s in UniFi from members' waivers, only for door users with no PIN. "+
		"If the waivers matched the wrong people, cancel: they'd get someone else's PIN. Continue?",
		n, plural(n, "PIN", "PINs"))
}

// suspendOverrideConfirm is the confirmation shown before overriding the
// mass-suspension guard.
func suspendOverrideConfirm(n int) string {
	return fmt.Sprintf("This suspends up to %d %s in Google and UniFi. "+
		"If Wix returned bad or incomplete data, cancel: this would lock real members out. Continue?",
		n, plural(n, "member", "members"))
}
