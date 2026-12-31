// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package domain holds the core types shared across Doorman: members, orders,
// and the entitlement enums. These types are deliberately free of any I/O or
// vendor-specific concerns so the reconcile engine can be unit-tested in isolation.
package domain

import (
	"fmt"
	"net/url"
	"time"
)

// ManagedBy distinguishes Wix-driven members from manually-created ones,
// family dependents whose access rides on a sponsor's entitlement, and role
// members whose access comes from a UniFi Access user group (see
// reconcile.Roles).
const (
	ManagedByWix    = "wix"
	ManagedByManual = "manual"
	ManagedByFamily = "family"
	ManagedByUnifi  = "unifi"
)

// Member status values.
const (
	StatusMemberActive    = "active"
	StatusMemberSuspended = "suspended"
)

// Member is one person, correlated across Wix and UniFi Access.
// It is the in-memory shape of a row in the state store.
type Member struct {
	ID            string // internal UUID primary key
	WixMemberID   string // empty for manual and family members
	UnifiUserID   string // UniFi identity id
	FirstName     string
	LastName      string
	PersonalEmail string // member email (used for UniFi door user and waiver matching)
	PlanName      string
	ManagedBy     string // ManagedByWix | ManagedByManual | ManagedByFamily | ManagedByUnifi
	// SponsorID is the Member.ID of the entitled Wix member this member's access
	// can fall back to (see CanSponsor for the eligibility rule, and
	// reconcile.Resolve for the executable entitled(own) OR entitled(sponsor)
	// rule). Usually set alongside ManagedBy == ManagedByFamily, but it may also
	// be set on a ManagedByWix row that has its own (possibly lapsed) Wix order
	// — e.g. someone who joined individually, canceled, and is now covered by a
	// spouse's family plan without deleting their own Wix history.
	SponsorID string
	Status    string // StatusMemberActive | StatusMemberSuspended
	CreatedAt time.Time
	UpdatedAt time.Time
}

// CanSponsor reports why m is not eligible to sponsor a family dependent's
// entitlement, or nil if it is. Only a Wix-managed member may sponsor — a
// dependent can't sponsor another dependent (issue #57) — enforced wherever a
// SponsorID is assigned (LinkFamily, LinkExistingDependent, ProvisionDependent)
// and by reconcile.Resolve when deriving entitlement from it.
func CanSponsor(m *Member) error {
	if m == nil {
		return fmt.Errorf("sponsor not found")
	}
	if m.ManagedBy != ManagedByWix {
		return fmt.Errorf("sponsor %s is not a Wix-managed member", m.ID)
	}
	return nil
}

// OrderStatus mirrors the Wix pricing-plans order lifecycle.
type OrderStatus string

const (
	StatusActive    OrderStatus = "ACTIVE"
	StatusCanceled  OrderStatus = "CANCELED"
	StatusPaused    OrderStatus = "PAUSED"
	StatusEnded     OrderStatus = "ENDED"
	StatusDraft     OrderStatus = "DRAFT"
	StatusPending   OrderStatus = "PENDING"
	StatusUndefined OrderStatus = "UNDEFINED"
)

// Known reports whether s is a status doorman understands. An unknown one
// (a Wix enum change, say) entitles no one, so a pass that sees one can't
// trust its read and withholds suspensions. UNDEFINED is Wix's "unset" value,
// not a lifecycle state, so it counts as unknown.
func (s OrderStatus) Known() bool {
	switch s {
	case StatusActive, StatusCanceled, StatusPaused, StatusEnded, StatusDraft, StatusPending:
		return true
	}
	return false
}

// Order is a single Wix pricing-plan order. Entitlement is computed from these.
type Order struct {
	ID string
	// SubscriptionID is the id of the Wix subscription this order belongs to —
	// distinct from ID (see wix.wixOrder.SubscriptionID) and what
	// manage.wix.com's dashboard actually keys its per-subscription URL on
	// (issue #64's Wix deep link).
	SubscriptionID string
	Status         OrderStatus
	PlanName       string
	BuyerMemberID  string
	EndDate        *time.Time // nil = valid until canceled (lifetime / open-ended)
	// BadEndDate is the end date as Wix sent it when it didn't parse; EndDate
	// is nil then, which reads as open-ended. A pass records it as an error.
	BadEndDate string
}

// MemberStatus is the cached, cross-system live status for one member, rebuilt
// wholesale by the reconcile engine's read-only snapshot step every pass. The web
// dashboard reads this instead of calling Wix/UniFi itself.
type MemberStatus struct {
	MemberID       string
	WixOrderStatus string // "" for manual members (no Wix order at all)
	// WixSubscriptionID is the Wix subscription id backing WixOrderStatus's
	// order (a family row's sponsor order when WixEntitled rides on a
	// sponsor) — "" for manual members and anyone with no order at all. It
	// powers the member detail page's "open in Wix" deep link (issue #64):
	// manage.wix.com's per-subscription URL is keyed on this id, which is
	// distinct from both WixMemberID and the order's own id (see
	// wix.wixOrder.SubscriptionID).
	WixSubscriptionID string
	WixPlanName       string
	WixEndDate        *time.Time
	WixEntitled       bool
	UnifiExists       bool
	UnifiStatus       string
	// UnifiRole is the member's role from their UniFi Access user groups
	// ("Wired Wizards Mentor"), comma-joined if they're in several; "" when
	// in none. Display-only.
	UnifiRole         string
	UnifiHasPIN       bool
	UnifiHasNFC       bool
	UnifiHasTouchPass bool
	UnifiHasPolicy    bool
	// WaiverState is how the member's signed waiver stands (WaiverState*):
	// "" when waivers aren't configured or have never been pulled.
	WaiverState string
	// WaiverID is the matched waiver: their own, or for WaiverStateMinor the
	// parent's waiver that lists them. "" for WaiverStateNone.
	WaiverID       string
	WaiverSignedAt *time.Time
	// WaiverVia says how the waiver matched, for the member page: the email
	// it matched on, or whose waiver lists them as a minor.
	WaiverVia  string
	Problems   []string // problem codes, e.g. "no_access_method"
	SnapshotAt time.Time
}

// A member's waiver states (MemberStatus.WaiverState).
const (
	// WaiverStateValid: their own waiver, signed at 18 or older.
	WaiverStateValid = "valid"
	// WaiverStateMinor: listed as a minor on a family adult's valid waiver.
	WaiverStateMinor = "minor"
	// WaiverStateUnderage: they have waivers of their own, but none signed at
	// 18 or older (or none with a readable date of birth).
	WaiverStateUnderage = "underage"
	// WaiverStateNone: no waiver matched.
	WaiverStateNone = "none"
	// WaiverStateExempt: excused from the waiver requirement by hand.
	WaiverStateExempt = "exempt"
)

// WaiverLink ties a member to a waiver by hand: as its signer (MinorName
// ""), or as the minor of that name listed on it. A link wins over email
// matching.
type WaiverLink struct {
	MemberID  string
	WaiverID  string
	MinorName string
	LinkedBy  string
	LinkedAt  time.Time
}

// WaiverPINRejection records that UniFi refused the PIN from a member's
// waiver (most likely another user already has it). The PIN from that
// waiver isn't tried again; a newer waiver's is.
type WaiverPINRejection struct {
	MemberID string
	WaiverID string
	At       time.Time
	Detail   string // the console's error code and message, never the PIN
}

// WaiverExemption excuses a member from the waiver requirement.
type WaiverExemption struct {
	MemberID   string
	Reason     string
	ExemptedBy string
	ExemptedAt time.Time
}

// Waiver suggestion kinds (WaiverSuggestion.Kind).
const (
	// WaiverSuggestUnmatched marks an unmatched entry itself (MemberID "").
	WaiverSuggestUnmatched = "unmatched"
	// WaiverSuggestName suggests a member whose name nearly matches.
	WaiverSuggestName = "name"
	// WaiverSuggestFamilyAddress suggests an active Family-plan sponsor whose
	// family's waiver address fuzzy-matches this unmatched adult waiver.
	WaiverSuggestFamilyAddress = "family_address"
	// WaiverSuggestFamilyLastName suggests an active Family-plan sponsor who
	// shares a last name with this unmatched adult waiver (lower-confidence
	// fallback when address matching finds nothing).
	WaiverSuggestFamilyLastName = "family_lastname"
)

// WaiverPrompt statuses (WaiverPrompt.Status).
const (
	// WaiverPromptBaselined marks waivers present before Discord prompting was
	// turned on: never auto-posted, still searchable in /doorman family link.
	WaiverPromptBaselined = "baselined"
	// WaiverPromptNotified marks a waiver that has been posted to Discord.
	WaiverPromptNotified = "notified"
	// WaiverPromptDismissed marks a waiver an operator dismissed (e.g. visitor).
	WaiverPromptDismissed = "dismissed"
	// WaiverPromptLinked marks a waiver an operator linked (family or direct).
	WaiverPromptLinked = "linked"
)

// WaiverPrompt tracks the Discord notification and triage state of an unmatched
// waiver so each match is posted once and stale buttons can be cleared in-place.
type WaiverPrompt struct {
	WaiverID          string
	Status            string // WaiverPrompt*
	DiscordChannelID  string
	DiscordMessageID  string
	SuggestedMemberID string // sponsor id (family) or existing member id (name mismatch)
	MatchKind         string // WaiverSuggestFamilyAddress | WaiverSuggestFamilyLastName | WaiverSuggestName | ""
	ActedBy           string
	ActedAt           time.Time
	CreatedAt         time.Time
}

// WaiverSuggestion is one row of the last pass's unmatched waiver entries:
// either the entry itself (Kind WaiverSuggestUnmatched, MemberID "") or a
// member suggested for it. An entry is a waiver's signer (MinorName "") or a
// minor listed on it.
type WaiverSuggestion struct {
	WaiverID  string
	MinorName string
	MemberID  string
	Kind      string
	Score     float64 // for a name suggestion, the edit distance
}

// Waiver ages, decided from the date of birth when a waiver is pulled.
const (
	WaiverAgeAdult   = "adult"
	WaiverAgeMinor   = "minor"
	WaiverAgeUnknown = "unknown"
)

// Waiver is the stored copy of one approved WaiverForever waiver. It holds
// only what matching and the dashboard need: the PIN, date of birth, and
// address are never stored.
type Waiver struct {
	ID         string
	TrackingID string
	SignedAt   time.Time
	FirstName  string
	LastName   string
	Email      string // trimmed, lowercased
	// Age is WaiverAge*: the signer's age when they signed.
	Age    string
	PINOK  bool // the waiver's PIN normalizes to six digits
	Minors []WaiverMinor
}

// WaiverMinor is a minor listed on a waiver.
type WaiverMinor struct {
	Name string `json:"name"` // "First Last" as written on the waiver
	// Adult is set when the minor has turned 18 since (as of the pull).
	Adult bool `json:"adult"`
}

// WaiverSnapshot is the last good pull of waivers. PulledAt is zero when
// there has never been one.
type WaiverSnapshot struct {
	PulledAt time.Time
	Waivers  []Waiver
}

// UnmatchedEntry is a Wix/UniFi record found during the snapshot pass that
// has no corresponding Member row at all (an orphan, or an entitlement not yet
// provisioned).
type UnmatchedEntry struct {
	Source  string // "wix" | "unifi"
	Problem string // e.g. "orphan_active_door", "entitled_not_provisioned"
	Label   string
	Email   string
	Detail  string
	// ExternalID identifies the entry in its own system: a Wix member id or a
	// UniFi user id. It is what a link records into the Member row, so an
	// out-of-band account can be adopted instead of duplicated.
	ExternalID string
	FirstName  string
	LastName   string
	SnapshotAt time.Time
	// Dismissed is set when an operator has dismissed this entry from the
	// Problems page. Dismissed entries are left out of the Problems groups and
	// the Overview/Discord counts but stay available to the Links page.
	Dismissed bool
}

// CanDismissUnmatched reports whether an unmatched entry with this problem
// code may be dismissed. Only canceled Wix subscribers qualify: they need no
// action unless a Links candidate turns up. Orphan accounts (an active door
// user nobody owns, most of all) must stay visible.
func CanDismissUnmatched(problem string) bool {
	return problem == "wix_canceled_unlinked"
}

// CountUndismissed counts the entries an operator hasn't dismissed — the
// number the Overview tile and Discord /status report.
func CountUndismissed(entries []UnmatchedEntry) int {
	n := 0
	for _, u := range entries {
		if !u.Dismissed {
			n++
		}
	}
	return n
}

// Check is the result of one read-only connectivity probe run from the
// Diagnostics page (formerly `doorman doctor`).
type Check struct {
	Name   string
	OK     bool
	Detail string
}

// LinkRequest adopts a pre-existing UniFi account into the member row for a
// Wix member, so a later pass sees it as already provisioned rather than
// proposing a duplicate. Every field comes from the cached snapshot; applying one
// calls out to a third party only when UnifiEmailFix is set.
type LinkRequest struct {
	WixMemberID   string
	FirstName     string
	LastName      string
	PersonalEmail string
	PlanName      string
	UnifiUserID   string // empty = don't link a UniFi door user
	// UnifiEmailFix, when set, is the address the UniFi user's email must be
	// corrected to before linking (the lower-confidence name-match tier). It is a
	// mutating UniFi call, so it requires apply mode.
	UnifiEmailFix string
}

// FamilyLinkRequest adopts a pre-existing UniFi account into a
// family-managed dependent member row, tying its access to a sponsor's
// entitlement instead of an order of its own. Unlike LinkRequest it has no
// WixMemberID: the row it creates or updates is keyed on SponsorID (a Member.ID)
// rather than a Wix member id.
type FamilyLinkRequest struct {
	SponsorID     string
	FirstName     string
	LastName      string
	PersonalEmail string
	UnifiUserID   string // empty = don't link a UniFi door user
}

// ReconcileRun is one row of persisted reconcile-pass history, driving the
// dashboard's health view.
type ReconcileRun struct {
	ID          int64 // store-assigned; 0 until persisted
	StartedAt   time.Time
	Duration    time.Duration
	Entitled    int
	Provisioned int
	Reactivated int
	Suspended   int
	Errors      int
	// ErrorMessages holds one human-readable line per error counted above (issue
	// #51) — the reconcile.Engine detail that would otherwise only reach slog.
	ErrorMessages []string
	// DryRun marks a read-only pass: it read every system and recorded this plan
	// but mutated nothing. A full (applied) pass has DryRun=false.
	DryRun bool
	// Failed marks a pass that couldn't run at all (e.g. the Wix read failed):
	// ErrorMessages says why, and it recorded no plan and no counts. It is kept
	// so the failure shows in run history and so its Discord report can be
	// compared against the next pass (issue #118). Views that want "the latest
	// plan" should skip failed runs; see LatestCompleted.
	Failed bool
	// WithheldCreations and WithheldSuspensions are how many creations and
	// suspensions a safety guard withheld this pass (0 when it didn't fire).
	// The dashboard offers to apply that many anyway.
	WithheldCreations   int
	WithheldSuspensions int
	// WithheldPINs is how many door PINs from waivers the PIN guard withheld
	// this pass (0 when it didn't fire, or WAIVER_PIN_SYNC is off).
	WithheldPINs int
	// RoleOnly is how many people this pass found entitled only by a UniFi
	// role (no Wix order or sponsor of their own): role members, manual rows
	// in a role, and door users in a role that no member row claims yet.
	// Entitled counts Wix buyers, so the two don't overlap.
	RoleOnly int
	// ActiveMembers is the total number of active/entitled people this pass
	// saw across every source: entitled Wix buyers, entitled family dependents,
	// UniFi role members, and active manual members (without double-counting).
	ActiveMembers int
}

// LatestCompleted returns the first run in runs (newest first, as the store
// returns them) that didn't fail outright, or nil if there is none.
func LatestCompleted(runs []ReconcileRun) *ReconcileRun {
	for i := range runs {
		if !runs[i].Failed {
			return &runs[i]
		}
	}
	return nil
}

// PlanActionType enumerates the mutations a reconcile pass can plan.
const (
	ActionProvision     = "provision"
	ActionReactivate    = "reactivate"
	ActionCompleteUnifi = "complete_unifi"
	ActionDeprovision   = "deprovision"
	ActionFixUnifiDrift = "fix_unifi_drift"
	ActionUpdateName    = "update_name"
	// ActionFixUnifiPolicy adds the base access policy to a door user lacking it.
	ActionFixUnifiPolicy = "fix_unifi_policy"
	// ActionAdoptUnifi links an existing, unlinked door user to an active
	// member doorman doesn't create door users for on its own (a family
	// dependent, a sponsor-covered or manual member), matched by personal
	// email. It never creates one.
	ActionAdoptUnifi = "adopt_unifi"
	// ActionProvisionRole creates a member row for a door user in a role group
	// (a UniFi user group carrying the base access policy) that doorman has no
	// row for, linked to that door user.
	ActionProvisionRole = "provision_role"
	// ActionConvertToRole turns a manual member in a role group into a role
	// member, so leaving the group revokes their access.
	ActionConvertToRole = "convert_to_role"
	// ActionSetPIN gives an adult with a valid waiver, whose UniFi door user
	// has no PIN, the PIN from that waiver (docs/plans/waivers.md). Applied
	// only with WAIVER_PIN_SYNC on. The plan and audit log name the waiver,
	// never the PIN.
	ActionSetPIN = "set_pin"
)

// PlannedAction is one intended mutation computed during a reconcile pass. On a
// read-only pass these describe what a full reconcile would do; on an applied
// pass they record what it did. Persisted against the ReconcileRun that produced
// them (see store.ListPlanActions).
type PlannedAction struct {
	Type        string // one of the Action* constants
	MemberID    string // internal member id ("" for provision — no row yet)
	WixMemberID string // set for provision
	Label       string // display name (resolved Wix name for provision)
	Email       string
	Reason      string // human-readable why
	// WixSubscriptionID is the Wix subscription behind the member's (or, for a
	// family member, their sponsor's) entitlement, when there is one: it's what
	// a manage.wix.com deep link is keyed on (see WixSubscriptionURL).
	WixSubscriptionID string
	// Done is set on an applied pass for an action that was carried out
	// successfully, as distinct from one it attempted and failed or never
	// attempted. A loaded action has it when its Outcome is OutcomeApplied.
	Done bool
	// Err is set on an applied pass when carrying out the action recorded
	// errors: the run's error lines for it, joined. With Done false the action
	// was attempted and failed; with Done true it went through, but a later
	// step didn't (e.g. a reactivation whose new door user couldn't be made).
	Err string
	// Outcome is what an applied pass did with the action (one of the
	// Outcome* constants), set from Done and Err before the plan is saved.
	// It is "" on a read-only pass, and on an applied pass saved before
	// outcomes were recorded.
	Outcome string
}

// Outcomes of a planned action on an applied pass.
const (
	OutcomeApplied = "applied" // carried out (perhaps with errors in a later step: see Err)
	OutcomeFailed  = "failed"  // attempted and failed: see Err
	// OutcomeNotAttempted: planned but not attempted, e.g. a safety guard
	// withheld it or the UniFi base access policy was invalid.
	OutcomeNotAttempted = "not_attempted"
)

// SetOutcome sets a's Outcome from Done and Err, for an applied pass.
func (a *PlannedAction) SetOutcome() {
	switch {
	case a.Done:
		a.Outcome = OutcomeApplied
	case a.Err != "":
		a.Outcome = OutcomeFailed
	default:
		a.Outcome = OutcomeNotAttempted
	}
}

// WixSubscriptionURL is a subscription's page on manage.wix.com's dashboard,
// confirmed against a real CF Makers Wix site (issue #64). Wix keys this page
// on the subscription id — not the member id or the order's own id — so a
// member with no order of their own can't be linked. Empty when either id is.
func WixSubscriptionURL(siteID, subscriptionID string) string {
	if siteID == "" || subscriptionID == "" {
		return ""
	}
	return "https://manage.wix.com/dashboard/" + siteID + "/subscriptions/" + subscriptionID
}

// WaiverURL is a signed waiver's page in the WaiverForever web app, from a real
// example ("https://app.waiverforever.com/get_signed_doc/<id>"). It opens only
// for someone logged in to WaiverForever. Empty when waiverID is empty.
func WaiverURL(waiverID string) string {
	if waiverID == "" {
		return ""
	}
	return "https://app.waiverforever.com/get_signed_doc/" + url.PathEscape(waiverID)
}

// AuditEntry records one mutation: who did it, what it was, and when. From the
// web dashboard, Actor is the HTTP Basic Auth username — the only identity
// available until per-user OAuth lands (see issue #20) — so it's effectively
// "the shared login" rather than a real individual. From Discord (a /doorman
// sync), Actor is "discord:<username> (<user id>)". For a change a sync pass
// applied on its own, Actor is "reconcile" (reconcile.AuditActor) and Action
// is "member.<plan action type>".
type AuditEntry struct {
	ID       int64 // store-assigned; 0 until persisted
	At       time.Time
	Actor    string
	Action   string // e.g. "member.create", "link.apply", "plan.reconcile"
	TargetID string // member id or candidate id when applicable, else ""
	Detail   string // human-readable summary of what happened
}
