// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"testing"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
)

func TestProvisionDependent_CreatesGoogleAndUnifi_WhenSponsorEntitled(t *testing.T) {
	ctx := context.Background()
	dir, mail, door, st := newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory()
	sp := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberActive)
	w := &fakeWix{orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-sponsor"}}}
	eng := newTestEngine(w, dir, mail, door, st)

	row, err := eng.ProvisionDependent(ctx, DependentOptions{
		SponsorID: sp.ID, First: "Kid", Last: "Doe", PersonalEmail: "kid@personal.com",
		WithGoogle: true, WithUnifi: true,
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
	if len(dir.created) != 1 {
		t.Errorf("dir.created = %v, want 1 entry", dir.created)
	}
	if len(door.created) != 1 {
		t.Errorf("door.created = %v, want 1 entry", door.created)
	}
	if row.UnifiUserID == "" {
		t.Error("expected a UnifiUserID to be recorded")
	}
	if len(mail.sent) != 1 || mail.sent[0] != "kid@personal.com" {
		t.Errorf("mail.sent = %v, want [kid@personal.com]", mail.sent)
	}
}

func TestProvisionDependent_LeavesRowSuspended_WhenSponsorNotEntitled(t *testing.T) {
	ctx := context.Background()
	dir, mail, door, st := newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory()
	sp := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberActive)
	w := &fakeWix{orders: nil} // sponsor no longer entitled
	eng := newTestEngine(w, dir, mail, door, st)

	row, err := eng.ProvisionDependent(ctx, DependentOptions{
		SponsorID: sp.ID, First: "Kid", Last: "Doe", PersonalEmail: "kid@personal.com",
		WithGoogle: true, WithUnifi: true,
	})
	if err != nil {
		t.Fatalf("ProvisionDependent: %v", err)
	}
	if row.Status != domain.StatusMemberSuspended {
		t.Errorf("status = %q, want suspended", row.Status)
	}
	if len(dir.created) != 1 {
		t.Errorf("dir.created = %v, want 1 entry (account still gets created)", dir.created)
	}
	if len(dir.suspended) != 1 || dir.suspended[0] != row.GoogleEmail {
		t.Errorf("dir.suspended = %v, want [%s] (created then immediately suspended)", dir.suspended, row.GoogleEmail)
	}
	if len(door.created) != 1 {
		t.Errorf("door.created = %v, want 1 entry", door.created)
	}
	if len(door.deactivated) != 1 {
		t.Errorf("door.deactivated = %v, want 1 entry", door.deactivated)
	}
	if len(mail.sent) != 0 {
		t.Errorf("mail.sent = %v, want none — no welcome for a dependent that starts suspended", mail.sent)
	}

	stored, err := st.GetByID(ctx, row.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if stored.Status != domain.StatusMemberSuspended {
		t.Errorf("stored status = %q, want suspended", stored.Status)
	}
}

func TestProvisionDependent_WithGoogleFalse_DoesNotCallSuspendUser(t *testing.T) {
	// Regression test for the GoogleEmail quirk: row.GoogleEmail is set to the
	// computed address even when WithGoogle is false (same as ProvisionManual),
	// so suspending "what was just created" must not try to suspend a Google
	// account that was never actually created.
	ctx := context.Background()
	dir, mail, door, st := newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory()
	sp := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberActive)
	w := &fakeWix{orders: nil} // sponsor not entitled
	eng := newTestEngine(w, dir, mail, door, st)

	row, err := eng.ProvisionDependent(ctx, DependentOptions{
		SponsorID: sp.ID, First: "Kid", Last: "Doe",
		WithGoogle: false, WithUnifi: true,
	})
	if err != nil {
		t.Fatalf("ProvisionDependent: %v", err)
	}
	if len(dir.created) != 0 {
		t.Errorf("dir.created = %v, want none (WithGoogle=false)", dir.created)
	}
	if len(dir.suspended) != 0 {
		t.Errorf("dir.suspended = %v, want none — must not suspend a Google account that was never created", dir.suspended)
	}
	if len(door.created) != 1 {
		t.Errorf("door.created = %v, want 1 entry", door.created)
	}
	if len(door.deactivated) != 1 {
		t.Errorf("door.deactivated = %v, want 1 entry", door.deactivated)
	}
	if row.Status != domain.StatusMemberSuspended {
		t.Errorf("status = %q, want suspended", row.Status)
	}
}

func TestProvisionDependent_RejectsNonWixSponsor(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	manual := &domain.Member{
		GoogleEmail: "manual@cfmakers.com", FirstName: "Manual", LastName: "Member",
		ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive,
	}
	if err := st.Upsert(ctx, manual); err != nil {
		t.Fatalf("upsert manual: %v", err)
	}
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, &fakeDoor{}, st)

	_, err := eng.ProvisionDependent(ctx, DependentOptions{
		SponsorID: manual.ID, First: "Kid", Last: "Doe", WithGoogle: true, WithUnifi: true,
	})
	if err == nil {
		t.Fatal("expected an error: sponsor must be ManagedByWix")
	}
}

func TestProvisionDependent_RejectsUnknownSponsor(t *testing.T) {
	ctx := context.Background()
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory())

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
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, &fakeDoor{}, st)

	if _, err := eng.ProvisionDependent(ctx, DependentOptions{SponsorID: sp.ID, First: "", Last: "Doe"}); err == nil {
		t.Error("expected error for empty First")
	}
	if _, err := eng.ProvisionDependent(ctx, DependentOptions{SponsorID: sp.ID, First: "Kid", Last: ""}); err == nil {
		t.Error("expected error for empty Last")
	}
}

func TestProvisionDependent_RequiresSponsorID(t *testing.T) {
	ctx := context.Background()
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory())

	if _, err := eng.ProvisionDependent(ctx, DependentOptions{First: "Kid", Last: "Doe"}); err == nil {
		t.Error("expected error for empty SponsorID")
	}
}
