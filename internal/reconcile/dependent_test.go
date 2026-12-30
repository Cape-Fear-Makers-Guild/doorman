// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"testing"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
)

func TestProvisionDependent_CreatesUnifi_WhenSponsorEntitled(t *testing.T) {
	ctx := context.Background()
	door, st := &fakeDoor{}, store.NewMemory()
	sp := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberActive)
	w := &fakeWix{Orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-sponsor"}}}
	eng := newTestEngine(w, door, st)

	row, err := eng.ProvisionDependent(ctx, DependentOptions{
		SponsorID: sp.ID, First: "Kid", Last: "Doe", PersonalEmail: "kid@personal.com",
		WithUnifi: true,
	})
	if err != nil {
		t.Fatalf("ProvisionDependent: %v", err)
	}
	if row.ManagedBy != domain.ManagedByFamily || row.SponsorID != sp.ID {
		t.Errorf("managed_by/sponsor_id = %q/%q, want family/%q", row.ManagedBy, row.SponsorID, sp.ID)
	}
	if row.Status != domain.StatusMemberActive {
		t.Errorf("status = %q, want active (sponsor is entitled)", row.Status)
	}
	if len(door.Created) != 1 {
		t.Errorf("door.Created = %v, want 1 entry", door.Created)
	}
	if row.UnifiUserID == "" {
		t.Error("expected a UnifiUserID to be recorded")
	}
}

func TestProvisionDependent_LeavesRowSuspended_WhenSponsorNotEntitled(t *testing.T) {
	ctx := context.Background()
	door, st := &fakeDoor{}, store.NewMemory()
	sp := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberActive)
	w := &fakeWix{Orders: nil} // sponsor no longer entitled
	eng := newTestEngine(w, door, st)

	row, err := eng.ProvisionDependent(ctx, DependentOptions{
		SponsorID: sp.ID, First: "Kid", Last: "Doe", PersonalEmail: "kid@personal.com",
		WithUnifi: true,
	})
	if err != nil {
		t.Fatalf("ProvisionDependent: %v", err)
	}
	if row.Status != domain.StatusMemberSuspended {
		t.Errorf("status = %q, want suspended", row.Status)
	}
	if len(door.Created) != 1 {
		t.Errorf("door.Created = %v, want 1 entry", door.Created)
	}
	if len(door.Deactivated) != 1 {
		t.Errorf("door.Deactivated = %v, want 1 entry", door.Deactivated)
	}

	stored, err := st.GetByID(ctx, row.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if stored.Status != domain.StatusMemberSuspended {
		t.Errorf("stored status = %q, want suspended", stored.Status)
	}
}

func TestProvisionDependent_RejectsNonWixSponsor(t *testing.T) {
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

	_, err := eng.ProvisionDependent(ctx, DependentOptions{
		SponsorID: manual.ID, First: "Kid", Last: "Doe", WithUnifi: true,
	})
	if err == nil {
		t.Fatal("expected an error: sponsor must be ManagedByWix")
	}
}

func TestProvisionDependent_RejectsUnknownSponsor(t *testing.T) {
	ctx := context.Background()
	eng := newTestEngine(&fakeWix{}, &fakeDoor{}, store.NewMemory())

	_, err := eng.ProvisionDependent(ctx, DependentOptions{
		SponsorID: "no-such-sponsor", First: "Kid", Last: "Doe",
	})
	if err == nil {
		t.Fatal("expected an error for an unknown sponsor id")
	}
}

func TestProvisionDependent_RequiresFirstAndLast(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	sp := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberActive)
	eng := newTestEngine(&fakeWix{}, &fakeDoor{}, st)

	if _, err := eng.ProvisionDependent(ctx, DependentOptions{SponsorID: sp.ID, First: "", Last: "Doe"}); err == nil {
		t.Error("expected error for empty First")
	}
	if _, err := eng.ProvisionDependent(ctx, DependentOptions{SponsorID: sp.ID, First: "Kid", Last: ""}); err == nil {
		t.Error("expected error for empty Last")
	}
}

func TestProvisionDependent_RequiresSponsorID(t *testing.T) {
	ctx := context.Background()
	eng := newTestEngine(&fakeWix{}, &fakeDoor{}, store.NewMemory())

	if _, err := eng.ProvisionDependent(ctx, DependentOptions{First: "Kid", Last: "Doe"}); err == nil {
		t.Error("expected error for empty SponsorID")
	}
}
