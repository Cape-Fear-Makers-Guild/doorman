// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/fakes"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/unifi"
	"github.com/cfmakers/doorman/internal/waiverforever"
	"github.com/cfmakers/doorman/internal/wix"
)

func TestIsFamilyPlan(t *testing.T) {
	tests := []struct {
		plan       string
		configured []string
		want       bool
	}{
		{"Family Membership", nil, true},
		{"Annual family plan", nil, true},
		{"Maker Membership", nil, false},
		{"", nil, false},
		{"Household Plan", []string{"Family Membership", "Household Plan"}, true},
		{"Family Membership", []string{"Household Plan"}, false},
		{"household plan", []string{" Household Plan "}, true},
	}
	for _, tc := range tests {
		if got := IsFamilyPlan(tc.plan, tc.configured); got != tc.want {
			t.Errorf("IsFamilyPlan(%q, %v) = %v, want %v", tc.plan, tc.configured, got, tc.want)
		}
	}
}

func TestMatchAddress(t *testing.T) {
	tests := []struct {
		name      string
		a, b      waiverforever.Address
		wantMatch bool
		minScore  float64
	}{
		{
			name:      "exact structured",
			a:         waiverforever.Address{Line1: "12 Oak St", City: "Wilmington", State: "NC", Zip: "28401"},
			b:         waiverforever.Address{Line1: "12 Oak St", City: "Wilmington", State: "NC", Zip: "28401"},
			wantMatch: true, minScore: 1.0,
		},
		{
			name:      "suffix abbreviation, state name, zip+4, unit styles",
			a:         waiverforever.Address{Line1: "12 Oak Street", Line2: "Apt 2B", City: "Wilmington", State: "North Carolina", Zip: "28401-1234"},
			b:         waiverforever.Address{Line1: "12 oak st. #2b", City: "Wilmington", State: "NC", Zip: "28401"},
			wantMatch: true, minScore: 1.0,
		},
		{
			name:      "single-line free text vs structured",
			a:         waiverforever.Address{Line1: "12 Oak Lane, Wilmington NC"},
			b:         waiverforever.Address{Line1: "12 Oak Ln", City: "Wilmington", State: "NC"},
			wantMatch: true, minScore: 1.0,
		},
		{
			name:      "single-line with inline unit and state name",
			a:         waiverforever.Address{Line1: "12 Oak St #2, Wilmington, North Carolina 28401-1234"},
			b:         waiverforever.Address{Line1: "12 Oak Street, Apt 2, Wilmington, NC 28401"},
			wantMatch: true, minScore: 1.0,
		},
		{
			name:      "directional abbreviation",
			a:         waiverforever.Address{Line1: "400 N Front St", City: "Wilmington", State: "NC", Zip: "28401"},
			b:         waiverforever.Address{Line1: "400 North Front Street", City: "Wilmington", State: "NC", Zip: "28401"},
			wantMatch: true, minScore: 1.0,
		},
		{
			name:      "one side omits apartment unit",
			a:         waiverforever.Address{Line1: "12 Oak St", Line2: "Apt 4", City: "Wilmington", State: "NC", Zip: "28401"},
			b:         waiverforever.Address{Line1: "12 Oak Street", City: "Wilmington", State: "NC", Zip: "28401"},
			wantMatch: true, minScore: 0.90,
		},
		{
			name:      "one side omits street suffix",
			a:         waiverforever.Address{Line1: "45 Pine", City: "Wilmington", State: "NC", Zip: "28403"},
			b:         waiverforever.Address{Line1: "45 Pine Rd", City: "Wilmington", State: "NC", Zip: "28403"},
			wantMatch: true, minScore: 1.0,
		},
		{
			name:      "street name transposition typo",
			a:         waiverforever.Address{Line1: "45 Pien Road", City: "Wilmington", State: "NC", Zip: "28403"},
			b:         waiverforever.Address{Line1: "45 Pine Rd", City: "Wilmington", State: "NC", Zip: "28403"},
			wantMatch: true, minScore: 0.85,
		},
		{
			name:      "longer street name two-edit typo",
			a:         waiverforever.Address{Line1: "100 Wrightsvile Ave", City: "Wilmington", State: "NC", Zip: "28403"},
			b:         waiverforever.Address{Line1: "100 Wrightsville Avenue", City: "Wilmington", State: "NC", Zip: "28403"},
			wantMatch: true, minScore: 0.85,
		},
		{
			name:      "PO box match",
			a:         waiverforever.Address{Line1: "P.O. Box 1042", City: "Wilmington", State: "NC", Zip: "28402"},
			b:         waiverforever.Address{Line1: "PO Box 1042", City: "Wilmington", State: "NC", Zip: "28402"},
			wantMatch: true, minScore: 1.0,
		},
		{
			name:      "PO box different numbers rejected",
			a:         waiverforever.Address{Line1: "PO Box 1042", City: "Wilmington", State: "NC", Zip: "28402"},
			b:         waiverforever.Address{Line1: "PO Box 1043", City: "Wilmington", State: "NC", Zip: "28402"},
			wantMatch: false,
		},
		{
			name:      "neighbor different house number rejected",
			a:         waiverforever.Address{Line1: "12 Oak St", City: "Wilmington", State: "NC", Zip: "28401"},
			b:         waiverforever.Address{Line1: "14 Oak St", City: "Wilmington", State: "NC", Zip: "28401"},
			wantMatch: false,
		},
		{
			name:      "different apartment units in same building rejected",
			a:         waiverforever.Address{Line1: "12 Oak St", Line2: "Apt 2A", City: "Wilmington", State: "NC", Zip: "28401"},
			b:         waiverforever.Address{Line1: "12 Oak St", Line2: "Apt 4B", City: "Wilmington", State: "NC", Zip: "28401"},
			wantMatch: false,
		},
		{
			name:      "different street suffixes rejected",
			a:         waiverforever.Address{Line1: "12 Oak Ln", City: "Wilmington", State: "NC", Zip: "28401"},
			b:         waiverforever.Address{Line1: "12 Oak Ct", City: "Wilmington", State: "NC", Zip: "28401"},
			wantMatch: false,
		},
		{
			name:      "short distinct street names rejected",
			a:         waiverforever.Address{Line1: "12 Bay St", City: "Wilmington", State: "NC", Zip: "28401"},
			b:         waiverforever.Address{Line1: "12 May St", City: "Wilmington", State: "NC", Zip: "28401"},
			wantMatch: false,
		},
		{
			name:      "different zip rejected",
			a:         waiverforever.Address{Line1: "12 Oak St", City: "Wilmington", State: "NC", Zip: "28401"},
			b:         waiverforever.Address{Line1: "12 Oak St", City: "Wilmington", State: "NC", Zip: "28403"},
			wantMatch: false,
		},
		{
			name:      "missing city/state/zip rejected",
			a:         waiverforever.Address{Line1: "12 Main St"},
			b:         waiverforever.Address{Line1: "12 Main St"},
			wantMatch: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pa, pb := parseAddress(tc.a), parseAddress(tc.b)
			score, ok := matchAddress(pa, pb)
			if ok != tc.wantMatch {
				t.Fatalf("matchAddress(%+v, %+v) = (%v, %v), want match=%v", pa, pb, score, ok, tc.wantMatch)
			}
			if tc.wantMatch && score < tc.minScore {
				t.Errorf("score = %v, want >= %v", score, tc.minScore)
			}
		})
	}
}

func TestFamilyWaiverSuggestionsAndPrivacy(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	adultDOB := waiverforever.Date{Year: 1990, Month: 5, Day: 1, OK: true}

	st := store.NewMemory()
	famSponsor := &domain.Member{
		WixMemberID: "wix-sam", UnifiUserID: "u-sam", FirstName: "Sam", LastName: "Fox",
		PersonalEmail: "sam@example.com", PlanName: "Family Membership",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive,
	}
	indivMember := &domain.Member{
		WixMemberID: "wix-bob", UnifiUserID: "u-bob", FirstName: "Bob", LastName: "Reed",
		PersonalEmail: "bob@example.com", PlanName: "Maker Membership",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive,
	}
	waiverlessMember := &domain.Member{
		WixMemberID: "wix-john", UnifiUserID: "u-john", FirstName: "John", LastName: "Smith",
		PersonalEmail: "john@example.com", PlanName: "Family Membership",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive,
	}
	for _, m := range []*domain.Member{famSponsor, indivMember, waiverlessMember} {
		if err := st.Upsert(ctx, m); err != nil {
			t.Fatal(err)
		}
	}

	fw := &fakes.Wix{
		Orders: []domain.Order{
			{ID: "o1", SubscriptionID: "sub-sam", Status: domain.StatusActive, PlanName: "Family Membership", BuyerMemberID: "wix-sam"},
			{ID: "o2", SubscriptionID: "sub-bob", Status: domain.StatusActive, PlanName: "Maker Membership", BuyerMemberID: "wix-bob"},
			{ID: "o3", SubscriptionID: "sub-john", Status: domain.StatusActive, PlanName: "Family Membership", BuyerMemberID: "wix-john"},
		},
		Members: map[string]wix.Member{
			"wix-sam":  {ID: "wix-sam", FirstName: "Sam", LastName: "Fox", LoginEmail: "sam@example.com"},
			"wix-bob":  {ID: "wix-bob", FirstName: "Bob", LastName: "Reed", LoginEmail: "bob@example.com"},
			"wix-john": {ID: "wix-john", FirstName: "John", LastName: "Smith", LoginEmail: "john@example.com"},
		},
	}
	fd := &fakes.Door{
		KnownPolicies: map[string]string{"pol-base": "Members"},
		Users: []unifi.User{
			{ID: "u-sam", FirstName: "Sam", LastName: "Fox", Email: "sam@example.com", Status: unifi.StatusActive, AccessPolicyIDs: []string{"pol-base"}},
			{ID: "u-bob", FirstName: "Bob", LastName: "Reed", Email: "bob@example.com", Status: unifi.StatusActive, AccessPolicyIDs: []string{"pol-base"}},
			{ID: "u-john", FirstName: "John", LastName: "Smith", Email: "john@example.com", Status: unifi.StatusActive, AccessPolicyIDs: []string{"pol-base"}},
		},
	}
	wf := &fakes.Waivers{
		Waivers: []waiverforever.Waiver{
			// Sam's own waiver with address.
			{ID: "w-sam", SignedAt: now.AddDate(0, -1, 0), First: "Sam", Last: "Fox", Email: "sam@example.com", DOB: adultDOB,
				Address: waiverforever.Address{Line1: "12 Oak Street", Line2: "Apt 2", City: "Wilmington", State: "NC", Zip: "28401"}},
			// Bob's own waiver (Individual plan — must NOT attract family suggestions).
			{ID: "w-bob", SignedAt: now.AddDate(0, -1, 0), First: "Bob", Last: "Reed", Email: "bob@example.com", DOB: adultDOB,
				Address: waiverforever.Address{Line1: "99 Maple Ave", City: "Wilmington", State: "NC", Zip: "28401"}},
			// Unmatched waiver: different surname, fuzzy address match to Sam.
			{ID: "w-alex", SignedAt: now.Add(-time.Hour), First: "Alex", Last: "Rivera", Email: "alex@example.com", DOB: adultDOB,
				Address: waiverforever.Address{Line1: "12 Oak St #2", City: "Wilmington", State: "North Carolina", Zip: "28401-1234"}},
			// Unmatched waiver: same last name as Sam, different address -> family_lastname.
			{ID: "w-jordan", SignedAt: now.Add(-time.Hour), First: "Jordan", Last: "Fox", Email: "jordan@example.com", DOB: adultDOB,
				Address: waiverforever.Address{Line1: "777 Faraway Rd", City: "Raleigh", State: "NC", Zip: "27601"}},
			// Unmatched waiver: same address + last name as Bob (Individual plan) -> must NOT match.
			{ID: "w-bob-roommate", SignedAt: now.Add(-time.Hour), First: "Casey", Last: "Reed", Email: "casey@example.com", DOB: adultDOB,
				Address: waiverforever.Address{Line1: "99 Maple Avenue", City: "Wilmington", State: "NC", Zip: "28401"}},
			// Unmatched waiver: typo for waiverless John Smith -> WaiverSuggestName only, NO family_lastname.
			{ID: "w-jon", SignedAt: now.Add(-time.Hour), First: "Jon", Last: "Smith", Email: "jon.other@example.com", DOB: adultDOB},
		},
	}

	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	eng := New(fw, fd, st, log, Options{BaseAccessPolicyID: "pol-base", Now: func() time.Time { return now }})
	eng.SetWaivers(wf)
	if _, err := eng.ReconcileOnce(ctx, false); err != nil {
		t.Fatalf("ReconcileOnce: %v", err)
	}

	suggs, err := st.ListWaiverSuggestions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	has := func(waiverID, memberID, kind string) bool {
		for _, g := range suggs {
			if g.WaiverID == waiverID && g.MemberID == memberID && g.Kind == kind {
				return true
			}
		}
		return false
	}
	if !has("w-alex", famSponsor.ID, domain.WaiverSuggestFamilyAddress) {
		t.Errorf("expected family_address suggestion for w-alex -> Sam, got %+v", suggs)
	}
	if has("w-alex", famSponsor.ID, domain.WaiverSuggestFamilyLastName) {
		t.Errorf("did not expect family_lastname when address matched")
	}
	if !has("w-jordan", famSponsor.ID, domain.WaiverSuggestFamilyLastName) {
		t.Errorf("expected family_lastname suggestion for w-jordan -> Sam, got %+v", suggs)
	}
	if has("w-bob-roommate", indivMember.ID, domain.WaiverSuggestFamilyAddress) ||
		has("w-bob-roommate", indivMember.ID, domain.WaiverSuggestFamilyLastName) {
		t.Errorf("individual-plan member must not receive family suggestions: %+v", suggs)
	}
	if !has("w-jon", waiverlessMember.ID, domain.WaiverSuggestName) {
		t.Errorf("expected name suggestion for w-jon -> John Smith")
	}
	if has("w-jon", waiverlessMember.ID, domain.WaiverSuggestFamilyLastName) {
		t.Errorf("typo guard failed: w-jon should not also get family_lastname suggestion")
	}

	// Privacy invariant: nothing address-shaped is stored or logged.
	snap, err := st.LoadWaivers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range snap.Waivers {
		if strings.Contains(w.FirstName+w.LastName+w.Email, "Oak") {
			t.Errorf("unexpected address leak in stored waiver %+v", w)
		}
	}
	for _, secret := range []string{"Oak", "Maple", "Faraway", "28401"} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("logs contain address text %q", secret)
		}
	}

	// Stale pass: WaiverForever fails -> previous family_address suggestion is preserved.
	wf.Hook = func(string) error { return forbidden }
	if _, err := eng.ReconcileOnce(ctx, false); err != nil {
		t.Fatalf("stale ReconcileOnce: %v", err)
	}
	suggsAfterStale, _ := st.ListWaiverSuggestions(ctx)
	foundPreserved := false
	for _, g := range suggsAfterStale {
		if g.WaiverID == "w-alex" && g.MemberID == famSponsor.ID && g.Kind == domain.WaiverSuggestFamilyAddress {
			foundPreserved = true
		}
	}
	if !foundPreserved {
		t.Errorf("expected family_address suggestion to survive stale pass, got %+v", suggsAfterStale)
	}
}

type captureNotifier struct {
	reports []PassReport
}

func (c *captureNotifier) Notify(r PassReport) { c.reports = append(c.reports, r) }

func TestPassReportEmitsWaiverPromptsAndSkipsTracked(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	adultDOB := waiverforever.Date{Year: 1990, Month: 5, Day: 1, OK: true}

	st := store.NewMemory()
	sam := &domain.Member{
		WixMemberID: "wix-sam", UnifiUserID: "u-sam", FirstName: "Sam", LastName: "Fox",
		PersonalEmail: "sam@example.com", PlanName: "Family Membership",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive,
	}
	john := &domain.Member{
		WixMemberID: "wix-john", UnifiUserID: "u-john", FirstName: "John", LastName: "Smith",
		PersonalEmail: "john@example.com", PlanName: "Maker Membership",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive,
	}
	_ = st.Upsert(ctx, sam)
	_ = st.Upsert(ctx, john)
	// Mark w-old as already baselined so it must not be emitted.
	_ = st.UpsertWaiverPrompt(ctx, domain.WaiverPrompt{WaiverID: "w-old", Status: domain.WaiverPromptBaselined})

	fw := &fakes.Wix{
		Orders: []domain.Order{
			{ID: "o1", SubscriptionID: "sub-sam", Status: domain.StatusActive, PlanName: "Family Membership", BuyerMemberID: "wix-sam"},
			{ID: "o2", SubscriptionID: "sub-john", Status: domain.StatusActive, PlanName: "Maker Membership", BuyerMemberID: "wix-john"},
		},
		Members: map[string]wix.Member{
			"wix-sam":  {ID: "wix-sam", FirstName: "Sam", LastName: "Fox", LoginEmail: "sam@example.com"},
			"wix-john": {ID: "wix-john", FirstName: "John", LastName: "Smith", LoginEmail: "john@example.com"},
		},
	}
	fd := &fakes.Door{
		KnownPolicies: map[string]string{"pol-base": "Members"},
		Users: []unifi.User{
			{ID: "u-sam", FirstName: "Sam", LastName: "Fox", Email: "sam@example.com", Status: unifi.StatusActive, AccessPolicyIDs: []string{"pol-base"}},
			{ID: "u-john", FirstName: "John", LastName: "Smith", Email: "john@example.com", Status: unifi.StatusActive, AccessPolicyIDs: []string{"pol-base"}},
		},
	}
	wf := &fakes.Waivers{
		Waivers: []waiverforever.Waiver{
			{ID: "w-sam", SignedAt: now.AddDate(0, -1, 0), First: "Sam", Last: "Fox", Email: "sam@example.com", DOB: adultDOB,
				Address: waiverforever.Address{Line1: "12 Oak St", City: "Wilmington", State: "NC", Zip: "28401"}},
			{ID: "w-old", SignedAt: now.AddDate(0, -1, 0), First: "Old", Last: "Fox", Email: "old@example.com", DOB: adultDOB},
			{ID: "w-alex", SignedAt: now.Add(-2 * time.Hour), First: "Alex", Last: "Rivera", Email: "alex@example.com", DOB: adultDOB,
				Address: waiverforever.Address{Line1: "12 Oak Street", City: "Wilmington", State: "NC", Zip: "28401"}},
			{ID: "w-jon", SignedAt: now.Add(-time.Hour), First: "Jon", Last: "Smith", Email: "jon@other.com", DOB: adultDOB},
		},
	}

	cap := &captureNotifier{}
	eng := New(fw, fd, st, nil, Options{BaseAccessPolicyID: "pol-base", Now: func() time.Time { return now }})
	eng.SetWaivers(wf)
	eng.SetNotifier(cap)

	if _, err := eng.ReconcileOnce(ctx, false); err != nil {
		t.Fatal(err)
	}
	if len(cap.reports) != 1 {
		t.Fatalf("got %d reports, want 1", len(cap.reports))
	}
	got := cap.reports[0].NewWaiverPrompts
	if len(got) != 2 {
		t.Fatalf("got %d prompts (%+v), want 2 (w-alex and w-jon)", len(got), got)
	}
	if got[0].WaiverID != "w-alex" || got[0].Kind != domain.WaiverSuggestFamilyAddress || got[0].Candidates[0].WixSubscriptionID != "sub-sam" {
		t.Errorf("prompt[0] = %+v", got[0])
	}
	if got[1].WaiverID != "w-jon" || got[1].Kind != domain.WaiverSuggestName || got[1].Candidates[0].WixSubscriptionID != "sub-john" {
		t.Errorf("prompt[1] = %+v", got[1])
	}
}
