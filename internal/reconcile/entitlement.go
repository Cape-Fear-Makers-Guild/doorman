// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"strings"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
)

// foundingMemberPlan is a one-off donation plan, not a membership tier — it
// never grants access on its own.
const foundingMemberPlan = "Founding Member"

// IsEntitled reports whether a single Wix order currently grants access.
//
//   - Founding Member → never entitled; it's a one-off donation plan, not a
//     membership tier.
//   - ACTIVE   → entitled (includes lifetime, where EndDate == nil).
//   - CANCELED → entitled while still inside the paid-through period (EndDate in
//     the future, or nil meaning open-ended).
//   - PAUSED   → entitled. Wix has no way to add free months to a running
//     subscription, so admins pause one to comp a member (raffle prizes, gift
//     memberships). A member actually leaving gets canceled, not paused. Wix
//     exposes no scheduled resume date, so a pause keeps access until someone
//     resumes or cancels it.
//   - ENDED / DRAFT / PENDING → not entitled.
func IsEntitled(o domain.Order, now time.Time) bool {
	if strings.EqualFold(o.PlanName, foundingMemberPlan) {
		return false
	}
	switch o.Status {
	case domain.StatusActive, domain.StatusPaused:
		return true
	case domain.StatusCanceled:
		return o.EndDate == nil || o.EndDate.After(now)
	default:
		return false
	}
}

// EntitledBuyers aggregates orders by buyer and returns the set of Wix member ids
// that have at least one entitled order. A person is entitled if ANY of their
// orders is entitled.
func EntitledBuyers(orders []domain.Order, now time.Time) map[string]struct{} {
	idx := IndexOrders(orders, now)
	entitled := make(map[string]struct{}, len(idx.byBuyer))
	for id, bo := range idx.byBuyer {
		if bo.Entitled {
			entitled[id] = struct{}{}
		}
	}
	return entitled
}

// BuyerOrder is one buyer's order status/plan/end-date for display, plus
// whether it currently entitles — the resolved shape callers actually want,
// since the raw order status alone (e.g. CANCELED) doesn't say whether the
// member is still inside the paid-through period.
type BuyerOrder struct {
	// SubscriptionID is the Wix subscription id backing this order — see
	// domain.Order.SubscriptionID. Named for the subscription, not the order,
	// because that's the id manage.wix.com's dashboard actually deep-links on
	// (issue #64) — the order's own id (domain.Order.ID) isn't used anywhere.
	SubscriptionID string
	Status         domain.OrderStatus
	PlanName       string
	EndDate        *time.Time
	Entitled       bool
}

// Orders is one reconcile pass's Wix orders, indexed by buyer. Building it
// once per pass (IndexOrders) and querying it (For) replaces the ad-hoc
// per-caller maps that used to re-run this same aggregation.
type Orders struct {
	byBuyer map[string]BuyerOrder
}

// IndexOrders aggregates orders by buyer. When a buyer has more than one
// order, it keeps whichever one actually entitles them — same tie-break as
// audit.ResolveWixMembers — so a lapsed second order never masks an active
// first one.
func IndexOrders(orders []domain.Order, now time.Time) Orders {
	byBuyer := make(map[string]BuyerOrder)
	for _, o := range orders {
		if o.BuyerMemberID == "" {
			continue
		}
		entitled := IsEntitled(o, now)
		prev, exists := byBuyer[o.BuyerMemberID]
		if !exists || (entitled && !prev.Entitled) {
			byBuyer[o.BuyerMemberID] = BuyerOrder{
				SubscriptionID: o.SubscriptionID, Status: o.Status, PlanName: o.PlanName,
				EndDate: o.EndDate, Entitled: entitled,
			}
		}
	}
	return Orders{byBuyer: byBuyer}
}

// For returns the indexed order for a Wix member id, if any.
func (o Orders) For(wixMemberID string) (BuyerOrder, bool) {
	bo, ok := o.byBuyer[wixMemberID]
	return bo, ok
}

// EntitledBuyerCount is how many distinct Wix buyers are currently entitled —
// feeds Summary.Entitled.
func (o Orders) EntitledBuyerCount() int {
	n := 0
	for _, bo := range o.byBuyer {
		if bo.Entitled {
			n++
		}
	}
	return n
}

// EntitledIDs returns the Wix member ids currently entitled by their own
// order, in no particular order.
func (o Orders) EntitledIDs() []string {
	ids := make([]string, 0, len(o.byBuyer))
	for id, bo := range o.byBuyer {
		if bo.Entitled {
			ids = append(ids, id)
		}
	}
	return ids
}

// SponsorLookup resolves a Member.ID to its row. LookupIn adapts a prebuilt
// id-keyed map (the snapshot pass, which already has every row in memory);
// LookupOne adapts a single already-fetched sponsor (the link/provision
// paths, which look up exactly one sponsor per call).
type SponsorLookup func(id string) (*domain.Member, bool)

// LookupIn adapts an id-keyed map of members to a SponsorLookup.
func LookupIn(byID map[string]*domain.Member) SponsorLookup {
	return func(id string) (*domain.Member, bool) {
		m, ok := byID[id]
		return m, ok
	}
}

// LookupOne adapts a single already-resolved member to a SponsorLookup that
// only answers for that member's own id.
func LookupOne(m *domain.Member) SponsorLookup {
	return func(id string) (*domain.Member, bool) {
		if m != nil && m.ID == id {
			return m, true
		}
		return nil, false
	}
}

// Source names which side of the own-OR-sponsor rule produced an Entitlement.
const (
	SourceNone    = "none"
	SourceOwn     = "own"
	SourceSponsor = "sponsor"
	SourceRole    = "role"
)

// Entitlement is the resolved verdict for one member row, plus everything a
// caller needs to display or act on it — the executable form of the
// invariant documented on domain.Member.SponsorID:
//
//	entitled(member) := entitled(own orders) OR entitled(sponsor) OR in a role
//
// where the sponsor must satisfy domain.CanSponsor, and a role is a UniFi
// user group carrying the base access policy (see Roles). Resolve is pure: it takes
// a clock and a sponsor lookup as arguments instead of reaching for a store or
// a wall clock itself, so every caller — the reconcile pass, the dashboard
// snapshot, and the link/provision paths — can compute the same answer from
// whatever shape of data it already has in hand.
type Entitlement struct {
	Entitled bool
	Source   string // SourceNone | SourceOwn | SourceSponsor | SourceRole

	// Roles are the roles row's door user is in (see Roles.Names); any one
	// entitles it. RoleUnknown is true when the pass couldn't read the UniFi
	// user groups and row has a door user that might be in one — so a
	// not-entitled verdict can't be trusted to suspend on.
	Roles       []string
	RoleUnknown bool

	Own    BuyerOrder // this member's own Wix order, if it has one
	HasOwn bool

	Sponsor         *domain.Member // resolved sponsor row, nil if none or ineligible
	SponsorOrder    BuyerOrder     // the sponsor's own Wix order
	HasSponsorOrder bool
	// SponsorMissing is true when SponsorID is set but the sponsor row is gone
	// or no longer eligible (domain.CanSponsor) — surfaced as the
	// "sponsor_missing" problem rather than left orphaned-active (issue #57).
	SponsorMissing bool

	// EndingSoon is true when the order that actually entitles this member —
	// its own if own entitles, else the sponsor's — is CANCELED and its
	// EndDate falls within the caller's ending-soon window. A dependent or
	// sponsor-fallback member whose sponsor's plan is about to lapse is
	// flagged exactly like a member watching their own order end.
	EndingSoon bool
}

// Resolve computes row's Entitlement against idx (this pass's Wix orders),
// look (how to find row's sponsor, if it has one), and roles (this pass's
// UniFi user groups; the zero Roles where they don't matter). endingSoon is the
// dashboard's configured window (Options.EndingSoonDays).
func Resolve(row *domain.Member, look SponsorLookup, idx Orders, roles Roles, now time.Time, endingSoon time.Duration) Entitlement {
	var ent Entitlement

	// Own: a family dependent has no order of its own by construction; a
	// Wix-managed row (including one with a sponsor fallback) does.
	if row.ManagedBy != domain.ManagedByFamily && row.WixMemberID != "" {
		if bo, ok := idx.For(row.WixMemberID); ok {
			ent.Own, ent.HasOwn = bo, true
		}
	}
	ownEntitled := ent.HasOwn && ent.Own.Entitled

	var sponsorEntitled bool
	if row.SponsorID != "" {
		if sp, ok := look(row.SponsorID); ok && domain.CanSponsor(sp) == nil {
			ent.Sponsor = sp
			if bo, ok := idx.For(sp.WixMemberID); ok {
				ent.SponsorOrder, ent.HasSponsorOrder = bo, true
				sponsorEntitled = bo.Entitled
			}
		} else {
			ent.SponsorMissing = true
		}
	}

	if row.UnifiUserID != "" {
		ent.Roles = roles.Names(row.UnifiUserID)
		ent.RoleUnknown = !roles.OK
	}
	roleEntitled := len(ent.Roles) > 0

	ent.Entitled = ownEntitled || sponsorEntitled || roleEntitled
	switch {
	case ownEntitled:
		ent.Source = SourceOwn
	case sponsorEntitled:
		ent.Source = SourceSponsor
	case roleEntitled:
		ent.Source = SourceRole
	default:
		ent.Source = SourceNone
	}

	winner, hasWinner := ent.Own, ownEntitled
	if !ownEntitled && sponsorEntitled {
		winner, hasWinner = ent.SponsorOrder, true
	}
	if hasWinner && winner.Status == domain.StatusCanceled && winner.EndDate != nil {
		if d := winner.EndDate.Sub(now); d > 0 && d <= endingSoon {
			ent.EndingSoon = true
		}
	}
	return ent
}
