// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"testing"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
)

// sponsorRow upserts an entitled or unentitled Wix-managed sponsor and returns
// the persisted row (with its assigned ID).
func sponsorRow(t *testing.T, ctx context.Context, st store.Store, wixID string, status string) *domain.Member {
	t.Helper()
	sp := &domain.Member{
		WixMemberID: wixID, PersonalEmail: "sponsor-" + wixID + "@personal.com",
		FirstName: "Sponsor", LastName: wixID, ManagedBy: domain.ManagedByWix,
		Status: status,
	}
	if err := st.Upsert(ctx, sp); err != nil {
		t.Fatalf("upsert sponsor: %v", err)
	}
	return sp
}

func TestReconcile_FamilyDependentReactivatesWithSponsor(t *testing.T) {
	ctx := context.Background()
	door, st := &fakeDoor{}, store.NewMemory()
	sp := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberActive)
	dep := &domain.Member{
		SponsorID: sp.ID, PersonalEmail: "dep@personal.com", UnifiUserID: "uid-dep",
		FirstName: "Dep", LastName: "Endent", ManagedBy: domain.ManagedByFamily,
		Status: domain.StatusMemberSuspended,
	}
	if err := st.Upsert(ctx, dep); err != nil {
		t.Fatalf("upsert dependent: %v", err)
	}

	w := &fakeWix{Orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-sponsor"}}}
	eng := newTestEngine(w, door, st)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Reactivated != 1 {
		t.Errorf("reactivated = %d, want 1 (dependent should follow sponsor's entitlement)", sum.Reactivated)
	}
	row, _ := st.GetByID(ctx, dep.ID)
	if row.Status != domain.StatusMemberActive {
		t.Errorf("dependent status = %q, want active", row.Status)
	}
}

func TestReconcile_FamilyDependentSuspendsWhenSponsorLosesEntitlement(t *testing.T) {
	ctx := context.Background()
	door, st := &fakeDoor{}, store.NewMemory()
	sp := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberActive)
	dep := &domain.Member{
		SponsorID: sp.ID, PersonalEmail: "dep@personal.com", UnifiUserID: "uid-dep",
		FirstName: "Dep", LastName: "Endent", ManagedBy: domain.ManagedByFamily,
		Status: domain.StatusMemberActive,
	}
	if err := st.Upsert(ctx, dep); err != nil {
		t.Fatalf("upsert dependent: %v", err)
	}

	w := &fakeWix{Orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-unrelated"}}} // sponsor no longer entitled
	eng := newTestEngine(w, door, st)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 2 { // sponsor + dependent both deprovisioned
		t.Errorf("suspended = %d, want 2", sum.Suspended)
	}
	row, _ := st.GetByID(ctx, dep.ID)
	if row.Status != domain.StatusMemberSuspended {
		t.Errorf("dependent status = %q, want suspended", row.Status)
	}
}

// A dependent whose sponsor row no longer exists (deleted out from under it)
// falls back to not-entitled rather than being left orphaned-active — issue
// #57's explicit fallback.
func TestReconcile_FamilyDependentSuspendsWhenSponsorMissing(t *testing.T) {
	ctx := context.Background()
	door, st := &fakeDoor{}, store.NewMemory()
	dep := &domain.Member{
		SponsorID: "no-such-sponsor", PersonalEmail: "dep@personal.com", UnifiUserID: "uid-dep",
		FirstName: "Dep", LastName: "Endent", ManagedBy: domain.ManagedByFamily,
		Status: domain.StatusMemberActive,
	}
	if err := st.Upsert(ctx, dep); err != nil {
		t.Fatalf("upsert dependent: %v", err)
	}

	eng := newTestEngine(&fakeWix{Orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-unrelated"}}}, door, st)
	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 1 {
		t.Errorf("suspended = %d, want 1", sum.Suspended)
	}
	row, _ := st.GetByID(ctx, dep.ID)
	if row.Status != domain.StatusMemberSuspended {
		t.Errorf("dependent status = %q, want suspended", row.Status)
	}

	statuses, err := st.ListMemberStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	st2, ok := statuses[row.ID]
	if !ok {
		t.Fatal("no snapshot status recorded for dependent")
	}
	found := false
	for _, p := range st2.Problems {
		if p == "sponsor_missing" {
			found = true
		}
	}
	if !found {
		t.Errorf("problems = %v, want sponsor_missing", st2.Problems)
	}
}

// A Wix-managed member with a sponsor fallback (linked via
// LinkExistingDependent) keeps riding on the sponsor once its own order
// lapses, without ever being re-provisioned or deleted.
func TestReconcile_WixMemberFallsBackToSponsorWhenOwnOrderLapses(t *testing.T) {
	ctx := context.Background()
	door, st := &fakeDoor{}, store.NewMemory()
	sp := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberActive)
	member := &domain.Member{
		WixMemberID: "wix-lapsed", SponsorID: sp.ID, PersonalEmail: "lapsed@personal.com",
		UnifiUserID: "uid-lapsed", FirstName: "Lapsed", LastName: "Member",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberSuspended,
	}
	if err := st.Upsert(ctx, member); err != nil {
		t.Fatalf("upsert member: %v", err)
	}

	// Only the sponsor's order is entitled; wix-lapsed has none.
	w := &fakeWix{Orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-sponsor"}}}
	eng := newTestEngine(w, door, st)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Reactivated != 1 {
		t.Errorf("reactivated = %d, want 1 (member should follow sponsor's entitlement)", sum.Reactivated)
	}
	row, _ := st.GetByID(ctx, member.ID)
	if row.Status != domain.StatusMemberActive {
		t.Errorf("member status = %q, want active", row.Status)
	}
	if row.ManagedBy != domain.ManagedByWix {
		t.Errorf("managed_by = %q, want it to stay wix", row.ManagedBy)
	}
}

// A Wix-managed member with a sponsor fallback is suspended only once BOTH
// their own order and the sponsor's are unentitled.
func TestReconcile_WixMemberWithSponsorFallbackSuspendsWhenBothLapse(t *testing.T) {
	ctx := context.Background()
	door, st := &fakeDoor{}, store.NewMemory()
	sp := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberActive)
	member := &domain.Member{
		WixMemberID: "wix-lapsed", SponsorID: sp.ID, PersonalEmail: "lapsed@personal.com",
		UnifiUserID: "uid-lapsed", FirstName: "Lapsed", LastName: "Member",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive,
	}
	if err := st.Upsert(ctx, member); err != nil {
		t.Fatalf("upsert member: %v", err)
	}

	w := &fakeWix{Orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-unrelated"}}} // neither sponsor nor member has an entitled order
	eng := newTestEngine(w, door, st)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 2 { // sponsor + fallback member both deprovisioned
		t.Errorf("suspended = %d, want 2", sum.Suspended)
	}
	row, _ := st.GetByID(ctx, member.ID)
	if row.Status != domain.StatusMemberSuspended {
		t.Errorf("member status = %q, want suspended", row.Status)
	}
}

// A Wix-managed member whose OWN order is active stays active even while
// their sponsor fallback is unentitled — own entitlement always wins.
func TestReconcile_WixMemberOwnEntitlementOverridesUnentitledSponsor(t *testing.T) {
	ctx := context.Background()
	door, st := &fakeDoor{}, store.NewMemory()
	sp := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberSuspended)
	member := &domain.Member{
		WixMemberID: "wix-active", SponsorID: sp.ID, PersonalEmail: "active@personal.com",
		UnifiUserID: "uid-active", FirstName: "Active", LastName: "Member",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive,
	}
	if err := st.Upsert(ctx, member); err != nil {
		t.Fatalf("upsert member: %v", err)
	}

	w := &fakeWix{Orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-active"}}}
	eng := newTestEngine(w, door, st)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 0 {
		t.Errorf("suspended = %d, want 0 (member is entitled via its own order)", sum.Suspended)
	}
	row, _ := st.GetByID(ctx, member.ID)
	if row.Status != domain.StatusMemberActive {
		t.Errorf("member status = %q, want active", row.Status)
	}
}

func TestLinkFamily_CreatesDependentRow(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	sp := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberActive)
	w := &fakeWix{Orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-sponsor"}}}
	eng := newTestEngine(w, &fakeDoor{}, st)

	req := domain.FamilyLinkRequest{
		SponsorID: sp.ID, FirstName: "Dep", LastName: "Endent",
		PersonalEmail: "dep@personal.com", UnifiUserID: "u-dep",
	}
	if err := eng.LinkFamily(ctx, req); err != nil {
		t.Fatalf("LinkFamily: %v", err)
	}

	rows, err := st.ListByManagedBy(ctx, domain.ManagedByFamily)
	if err != nil || len(rows) != 1 {
		t.Fatalf("ListByManagedBy = %v, %v", rows, err)
	}
	row := rows[0]
	if row.ManagedBy != domain.ManagedByFamily || row.SponsorID != sp.ID {
		t.Errorf("managed_by/sponsor_id = %q/%q, want family/%q", row.ManagedBy, row.SponsorID, sp.ID)
	}
	if row.Status != domain.StatusMemberActive {
		t.Errorf("status = %q, want active (sponsor is entitled)", row.Status)
	}
	if row.WixMemberID != "" {
		t.Errorf("family row must not carry its own wix_member_id, got %q", row.WixMemberID)
	}
	if row.UnifiUserID != "u-dep" {
		t.Errorf("unifi id = %q, want u-dep", row.UnifiUserID)
	}
}

func TestLinkFamily_RejectsNonWixSponsor(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	manual := &domain.Member{
		PersonalEmail: "manual@personal.com", FirstName: "Manual", LastName: "Member",
		ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive,
	}
	if err := st.Upsert(ctx, manual); err != nil {
		t.Fatalf("upsert manual: %v", err)
	}
	eng := newTestEngine(&fakeWix{}, &fakeDoor{}, st)

	err := eng.LinkFamily(ctx, domain.FamilyLinkRequest{
		SponsorID: manual.ID, FirstName: "Dep", LastName: "Endent", UnifiUserID: "u-dep",
	})
	if err == nil {
		t.Fatal("expected an error: sponsor must be ManagedByWix")
	}
}

func TestLinkFamily_UpdatesExistingRowRatherThanDuplicating(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	sp := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberActive)
	dep := &domain.Member{
		SponsorID: sp.ID, FirstName: "Dep", LastName: "Endent",
		ManagedBy: domain.ManagedByFamily, Status: domain.StatusMemberActive,
	}
	if err := st.Upsert(ctx, dep); err != nil {
		t.Fatalf("upsert dep: %v", err)
	}
	w := &fakeWix{Orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-sponsor"}}}
	eng := newTestEngine(w, &fakeDoor{}, st)

	// Confirm the UniFi side for an already-existing dependent — this must
	// update the same row, not mint a second one.
	if err := eng.LinkFamily(ctx, domain.FamilyLinkRequest{
		SponsorID: sp.ID, FirstName: "Dep", LastName: "Endent", UnifiUserID: "u-dep",
	}); err != nil {
		t.Fatalf("LinkFamily (unifi): %v", err)
	}

	rows, err := st.ListByManagedBy(ctx, domain.ManagedByFamily)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("got %d family rows, want 1 (should have updated in place)", len(rows))
	}
	if rows[0].UnifiUserID != "u-dep" {
		t.Errorf("row = %+v, want unifi linked", rows[0])
	}
}
