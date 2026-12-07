// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
)

func TestIsEntitled(t *testing.T) {
	now := time.Date(2026, 6, 4, 12, 0, 0, 0, time.UTC)
	past := now.Add(-24 * time.Hour)
	future := now.Add(24 * time.Hour)

	cases := []struct {
		name string
		o    domain.Order
		want bool
	}{
		{"active", domain.Order{Status: domain.StatusActive}, true},
		{"active lifetime (nil end)", domain.Order{Status: domain.StatusActive, EndDate: nil}, true},
		{"canceled future (paid through)", domain.Order{Status: domain.StatusCanceled, EndDate: &future}, true},
		{"canceled open-ended", domain.Order{Status: domain.StatusCanceled, EndDate: nil}, true},
		{"canceled past", domain.Order{Status: domain.StatusCanceled, EndDate: &past}, false},
		{"paused keeps access (comped)", domain.Order{Status: domain.StatusPaused}, true},
		{"ended", domain.Order{Status: domain.StatusEnded}, false},
		{"draft", domain.Order{Status: domain.StatusDraft}, false},
		{"pending", domain.Order{Status: domain.StatusPending}, false},
		{"founding member active", domain.Order{Status: domain.StatusActive, PlanName: "Founding Member"}, false},
		{"founding member canceled open-ended", domain.Order{Status: domain.StatusCanceled, PlanName: "Founding Member"}, false},
		{"founding member case-insensitive", domain.Order{Status: domain.StatusActive, PlanName: "founding member"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsEntitled(tc.o, now); got != tc.want {
				t.Errorf("IsEntitled(%+v) = %v, want %v", tc.o, got, tc.want)
			}
		})
	}
}

func TestEntitledBuyers_AnyOrderEntitles(t *testing.T) {
	now := time.Now()
	past := now.Add(-time.Hour)
	orders := []domain.Order{
		{Status: domain.StatusEnded, BuyerMemberID: "alice"},                  // not entitled
		{Status: domain.StatusActive, BuyerMemberID: "alice"},                 // entitles alice
		{Status: domain.StatusCanceled, EndDate: &past, BuyerMemberID: "bob"}, // expired
		{Status: domain.StatusActive, BuyerMemberID: ""},                      // no buyer, ignored
	}
	got := EntitledBuyers(orders, now)
	if _, ok := got["alice"]; !ok {
		t.Errorf("alice should be entitled")
	}
	if _, ok := got["bob"]; ok {
		t.Errorf("bob should NOT be entitled (canceled+past)")
	}
	if len(got) != 1 {
		t.Errorf("expected exactly 1 entitled buyer, got %d: %v", len(got), got)
	}
}

// byIDLookup builds a SponsorLookup from a list of members, for tests that
// want the snapshot-style map-backed lookup rather than LookupOne.
func byIDLookup(members ...*domain.Member) SponsorLookup {
	byID := make(map[string]*domain.Member, len(members))
	for _, m := range members {
		byID[m.ID] = m
	}
	return LookupIn(byID)
}

// TestIndexOrders_CarriesSubscriptionID covers issue #64's Wix deep link: the
// indexed BuyerOrder keeps the subscription id (distinct from the order's own
// id — see domain.Order.SubscriptionID), and a later, non-entitling order for
// the same buyer doesn't clobber the id of the entitling one that's already
// indexed (mirrors the existing Entitled tie-break in IndexOrders).
func TestIndexOrders_CarriesSubscriptionID(t *testing.T) {
	now := time.Date(2026, 6, 4, 12, 0, 0, 0, time.UTC)
	orders := []domain.Order{
		{ID: "order-active", SubscriptionID: "sub-active", Status: domain.StatusActive, BuyerMemberID: "wix-1"},
		{ID: "order-lapsed", SubscriptionID: "sub-lapsed", Status: domain.StatusEnded, BuyerMemberID: "wix-1"},
	}
	idx := IndexOrders(orders, now)
	bo, ok := idx.For("wix-1")
	if !ok {
		t.Fatal("expected an indexed order for wix-1")
	}
	if bo.SubscriptionID != "sub-active" {
		t.Errorf("SubscriptionID = %q, want the entitling order's subscription id (sub-active)", bo.SubscriptionID)
	}
}

func TestResolve(t *testing.T) {
	now := time.Date(2026, 6, 4, 12, 0, 0, 0, time.UTC)
	soon := now.Add(3 * 24 * time.Hour)
	far := now.Add(60 * 24 * time.Hour)
	past := now.Add(-24 * time.Hour)
	const window = 14 * 24 * time.Hour

	activeSponsor := &domain.Member{ID: "sp-active", WixMemberID: "wix-sp-active", ManagedBy: domain.ManagedByWix}
	lapsedSponsor := &domain.Member{ID: "sp-lapsed", WixMemberID: "wix-sp-lapsed", ManagedBy: domain.ManagedByWix}
	soonSponsor := &domain.Member{ID: "sp-soon", WixMemberID: "wix-sp-soon", ManagedBy: domain.ManagedByWix}
	familySponsor := &domain.Member{ID: "sp-family", ManagedBy: domain.ManagedByFamily, SponsorID: "sp-active"}
	manualSponsor := &domain.Member{ID: "sp-manual", ManagedBy: domain.ManagedByManual}

	orders := []domain.Order{
		{Status: domain.StatusActive, BuyerMemberID: "wix-sp-active"},
		{Status: domain.StatusEnded, BuyerMemberID: "wix-sp-lapsed"},
		{Status: domain.StatusCanceled, EndDate: &soon, BuyerMemberID: "wix-sp-soon"},
		{Status: domain.StatusActive, BuyerMemberID: "wix-own-active"},
		{Status: domain.StatusEnded, BuyerMemberID: "wix-own-lapsed"},
		{Status: domain.StatusCanceled, EndDate: &soon, BuyerMemberID: "wix-own-soon"},
		{Status: domain.StatusCanceled, EndDate: &far, BuyerMemberID: "wix-own-far"},
		{Status: domain.StatusCanceled, EndDate: &past, BuyerMemberID: "wix-own-past-lifetime-check"},
	}
	idx := IndexOrders(orders, now)
	look := byIDLookup(activeSponsor, lapsedSponsor, soonSponsor, familySponsor, manualSponsor)

	cases := []struct {
		name           string
		row            *domain.Member
		wantEntitled   bool
		wantSource     string
		wantEndingSoon bool
		wantMissing    bool
	}{
		{
			name:         "own entitled, no sponsor",
			row:          &domain.Member{ManagedBy: domain.ManagedByWix, WixMemberID: "wix-own-active"},
			wantEntitled: true, wantSource: SourceOwn,
		},
		{
			name:         "own lapsed, no sponsor",
			row:          &domain.Member{ManagedBy: domain.ManagedByWix, WixMemberID: "wix-own-lapsed"},
			wantEntitled: false, wantSource: SourceNone,
		},
		{
			name: "own lapsed, sponsor entitled: falls back to sponsor",
			row: &domain.Member{ManagedBy: domain.ManagedByWix, WixMemberID: "wix-own-lapsed",
				SponsorID: activeSponsor.ID},
			wantEntitled: true, wantSource: SourceSponsor,
		},
		{
			name: "own entitled, sponsor lapsed: own wins",
			row: &domain.Member{ManagedBy: domain.ManagedByWix, WixMemberID: "wix-own-active",
				SponsorID: lapsedSponsor.ID},
			wantEntitled: true, wantSource: SourceOwn,
		},
		{
			name: "both lapsed: not entitled",
			row: &domain.Member{ManagedBy: domain.ManagedByWix, WixMemberID: "wix-own-lapsed",
				SponsorID: lapsedSponsor.ID},
			wantEntitled: false, wantSource: SourceNone,
		},
		{
			name:         "family row, sponsor entitled",
			row:          &domain.Member{ManagedBy: domain.ManagedByFamily, SponsorID: activeSponsor.ID},
			wantEntitled: true, wantSource: SourceSponsor,
		},
		{
			name:         "family row, sponsor lapsed",
			row:          &domain.Member{ManagedBy: domain.ManagedByFamily, SponsorID: lapsedSponsor.ID},
			wantEntitled: false, wantSource: SourceNone,
		},
		{
			name:         "dangling sponsor id: sponsor missing, not entitled",
			row:          &domain.Member{ManagedBy: domain.ManagedByFamily, SponsorID: "no-such-sponsor"},
			wantEntitled: false, wantSource: SourceNone, wantMissing: true,
		},
		{
			name:         "sponsor is itself a family dependent: no chaining",
			row:          &domain.Member{ManagedBy: domain.ManagedByFamily, SponsorID: familySponsor.ID},
			wantEntitled: false, wantSource: SourceNone, wantMissing: true,
		},
		{
			name:         "sponsor is a manual member: not eligible",
			row:          &domain.Member{ManagedBy: domain.ManagedByFamily, SponsorID: manualSponsor.ID},
			wantEntitled: false, wantSource: SourceNone, wantMissing: true,
		},
		{
			name:         "ending soon: own canceled inside window",
			row:          &domain.Member{ManagedBy: domain.ManagedByWix, WixMemberID: "wix-own-soon"},
			wantEntitled: true, wantSource: SourceOwn, wantEndingSoon: true,
		},
		{
			name:         "ending soon: sponsor canceled inside window cascades to dependent",
			row:          &domain.Member{ManagedBy: domain.ManagedByFamily, SponsorID: soonSponsor.ID},
			wantEntitled: true, wantSource: SourceSponsor, wantEndingSoon: true,
		},
		{
			name: "ending soon: sponsor canceled inside window cascades to a wix-with-sponsor-fallback row",
			row: &domain.Member{ManagedBy: domain.ManagedByWix, WixMemberID: "wix-own-lapsed",
				SponsorID: soonSponsor.ID},
			wantEntitled: true, wantSource: SourceSponsor, wantEndingSoon: true,
		},
		{
			name:         "canceled outside window: not ending soon",
			row:          &domain.Member{ManagedBy: domain.ManagedByWix, WixMemberID: "wix-own-far"},
			wantEntitled: true, wantSource: SourceOwn, wantEndingSoon: false,
		},
		{
			name:         "active order never ending soon",
			row:          &domain.Member{ManagedBy: domain.ManagedByWix, WixMemberID: "wix-sp-active"},
			wantEntitled: true, wantSource: SourceOwn, wantEndingSoon: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ent := Resolve(tc.row, look, idx, Roles{}, now, window)
			if ent.Entitled != tc.wantEntitled {
				t.Errorf("Entitled = %v, want %v", ent.Entitled, tc.wantEntitled)
			}
			if ent.Source != tc.wantSource {
				t.Errorf("Source = %q, want %q", ent.Source, tc.wantSource)
			}
			if ent.EndingSoon != tc.wantEndingSoon {
				t.Errorf("EndingSoon = %v, want %v", ent.EndingSoon, tc.wantEndingSoon)
			}
			if ent.SponsorMissing != tc.wantMissing {
				t.Errorf("SponsorMissing = %v, want %v", ent.SponsorMissing, tc.wantMissing)
			}
		})
	}
}

// A member cannot be resolved against itself as sponsor: LookupOne only
// answers for the one member it was built from, so a self-referential
// SponsorID simply can't resolve to anything — the self-sponsor guard lives
// at the call sites that assign SponsorID (see LinkExistingDependent), not in
// Resolve itself, which is why this only exercises LookupOne's shape.
func TestResolve_LookupOneOnlyAnswersForItsOwnMember(t *testing.T) {
	now := time.Now()
	sponsor := &domain.Member{ID: "m1", WixMemberID: "wix-1", ManagedBy: domain.ManagedByWix}
	idx := IndexOrders([]domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-1"}}, now)

	row := &domain.Member{ManagedBy: domain.ManagedByFamily, SponsorID: "m1"}
	ent := Resolve(row, LookupOne(sponsor), idx, Roles{}, now, 0)
	if !ent.Entitled || ent.Source != SourceSponsor {
		t.Errorf("Resolve with matching LookupOne = %+v, want entitled via sponsor", ent)
	}

	other := Resolve(&domain.Member{ManagedBy: domain.ManagedByFamily, SponsorID: "not-m1"}, LookupOne(sponsor), idx, Roles{}, now, 0)
	if other.Entitled || !other.SponsorMissing {
		t.Errorf("Resolve for a different sponsor id via LookupOne = %+v, want SponsorMissing", other)
	}
}

func TestCanSponsor(t *testing.T) {
	cases := []struct {
		name string
		m    *domain.Member
		ok   bool
	}{
		{"nil", nil, false},
		{"wix-managed", &domain.Member{ManagedBy: domain.ManagedByWix}, true},
		{"family-managed", &domain.Member{ManagedBy: domain.ManagedByFamily}, false},
		{"manual", &domain.Member{ManagedBy: domain.ManagedByManual}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := domain.CanSponsor(tc.m); (err == nil) != tc.ok {
				t.Errorf("CanSponsor(%+v) err = %v, want ok=%v", tc.m, err, tc.ok)
			}
		})
	}
}

func TestEntitledBuyers_FoundingMemberExcluded(t *testing.T) {
	now := time.Now()
	orders := []domain.Order{
		{Status: domain.StatusActive, PlanName: "Founding Member", BuyerMemberID: "carol"},
		{Status: domain.StatusActive, PlanName: "Founding Member", BuyerMemberID: "dave"},
		{Status: domain.StatusActive, PlanName: "Maker Membership", BuyerMemberID: "dave"},
	}
	got := EntitledBuyers(orders, now)
	if _, ok := got["carol"]; ok {
		t.Errorf("carol should NOT be entitled (founding member only)")
	}
	if _, ok := got["dave"]; !ok {
		t.Errorf("dave should be entitled (has a real membership order too)")
	}
	if len(got) != 1 {
		t.Errorf("expected exactly 1 entitled buyer, got %d: %v", len(got), got)
	}
}
