// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"errors"
	"testing"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
)

func newManualTestEngine() (*Engine, *fakeDir, *fakeDoor, store.Store) {
	dir, door, st := newFakeDir(), &fakeDoor{}, store.NewMemory()
	eng := newTestEngine(&fakeWix{}, dir, &fakeMail{}, door, st)
	return eng, dir, door, st
}

func newManualTestEngineWithMail() (*Engine, *fakeDir, *fakeMail, store.Store) {
	dir, mail, st := newFakeDir(), &fakeMail{}, store.NewMemory()
	eng := newTestEngine(&fakeWix{}, dir, mail, &fakeDoor{}, st)
	return eng, dir, mail, st
}

func mustProvisionManual(t *testing.T, eng *Engine) *domain.Member {
	t.Helper()
	m, err := eng.ProvisionManual(context.Background(), ManualOptions{
		First: "Jane", Last: "Doe", PersonalEmail: "jane@personal.com", Role: "Intern",
		WithGoogle: true, WithUnifi: true,
	})
	if err != nil {
		t.Fatalf("ProvisionManual: %v", err)
	}
	if m.Role != "Intern" {
		t.Fatalf("ProvisionManual Role = %q, want Intern", m.Role)
	}
	return m
}

func TestUpdateManual(t *testing.T) {
	eng, _, _, st := newManualTestEngine()
	m := mustProvisionManual(t, eng)

	updated, err := eng.UpdateManual(context.Background(), m.ID, ManualUpdateOptions{
		First: "Janet", Last: "Doerson", PersonalEmail: "janet@personal.com", Role: "Wired Wizard mentor",
	})
	if err != nil {
		t.Fatalf("UpdateManual: %v", err)
	}
	if updated.FirstName != "Janet" || updated.LastName != "Doerson" || updated.PersonalEmail != "janet@personal.com" {
		t.Errorf("updated = %+v, want Janet Doerson janet@personal.com", updated)
	}
	// GoogleEmail/GoogleUserID/UnifiUserID must be untouched by an edit.
	if updated.GoogleEmail != m.GoogleEmail || updated.GoogleUserID != m.GoogleUserID || updated.UnifiUserID != m.UnifiUserID {
		t.Errorf("edit must not touch account ids: got %+v, original %+v", updated, m)
	}

	row, err := st.GetByID(context.Background(), m.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if row.FirstName != "Janet" || row.Role != "Wired Wizard mentor" {
		t.Errorf("store row = %q / role %q, want Janet / Wired Wizard mentor", row.FirstName, row.Role)
	}
}

func TestUpdateManual_RequiresFirstAndLast(t *testing.T) {
	eng, _, _, _ := newManualTestEngine()
	m := mustProvisionManual(t, eng)

	if _, err := eng.UpdateManual(context.Background(), m.ID, ManualUpdateOptions{First: "", Last: "Doe"}); err == nil {
		t.Error("expected error for empty First")
	}
	if _, err := eng.UpdateManual(context.Background(), m.ID, ManualUpdateOptions{First: "Jane", Last: ""}); err == nil {
		t.Error("expected error for empty Last")
	}
}

func TestUpdateManual_RejectsNonManual(t *testing.T) {
	eng, _, _, st := newManualTestEngine()
	row := &domain.Member{GoogleEmail: "wix@cfmakers.com", FirstName: "A", LastName: "B", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive}
	if err := st.Upsert(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.UpdateManual(context.Background(), row.ID, ManualUpdateOptions{First: "X", Last: "Y"}); err == nil {
		t.Error("expected error editing a non-manual row")
	}
}

func TestUpdateManual_WorksForFamilyMember(t *testing.T) {
	eng, _, _, st := newManualTestEngine()
	sponsor := &domain.Member{GoogleEmail: "sponsor@cfmakers.com", FirstName: "S", LastName: "P", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive}
	if err := st.Upsert(context.Background(), sponsor); err != nil {
		t.Fatal(err)
	}
	dep := &domain.Member{GoogleEmail: "kid@cfmakers.com", FirstName: "Kid", LastName: "Doe", SponsorID: sponsor.ID, ManagedBy: domain.ManagedByFamily, Status: domain.StatusMemberActive}
	if err := st.Upsert(context.Background(), dep); err != nil {
		t.Fatal(err)
	}

	updated, err := eng.UpdateManual(context.Background(), dep.ID, ManualUpdateOptions{First: "Kiddo", Last: "Doe", PersonalEmail: "kiddo@personal.com"})
	if err != nil {
		t.Fatalf("UpdateManual on family row: %v", err)
	}
	if updated.FirstName != "Kiddo" {
		t.Errorf("updated.FirstName = %q, want Kiddo", updated.FirstName)
	}
}

func TestDeprovisionManual_LeavesRowSuspended(t *testing.T) {
	eng, dir, door, st := newManualTestEngine()
	m := mustProvisionManual(t, eng)

	if _, err := eng.DeprovisionManual(context.Background(), m.ID); err != nil {
		t.Fatalf("DeprovisionManual: %v", err)
	}
	if len(dir.suspended) != 1 || dir.suspended[0] != m.GoogleEmail {
		t.Errorf("dir.suspended = %v, want [%s]", dir.suspended, m.GoogleEmail)
	}
	if len(door.deactivated) != 1 {
		t.Errorf("door.deactivated = %v, want 1 entry", door.deactivated)
	}
	row, err := st.GetByID(context.Background(), m.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if row.Status != domain.StatusMemberSuspended {
		t.Errorf("status = %s, want suspended", row.Status)
	}
}

func TestReactivateManual_RestoresAccess(t *testing.T) {
	eng, dir, door, st := newManualTestEngine()
	m := mustProvisionManual(t, eng)
	if _, err := eng.DeprovisionManual(context.Background(), m.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := eng.ReactivateManual(context.Background(), m.ID); err != nil {
		t.Fatalf("ReactivateManual: %v", err)
	}
	if len(dir.reactivd) != 1 || dir.reactivd[0] != m.GoogleEmail {
		t.Errorf("dir.reactivd = %v, want [%s]", dir.reactivd, m.GoogleEmail)
	}
	if len(door.reactivated) != 1 {
		t.Errorf("door.reactivated = %v, want 1 entry", door.reactivated)
	}
	row, err := st.GetByID(context.Background(), m.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if row.Status != domain.StatusMemberActive {
		t.Errorf("status = %s, want active", row.Status)
	}
}

func TestDeleteManual_RemovesRowWithoutTouchingAccounts(t *testing.T) {
	eng, dir, door, st := newManualTestEngine()
	m := mustProvisionManual(t, eng)

	deleted, err := eng.DeleteManual(context.Background(), m.ID)
	if err != nil {
		t.Fatalf("DeleteManual: %v", err)
	}
	if deleted == nil || deleted.ID != m.ID {
		t.Errorf("DeleteManual returned %+v, want the row it removed (id %s)", deleted, m.ID)
	}
	if len(dir.suspended) != 0 {
		t.Errorf("dir.suspended = %v, want none — delete must not touch Google", dir.suspended)
	}
	if len(door.deactivated) != 0 {
		t.Errorf("door.deactivated = %v, want none — delete must not touch UniFi", door.deactivated)
	}
	if _, err := st.GetByID(context.Background(), m.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetByID after delete = %v, want ErrNotFound", err)
	}
}

func TestDeleteManual_WorksForFamilyMember(t *testing.T) {
	eng, dir, door, st := newManualTestEngine()
	sponsor := &domain.Member{GoogleEmail: "sponsor@cfmakers.com", FirstName: "S", LastName: "P", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive}
	if err := st.Upsert(context.Background(), sponsor); err != nil {
		t.Fatal(err)
	}
	dep := &domain.Member{GoogleEmail: "kid@cfmakers.com", FirstName: "Kid", LastName: "Doe", SponsorID: sponsor.ID, ManagedBy: domain.ManagedByFamily, Status: domain.StatusMemberActive}
	if err := st.Upsert(context.Background(), dep); err != nil {
		t.Fatal(err)
	}

	if _, err := eng.DeleteManual(context.Background(), dep.ID); err != nil {
		t.Fatalf("DeleteManual on family row: %v", err)
	}
	if len(dir.suspended) != 0 || len(door.deactivated) != 0 {
		t.Errorf("delete must not touch Google/UniFi: dir.suspended=%v door.deactivated=%v", dir.suspended, door.deactivated)
	}
	if _, err := st.GetByID(context.Background(), dep.ID); err == nil {
		t.Error("expected family row to be gone after delete")
	}
}

func TestDeprovisionReactivate_RejectFamilyMember(t *testing.T) {
	eng, _, _, st := newManualTestEngine()
	sponsor := &domain.Member{GoogleEmail: "sponsor@cfmakers.com", FirstName: "S", LastName: "P", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive}
	if err := st.Upsert(context.Background(), sponsor); err != nil {
		t.Fatal(err)
	}
	dep := &domain.Member{GoogleEmail: "kid@cfmakers.com", FirstName: "Kid", LastName: "Doe", SponsorID: sponsor.ID, ManagedBy: domain.ManagedByFamily, Status: domain.StatusMemberActive}
	if err := st.Upsert(context.Background(), dep); err != nil {
		t.Fatal(err)
	}

	if _, err := eng.DeprovisionManual(context.Background(), dep.ID); err == nil {
		t.Error("expected error deprovisioning a family row — its status is driven by the sponsor cascade instead")
	}
	if _, err := eng.ReactivateManual(context.Background(), dep.ID); err == nil {
		t.Error("expected error reactivating a family row — its status is driven by the sponsor cascade instead")
	}
}

func TestDeprovisionReactivateDelete_RejectNonManual(t *testing.T) {
	eng, _, _, st := newManualTestEngine()
	row := &domain.Member{GoogleEmail: "wix@cfmakers.com", FirstName: "A", LastName: "B", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive}
	if err := st.Upsert(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.DeprovisionManual(context.Background(), row.ID); err == nil {
		t.Error("expected error deprovisioning a non-manual row")
	}
	if _, err := eng.ReactivateManual(context.Background(), row.ID); err == nil {
		t.Error("expected error reactivating a non-manual row")
	}
	if _, err := eng.DeleteManual(context.Background(), row.ID); err == nil {
		t.Error("expected error deleting a non-manual row")
	}
}

func TestResendWelcome_ResetsPasswordAndSendsEmail(t *testing.T) {
	eng, dir, mail, _ := newManualTestEngineWithMail()
	m := mustProvisionManual(t, eng)

	if err := eng.ResendWelcome(context.Background(), m.ID); err != nil {
		t.Fatalf("ResendWelcome: %v", err)
	}
	if len(dir.pwReset) != 1 || dir.pwReset[0] != m.GoogleEmail {
		t.Errorf("dir.pwReset = %v, want [%s]", dir.pwReset, m.GoogleEmail)
	}
	// mustProvisionManual already sends the initial welcome email; resend adds a second.
	if len(mail.sent) != 2 || mail.sent[1] != m.PersonalEmail {
		t.Errorf("mail.sent = %v, want a second send to [%s]", mail.sent, m.PersonalEmail)
	}
}

func TestResendWelcome_WorksForNonManual(t *testing.T) {
	// Unlike edit/deprovision/reactivate/delete, resend-welcome isn't
	// manual-only: it doesn't touch status or the entitlement diff.
	eng, dir, mail, st := newManualTestEngineWithMail()
	row := &domain.Member{
		GoogleEmail: "wix@cfmakers.com", PersonalEmail: "wix-personal@example.com",
		FirstName: "A", LastName: "B", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive,
	}
	if err := st.Upsert(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	if err := eng.ResendWelcome(context.Background(), row.ID); err != nil {
		t.Fatalf("ResendWelcome on a Wix-managed row: %v", err)
	}
	if len(dir.pwReset) != 1 || dir.pwReset[0] != row.GoogleEmail {
		t.Errorf("dir.pwReset = %v, want [%s]", dir.pwReset, row.GoogleEmail)
	}
	if len(mail.sent) != 1 || mail.sent[0] != row.PersonalEmail {
		t.Errorf("mail.sent = %v, want [%s]", mail.sent, row.PersonalEmail)
	}
}

func TestManualOps_UnknownID(t *testing.T) {
	eng, _, _, _ := newManualTestEngine()
	if _, err := eng.UpdateManual(context.Background(), "nope", ManualUpdateOptions{First: "A", Last: "B"}); err == nil {
		t.Error("expected error for unknown id")
	}
	if _, err := eng.DeprovisionManual(context.Background(), "nope"); err == nil {
		t.Error("expected error for unknown id")
	}
	if _, err := eng.ReactivateManual(context.Background(), "nope"); err == nil {
		t.Error("expected error for unknown id")
	}
	if _, err := eng.DeleteManual(context.Background(), "nope"); err == nil {
		t.Error("expected error for unknown id")
	}
	if err := eng.ResendWelcome(context.Background(), "nope"); err == nil {
		t.Error("expected error for unknown id")
	}
}
