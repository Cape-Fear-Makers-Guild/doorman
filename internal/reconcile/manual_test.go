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

func newManualTestEngine() (*Engine, *fakeDoor, store.Store) {
	door, st := &fakeDoor{}, store.NewMemory()
	eng := newTestEngine(&fakeWix{}, door, st)
	return eng, door, st
}

func mustProvisionManual(t *testing.T, eng *Engine) *domain.Member {
	t.Helper()
	m, err := eng.ProvisionManual(context.Background(), ManualOptions{
		First: "Jane", Last: "Doe", PersonalEmail: "jane@personal.com", WithUnifi: true,
	})
	if err != nil {
		t.Fatalf("ProvisionManual: %v", err)
	}
	return m
}

func TestUpdateManual(t *testing.T) {
	eng, _, st := newManualTestEngine()
	m := mustProvisionManual(t, eng)

	updated, err := eng.UpdateManual(context.Background(), m.ID, ManualUpdateOptions{
		First: "Janet", Last: "Doerson", PersonalEmail: "janet@personal.com",
	})
	if err != nil {
		t.Fatalf("UpdateManual: %v", err)
	}
	if updated.FirstName != "Janet" || updated.LastName != "Doerson" || updated.PersonalEmail != "janet@personal.com" {
		t.Errorf("updated = %+v, want Janet Doerson janet@personal.com", updated)
	}
	// UnifiUserID must be untouched by an edit.
	if updated.UnifiUserID != m.UnifiUserID {
		t.Errorf("edit must not touch account ids: got %+v, original %+v", updated, m)
	}

	row, err := st.GetByID(context.Background(), m.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if row.FirstName != "Janet" {
		t.Errorf("store row FirstName = %q, want Janet", row.FirstName)
	}
}

func TestUpdateManual_RequiresFirstAndLast(t *testing.T) {
	eng, _, _ := newManualTestEngine()
	m := mustProvisionManual(t, eng)

	if _, err := eng.UpdateManual(context.Background(), m.ID, ManualUpdateOptions{First: "", Last: "Doe"}); err == nil {
		t.Error("expected error for empty First")
	}
	if _, err := eng.UpdateManual(context.Background(), m.ID, ManualUpdateOptions{First: "Jane", Last: ""}); err == nil {
		t.Error("expected error for empty Last")
	}
}

func TestUpdateManual_RejectsNonManual(t *testing.T) {
	eng, _, st := newManualTestEngine()
	row := &domain.Member{PersonalEmail: "wix@personal.com", FirstName: "A", LastName: "B", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive}
	if err := st.Upsert(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.UpdateManual(context.Background(), row.ID, ManualUpdateOptions{First: "X", Last: "Y"}); err == nil {
		t.Error("expected error editing a non-manual row")
	}
}

func TestUpdateManual_WorksForFamilyMember(t *testing.T) {
	eng, _, st := newManualTestEngine()
	sponsor := &domain.Member{PersonalEmail: "sponsor@personal.com", FirstName: "S", LastName: "P", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive}
	if err := st.Upsert(context.Background(), sponsor); err != nil {
		t.Fatal(err)
	}
	dep := &domain.Member{PersonalEmail: "kid@personal.com", FirstName: "Kid", LastName: "Doe", SponsorID: sponsor.ID, ManagedBy: domain.ManagedByFamily, Status: domain.StatusMemberActive}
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
	eng, door, st := newManualTestEngine()
	m := mustProvisionManual(t, eng)

	if _, err := eng.DeprovisionManual(context.Background(), m.ID); err != nil {
		t.Fatalf("DeprovisionManual: %v", err)
	}
	if len(door.Deactivated) != 1 {
		t.Errorf("door.Deactivated = %v, want 1 entry", door.Deactivated)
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
	eng, door, st := newManualTestEngine()
	m := mustProvisionManual(t, eng)
	if _, err := eng.DeprovisionManual(context.Background(), m.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := eng.ReactivateManual(context.Background(), m.ID); err != nil {
		t.Fatalf("ReactivateManual: %v", err)
	}
	if len(door.Reactivated) != 1 {
		t.Errorf("door.Reactivated = %v, want 1 entry", door.Reactivated)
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
	eng, door, st := newManualTestEngine()
	m := mustProvisionManual(t, eng)

	deleted, err := eng.DeleteManual(context.Background(), m.ID)
	if err != nil {
		t.Fatalf("DeleteManual: %v", err)
	}
	if deleted == nil || deleted.ID != m.ID {
		t.Errorf("DeleteManual returned %+v, want the row it removed (id %s)", deleted, m.ID)
	}
	if len(door.Deactivated) != 0 {
		t.Errorf("door.Deactivated = %v, want none — delete must not touch UniFi", door.Deactivated)
	}
	if _, err := st.GetByID(context.Background(), m.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetByID after delete = %v, want ErrNotFound", err)
	}
}

func TestDeleteManual_WorksForFamilyMember(t *testing.T) {
	eng, door, st := newManualTestEngine()
	sponsor := &domain.Member{PersonalEmail: "sponsor@personal.com", FirstName: "S", LastName: "P", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive}
	if err := st.Upsert(context.Background(), sponsor); err != nil {
		t.Fatal(err)
	}
	dep := &domain.Member{PersonalEmail: "kid@personal.com", FirstName: "Kid", LastName: "Doe", SponsorID: sponsor.ID, ManagedBy: domain.ManagedByFamily, Status: domain.StatusMemberActive}
	if err := st.Upsert(context.Background(), dep); err != nil {
		t.Fatal(err)
	}

	if _, err := eng.DeleteManual(context.Background(), dep.ID); err != nil {
		t.Fatalf("DeleteManual on family row: %v", err)
	}
	if len(door.Deactivated) != 0 {
		t.Errorf("delete must not touch UniFi: door.Deactivated=%v", door.Deactivated)
	}
	if _, err := st.GetByID(context.Background(), dep.ID); err == nil {
		t.Error("expected family row to be gone after delete")
	}
}

func TestDeprovisionReactivate_RejectFamilyMember(t *testing.T) {
	eng, _, st := newManualTestEngine()
	sponsor := &domain.Member{PersonalEmail: "sponsor@personal.com", FirstName: "S", LastName: "P", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive}
	if err := st.Upsert(context.Background(), sponsor); err != nil {
		t.Fatal(err)
	}
	dep := &domain.Member{PersonalEmail: "kid@personal.com", FirstName: "Kid", LastName: "Doe", SponsorID: sponsor.ID, ManagedBy: domain.ManagedByFamily, Status: domain.StatusMemberActive}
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
	eng, _, st := newManualTestEngine()
	row := &domain.Member{PersonalEmail: "wix@personal.com", FirstName: "A", LastName: "B", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive}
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

func TestManualOps_UnknownID(t *testing.T) {
	eng, _, _ := newManualTestEngine()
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
}
