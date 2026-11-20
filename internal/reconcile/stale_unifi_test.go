// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"errors"
	"testing"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/unifi"
)

func staleRow(t *testing.T, st store.Store, unifiID, status string) *domain.Member {
	t.Helper()
	m := &domain.Member{
		WixMemberID: "wix-1", GoogleEmail: "jsmith@cfmakers.com", UnifiUserID: unifiID,
		FirstName: "Jane", LastName: "Smith", PersonalEmail: "jane@personal.com",
		ManagedBy: domain.ManagedByWix, Status: status, WelcomeSent: true,
	}
	if err := st.Upsert(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestClearStaleUnifi_ClearsIDMissingFromController(t *testing.T) {
	ctx := context.Background()
	door := &fakeDoor{Users: []unifi.User{{ID: "uid-someone-else"}}}
	st := store.NewMemory()
	m := staleRow(t, st, "uid-old", domain.StatusMemberSuspended)
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, door, st)

	before, err := eng.ClearStaleUnifi(ctx, m.ID)
	if err != nil {
		t.Fatalf("ClearStaleUnifi: %v", err)
	}
	if before.UnifiUserID != "uid-old" {
		t.Errorf("returned row unifi id = %q, want the pre-clear id uid-old", before.UnifiUserID)
	}
	row, _ := st.GetByID(ctx, m.ID)
	if row.UnifiUserID != "" {
		t.Errorf("stored unifi id = %q, want cleared", row.UnifiUserID)
	}
	if row.Status != domain.StatusMemberSuspended {
		t.Errorf("status = %q, want unchanged (suspended)", row.Status)
	}
	if len(door.Reactivated)+len(door.Deactivated)+len(door.Created) != 0 {
		t.Errorf("ClearStaleUnifi touched UniFi: %+v", door)
	}
}

func TestClearStaleUnifi_RefusesIDOnController(t *testing.T) {
	ctx := context.Background()
	door := &fakeDoor{Users: []unifi.User{{ID: "uid-live"}}}
	st := store.NewMemory()
	m := staleRow(t, st, "uid-live", domain.StatusMemberActive)
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, door, st)

	if _, err := eng.ClearStaleUnifi(ctx, m.ID); !errors.Is(err, ErrUnifiIDNotStale) {
		t.Fatalf("err = %v, want ErrUnifiIDNotStale", err)
	}
	if row, _ := st.GetByID(ctx, m.ID); row.UnifiUserID != "uid-live" {
		t.Errorf("stored unifi id = %q, want untouched", row.UnifiUserID)
	}
}

// A failed listing says nothing about whether the id is stale — same rule as
// the snapshot's unifiOK gate — so nothing is cleared.
func TestClearStaleUnifi_ListErrorLeavesRow(t *testing.T) {
	ctx := context.Background()
	door := &fakeDoor{ListErr: errors.New("controller down")}
	st := store.NewMemory()
	m := staleRow(t, st, "uid-old", domain.StatusMemberSuspended)
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, door, st)

	if _, err := eng.ClearStaleUnifi(ctx, m.ID); err == nil {
		t.Fatal("ClearStaleUnifi succeeded despite a failed listing")
	}
	if row, _ := st.GetByID(ctx, m.ID); row.UnifiUserID != "uid-old" {
		t.Errorf("stored unifi id = %q, want untouched", row.UnifiUserID)
	}
}

func TestClearStaleUnifi_RejectsRowWithoutID(t *testing.T) {
	st := store.NewMemory()
	m := staleRow(t, st, "", domain.StatusMemberSuspended)
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, &fakeDoor{}, st)
	if _, err := eng.ClearStaleUnifi(context.Background(), m.ID); !errors.Is(err, domain.ErrNotAllowed) {
		t.Fatalf("err = %v, want ErrNotAllowed", err)
	}
}

// An own-plan member reactivated with no UniFi id gets a door user in the same
// pass, not one pass later via "complete UniFi".
func TestReconcile_ReactivateWithoutUnifiCreatesDoorUser(t *testing.T) {
	ctx := context.Background()
	dir, door, st := newFakeDir(), &fakeDoor{}, store.NewMemory()
	m := staleRow(t, st, "", domain.StatusMemberSuspended)
	w := &fakeWix{Orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-1"}}}
	eng := newTestEngine(w, dir, &fakeMail{}, door, st)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Reactivated != 1 {
		t.Errorf("reactivated = %d, want 1", sum.Reactivated)
	}
	if len(door.Created) != 1 || door.Created[0] != "jane@personal.com" {
		t.Errorf("door.Created = %v, want [jane@personal.com]", door.Created)
	}
	if len(door.Policies) != 1 {
		t.Errorf("door.Policies = %v, want base policy assigned once", door.Policies)
	}
	row, _ := st.GetByID(ctx, m.ID)
	if row.Status != domain.StatusMemberActive || row.UnifiUserID != "uid-jane@personal.com" {
		t.Errorf("row = status %q unifi %q, want active with the new door user", row.Status, row.UnifiUserID)
	}
}

// A returning member already on the controller under their personal email
// (deactivated, missing the base policy) is adopted, not duplicated: the
// existing user is reactivated and given the policy alongside its others.
func TestReconcile_ReactivateAdoptsExistingDoorUserByEmail(t *testing.T) {
	ctx := context.Background()
	door := &fakeDoor{Users: []unifi.User{{
		ID: "uid-existing", Email: "Jane@Personal.com", Status: unifi.StatusDeactivated,
		AccessPolicyIDs: []string{"policy-shop"},
	}}}
	st := store.NewMemory()
	m := staleRow(t, st, "", domain.StatusMemberSuspended)
	w := &fakeWix{Orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-1"}}}
	eng := newTestEngine(w, newFakeDir(), &fakeMail{}, door, st)

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if len(door.Created) != 0 {
		t.Errorf("door.Created = %v, want none (adopt instead)", door.Created)
	}
	// The fake's listing never changes, so the snapshot later in the pass can
	// still see the user deactivated and repeat the reactivate as drift repair;
	// only the first call is the adoption.
	if len(door.Reactivated) == 0 || door.Reactivated[0] != "uid-existing" {
		t.Errorf("door.Reactivated = %v, want uid-existing first", door.Reactivated)
	}
	if len(door.Ensured) == 0 || len(door.Ensured[0]) != 2 {
		t.Errorf("door.Ensured = %v, want one union of policy-shop + policy-base", door.Ensured)
	}
	if len(door.Policies) != 0 {
		t.Errorf("door.Policies = %v, want no replacing AssignPolicy on an adopted user", door.Policies)
	}
	if row, _ := st.GetByID(ctx, m.ID); row.UnifiUserID != "uid-existing" {
		t.Errorf("stored unifi id = %q, want uid-existing", row.UnifiUserID)
	}
}

// A door user another member already points at is never shared.
func TestCompleteUnifi_DoesNotAdoptUserClaimedByAnotherMember(t *testing.T) {
	ctx := context.Background()
	door := &fakeDoor{Users: []unifi.User{{ID: "uid-taken", Email: "jane@personal.com", Status: unifi.StatusActive}}}
	st := store.NewMemory()
	other := &domain.Member{WixMemberID: "wix-other", UnifiUserID: "uid-taken", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive}
	if err := st.Upsert(ctx, other); err != nil {
		t.Fatal(err)
	}
	m := staleRow(t, st, "", domain.StatusMemberActive)
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, door, st)

	if !eng.completeUnifi(ctx, m, &Summary{}) {
		t.Fatal("completeUnifi failed")
	}
	if len(door.Created) != 1 {
		t.Errorf("door.Created = %v, want a fresh user", door.Created)
	}
	if m.UnifiUserID == "uid-taken" {
		t.Error("adopted a door user another member already points at")
	}
}

// Without a reliable listing, completeUnifi doesn't create blind.
func TestCompleteUnifi_ListErrorCreatesNothing(t *testing.T) {
	ctx := context.Background()
	door := &fakeDoor{ListErr: errors.New("controller down")}
	st := store.NewMemory()
	m := staleRow(t, st, "", domain.StatusMemberActive)
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, door, st)

	sum := &Summary{}
	if eng.completeUnifi(ctx, m, sum) {
		t.Fatal("completeUnifi succeeded despite a failed listing")
	}
	if len(door.Created) != 0 || sum.Errors != 1 {
		t.Errorf("created = %v, errors = %d; want nothing created and one error", door.Created, sum.Errors)
	}
}

// A family dependent comes back active without a door user being created: its
// door access is linked by an operator, as before.
func TestReconcile_DependentReactivateWithoutUnifiCreatesNothing(t *testing.T) {
	ctx := context.Background()
	door, st := &fakeDoor{}, store.NewMemory()
	sp := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberActive)
	dep := &domain.Member{
		SponsorID: sp.ID, GoogleEmail: "dep@cfmakers.com", PersonalEmail: "dep@personal.com",
		FirstName: "Dep", LastName: "Endent", ManagedBy: domain.ManagedByFamily,
		Status: domain.StatusMemberSuspended, WelcomeSent: true,
	}
	if err := st.Upsert(ctx, dep); err != nil {
		t.Fatal(err)
	}
	w := &fakeWix{Orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-sponsor"}}}
	eng := newTestEngine(w, newFakeDir(), &fakeMail{}, door, st)

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	for _, e := range door.Created {
		if e == "dep@personal.com" {
			t.Errorf("created a door user for a dependent: %v", door.Created)
		}
	}
	if row, _ := st.GetByID(ctx, dep.ID); row.Status != domain.StatusMemberActive {
		t.Errorf("dependent status = %q, want active", row.Status)
	}
}

// The dashboard's Reactivate on a manual member with no door user creates one.
func TestReactivateManual_CreatesMissingDoorUser(t *testing.T) {
	ctx := context.Background()
	eng, _, door, st := newManualTestEngine()
	m := mustProvisionManual(t, eng)
	if _, err := eng.DeprovisionManual(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.SetUnifiUserID(ctx, m.ID, ""); err != nil {
		t.Fatal(err)
	}
	door.Users = nil // the door user is gone from UniFi too, so there's nothing to adopt
	created := len(door.Created)

	if _, err := eng.ReactivateManual(ctx, m.ID); err != nil {
		t.Fatalf("ReactivateManual: %v", err)
	}
	if len(door.Created) != created+1 {
		t.Errorf("door.Created = %v, want one new door user", door.Created)
	}
	if row, _ := st.GetByID(ctx, m.ID); row.UnifiUserID == "" || row.Status != domain.StatusMemberActive {
		t.Errorf("row = status %q unifi %q, want active with a door user", row.Status, row.UnifiUserID)
	}
}

var conflict409 = &unifi.APIError{Op: "CreateUser", Status: 409, Code: "CODE_USER_ALREADY_EXISTS"}

// A 409 for an email whose door user another member points at must not link
// that user here too, or change it: it's an error for an operator.
func TestCompleteUnifi_ConflictWithClaimedUserLinksNothing(t *testing.T) {
	ctx := context.Background()
	taken := unifi.User{ID: "uid-taken", Email: "jane@personal.com", Status: unifi.StatusActive, AccessPolicyIDs: []string{"policy-shop"}}
	door := &fakeDoor{Users: []unifi.User{taken}, CreateErr: conflict409}
	st := store.NewMemory()
	other := &domain.Member{WixMemberID: "wix-other", FirstName: "Janet", LastName: "Smith", UnifiUserID: "uid-taken",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive}
	if err := st.Upsert(ctx, other); err != nil {
		t.Fatal(err)
	}
	m := staleRow(t, st, "", domain.StatusMemberActive)
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, door, st)

	sum := &Summary{}
	if eng.completeUnifi(ctx, m, sum) {
		t.Fatal("completeUnifi linked a door user another member owns")
	}
	if sum.Errors != 1 {
		t.Errorf("errors = %d, want 1", sum.Errors)
	}
	if row, _ := st.GetByID(ctx, m.ID); row.UnifiUserID != "" {
		t.Errorf("stored unifi id = %q, want none", row.UnifiUserID)
	}
	if len(door.Policies)+len(door.Ensured)+len(door.Reactivated) != 0 {
		t.Errorf("touched the other member's door user: assign=%v ensure=%v reactivate=%v",
			door.Policies, door.Ensured, door.Reactivated)
	}
}

// A user made in the console between the first listing and the create is
// adopted like any other: reactivated, base policy added to its own.
func TestCompleteUnifi_ConflictAdoptsUserCreatedMeanwhile(t *testing.T) {
	ctx := context.Background()
	door := &fakeDoor{CreateErr: conflict409, UsersAfterConflict: []unifi.User{{
		ID: "uid-new", Email: "jane@personal.com", Status: unifi.StatusDeactivated, AccessPolicyIDs: []string{"policy-shop"},
	}}}
	st := store.NewMemory()
	m := staleRow(t, st, "", domain.StatusMemberActive)
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, door, st)

	if !eng.completeUnifi(ctx, m, &Summary{}) {
		t.Fatal("completeUnifi failed")
	}
	if row, _ := st.GetByID(ctx, m.ID); row.UnifiUserID != "uid-new" {
		t.Errorf("stored unifi id = %q, want uid-new", row.UnifiUserID)
	}
	if len(door.Reactivated) != 1 || door.Reactivated[0] != "uid-new" {
		t.Errorf("reactivated = %v, want [uid-new]", door.Reactivated)
	}
	if len(door.Policies) != 0 || len(door.Ensured) != 1 || len(door.Ensured[0]) != 2 {
		t.Errorf("assign=%v ensure=%v, want only one EnsurePolicy keeping policy-shop", door.Policies, door.Ensured)
	}
}

// A 409 with no user matching the email is an error, not a guess.
func TestCompleteUnifi_ConflictWithNoMatchIsError(t *testing.T) {
	ctx := context.Background()
	door := &fakeDoor{CreateErr: conflict409}
	st := store.NewMemory()
	m := staleRow(t, st, "", domain.StatusMemberActive)
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, door, st)

	sum := &Summary{}
	if eng.completeUnifi(ctx, m, sum) || sum.Errors != 1 {
		t.Errorf("completeUnifi ok with errors=%d, want failure with one error", sum.Errors)
	}
	if row, _ := st.GetByID(ctx, m.ID); row.UnifiUserID != "" {
		t.Errorf("stored unifi id = %q, want none", row.UnifiUserID)
	}
}

// The bulk clear re-checks each member against one listing: it clears the
// stale ones and skips an id that is on the controller, a row with no id, an
// unknown id, and a repeat.
func TestClearStaleUnifiMany(t *testing.T) {
	ctx := context.Background()
	door := &fakeDoor{Users: []unifi.User{{ID: "uid-live"}}}
	st := store.NewMemory()
	mk := func(wix, unifiID string) *domain.Member {
		m := &domain.Member{WixMemberID: wix, UnifiUserID: unifiID, FirstName: wix, ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberSuspended}
		if err := st.Upsert(ctx, m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	stale1, stale2 := mk("w1", "uid-old-1"), mk("w2", "uid-old-2")
	live, none := mk("w3", "uid-live"), mk("w4", "")
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, door, st)

	res, err := eng.ClearStaleUnifiMany(ctx, []string{stale1.ID, live.ID, none.ID, "no-such-id", stale2.ID, stale1.ID})
	if err != nil {
		t.Fatalf("ClearStaleUnifiMany: %v", err)
	}
	if len(res.Cleared) != 2 || res.Cleared[0].UnifiUserID != "uid-old-1" || res.Cleared[1].UnifiUserID != "uid-old-2" {
		t.Errorf("cleared = %+v, want the two stale rows with their old ids", res.Cleared)
	}
	if res.Skipped != 3 {
		t.Errorf("skipped = %d, want 3 (live, no id, unknown)", res.Skipped)
	}
	for _, m := range []*domain.Member{stale1, stale2} {
		if row, _ := st.GetByID(ctx, m.ID); row.UnifiUserID != "" {
			t.Errorf("%s: unifi id = %q, want cleared", m.WixMemberID, row.UnifiUserID)
		}
	}
	if row, _ := st.GetByID(ctx, live.ID); row.UnifiUserID != "uid-live" {
		t.Errorf("live member's id = %q, want untouched", row.UnifiUserID)
	}
}

func TestClearStaleUnifiMany_ListErrorClearsNothing(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	m := staleRow(t, st, "uid-old", domain.StatusMemberSuspended)
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, &fakeDoor{ListErr: errors.New("down")}, st)

	if res, err := eng.ClearStaleUnifiMany(ctx, []string{m.ID}); err == nil || len(res.Cleared) != 0 {
		t.Fatalf("res = %+v, err = %v; want an error and nothing cleared", res, err)
	}
	if row, _ := st.GetByID(ctx, m.ID); row.UnifiUserID != "uid-old" {
		t.Errorf("unifi id = %q, want untouched", row.UnifiUserID)
	}
}
