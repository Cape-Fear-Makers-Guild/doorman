// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/fakes"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/unifi"
	"github.com/cfmakers/doorman/internal/wix"
	admin "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/googleapi"
)

// --- fakes ---
//
// The fakes are shared with sandbox mode (internal/fakes); these aliases keep
// the tests' historical names.

type (
	fakeWix   = fakes.Wix
	fakeDir   = fakes.Directory
	fakeMail  = fakes.Mailer
	fakeDoor  = fakes.Door
	fakeGroup = fakes.Group
)

func newFakeDir() *fakeDir { return fakes.NewDirectory() }

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// seedBystander stores one suspended manual member, so the empty-database
// tripwire (createGuard) doesn't withhold the creations that tests outside
// guard_test.go are about. Suspended and manual, it takes part in nothing.
func seedBystander(st store.Store) {
	_ = st.Upsert(context.Background(), &domain.Member{
		FirstName: "Bystander", LastName: "Row", PersonalEmail: "bystander@example.invalid",
		ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberSuspended, WelcomeSent: true,
	})
}

func newTestEngine(w WixClient, d Directory, m Mailer, door DoorAccess, st store.Store) *Engine {
	seedBystander(st)
	return New(w, d, m, door, st, discardLogger(), Options{
		WorkspaceDomain:    "cfmakers.com",
		BaseAccessPolicyID: "policy-base",
		Now:                func() time.Time { return time.Date(2026, 6, 4, 0, 0, 0, 0, time.UTC) },
	})
}

// --- tests ---

func TestReconcile_ProvisionsNewEntitledMember(t *testing.T) {
	ctx := context.Background()
	w := &fakeWix{
		Orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1", PlanName: "Maker"}},
		Members: map[string]wix.Member{
			"wix-1": {ID: "wix-1", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@personal.com"},
		},
	}
	dir, mail, door, st := newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory()
	eng := newTestEngine(w, dir, mail, door, st)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Provisioned != 1 {
		t.Errorf("provisioned = %d, want 1", sum.Provisioned)
	}

	row, err := st.GetByWixID(ctx, "wix-1")
	if err != nil {
		t.Fatalf("member not persisted: %v", err)
	}
	if row.GoogleEmail != "jsmith@cfmakers.com" {
		t.Errorf("google email = %q", row.GoogleEmail)
	}
	if row.UnifiUserID == "" {
		t.Errorf("unifi id not set")
	}
	if !row.WelcomeSent {
		t.Errorf("welcome should be marked sent")
	}
	if len(dir.Created) != 1 || len(door.Created) != 1 || len(mail.Sent) != 1 {
		t.Errorf("expected 1 of each side effect: dir=%d door=%d mail=%d",
			len(dir.Created), len(door.Created), len(mail.Sent))
	}
	if len(door.Policies) != 1 || door.Policies[0] != "policy-base" {
		t.Errorf("base policy not assigned: %v", door.Policies)
	}
}

// The UniFi door user must carry the member's personal email, not their Google
// workspace address — that's what Wix carries, and what the audit/dashboard
// cross-reference matches on (an org-domain UniFi email is treated as stale).
func TestReconcile_UnifiUserGetsPersonalEmailNotGoogleEmail(t *testing.T) {
	ctx := context.Background()
	w := &fakeWix{
		Orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1", PlanName: "Maker"}},
		Members: map[string]wix.Member{
			"wix-1": {ID: "wix-1", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@personal.com"},
		},
	}
	dir, mail, door, st := newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory()
	eng := newTestEngine(w, dir, mail, door, st)

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if len(door.Created) != 1 || door.Created[0] != "jane@personal.com" {
		t.Errorf("unifi CreateUser email = %v, want [jane@personal.com]", door.Created)
	}
}

func TestReconcile_Idempotent(t *testing.T) {
	ctx := context.Background()
	w := &fakeWix{
		Orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1"}},
		Members: map[string]wix.Member{
			"wix-1": {ID: "wix-1", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@personal.com"},
		},
	}
	dir, mail, door, st := newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory()
	eng := newTestEngine(w, dir, mail, door, st)

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	// Second pass must not create anything new.
	if len(dir.Created) != 1 {
		t.Errorf("directory creates = %d, want 1 (idempotent)", len(dir.Created))
	}
	if len(door.Created) != 1 {
		t.Errorf("door creates = %d, want 1 (idempotent)", len(door.Created))
	}
	if len(mail.Sent) != 1 {
		t.Errorf("welcome emails = %d, want 1 (idempotent)", len(mail.Sent))
	}
}

func TestReconcile_DeprovisionsNoLongerEntitled(t *testing.T) {
	ctx := context.Background()
	dir, mail, door, st := newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory()

	// pre-existing active Wix member, now absent from entitled set
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-gone", GoogleEmail: "gone@cfmakers.com", UnifiUserID: "uid-gone",
		FirstName: "Gone", LastName: "Member", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive, WelcomeSent: true,
	})
	w := &fakeWix{Orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-unrelated"}}} // nobody entitled
	eng := newTestEngine(w, dir, mail, door, st)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 1 {
		t.Errorf("suspended = %d, want 1", sum.Suspended)
	}
	if len(dir.Suspended) != 1 || len(door.Deactivated) != 1 {
		t.Errorf("expected google suspend + unifi deactivate")
	}
	row, _ := st.GetByEmail(ctx, "gone@cfmakers.com")
	if row.Status != domain.StatusMemberSuspended {
		t.Errorf("status = %q, want suspended", row.Status)
	}
}

// A dependent/linked member with no Google account (GoogleEmail == "" is a
// supported state — see domain.Member.GoogleEmail) must not have the Google
// Directory API called on deprovision: an empty email key renders as
// "/admin/directory/v1/users/" and 404s against the real API.
func TestReconcile_DeprovisionSkipsGoogleWhenNoGoogleAccount(t *testing.T) {
	ctx := context.Background()
	dir, mail, door, st := newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory()
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-gone", UnifiUserID: "uid-gone",
		FirstName: "Gone", LastName: "Member", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive, WelcomeSent: true,
	})
	w := &fakeWix{Orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-unrelated"}}} // nobody entitled
	eng := newTestEngine(w, dir, mail, door, st)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 1 {
		t.Errorf("suspended = %d, want 1", sum.Suspended)
	}
	if len(dir.Suspended) != 0 {
		t.Errorf("google suspend calls = %v, want none for a Google-less member", dir.Suspended)
	}
	if len(door.Deactivated) != 1 {
		t.Errorf("expected unifi deactivate")
	}
}

// Same guard on the reactivate path.
func TestReconcile_ReactivateSkipsGoogleWhenNoGoogleAccount(t *testing.T) {
	ctx := context.Background()
	dir, mail, door, st := newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory()
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-1", UnifiUserID: "uid-1",
		FirstName: "Jane", LastName: "Smith", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberSuspended, WelcomeSent: true,
	})
	w := &fakeWix{Orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-1"}}}
	eng := newTestEngine(w, dir, mail, door, st)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Reactivated != 1 {
		t.Errorf("reactivated = %d, want 1", sum.Reactivated)
	}
	if len(dir.Reactivated) != 0 {
		t.Errorf("google reactivate calls = %v, want none for a Google-less member", dir.Reactivated)
	}
	if len(door.Reactivated) != 1 {
		t.Errorf("expected unifi reactivation")
	}
}

func TestReconcile_ReactivatesSuspendedEntitled(t *testing.T) {
	ctx := context.Background()
	dir, mail, door, st := newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory()
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-1", GoogleEmail: "jsmith@cfmakers.com", UnifiUserID: "uid-1",
		FirstName: "Jane", LastName: "Smith", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberSuspended, WelcomeSent: true,
	})
	w := &fakeWix{Orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-1"}}}
	eng := newTestEngine(w, dir, mail, door, st)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Reactivated != 1 {
		t.Errorf("reactivated = %d, want 1", sum.Reactivated)
	}
	if len(dir.Reactivated) != 1 || len(door.Reactivated) != 1 {
		t.Errorf("expected google + unifi reactivation")
	}
}

// An entitled, active member whose UniFi door user was left deactivated by
// something other than reconcile (a stale link, a manual change in the UniFi
// console) gets it restored automatically — this is the drift-correction step
// that replaced LinkAccounts' old eager reactivation.
func TestReconcile_FixesUnifiDriftForEntitledActiveMember(t *testing.T) {
	ctx := context.Background()
	dir, mail, st := newFakeDir(), &fakeMail{}, store.NewMemory()
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-1", GoogleEmail: "jsmith@cfmakers.com", UnifiUserID: "uid-1",
		FirstName: "Jane", LastName: "Smith", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive, WelcomeSent: true,
	})
	door := &fakeDoor{Users: []unifi.User{
		{ID: "uid-1", FirstName: "Jane", LastName: "Smith", Email: "jane@personal.com", Status: "DEACTIVATED"},
	}}
	w := &fakeWix{Orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-1"}}}
	eng := newTestEngine(w, dir, mail, door, st)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(door.Reactivated) != 1 || door.Reactivated[0] != "uid-1" {
		t.Errorf("unifi reactivations = %v, want one uid-1", door.Reactivated)
	}
	if len(dir.Reactivated) != 0 {
		t.Errorf("drift correction must not touch Google, got %v", dir.Reactivated)
	}
	if sum.Reactivated != 1 {
		t.Errorf("reactivated = %d, want 1", sum.Reactivated)
	}
	row, _ := st.GetByWixID(ctx, "wix-1")
	if row.Status != domain.StatusMemberActive {
		t.Errorf("status = %q, want unchanged active", row.Status)
	}
}

// A member whose row is active but who is NOT entitled must not have UniFi
// reactivated even though the same unifi_inactive_drift condition is true —
// that member is handled by deprovision, not drift correction.
func TestReconcile_DoesNotReactivateUnentitledActiveMember(t *testing.T) {
	ctx := context.Background()
	dir, mail, st := newFakeDir(), &fakeMail{}, store.NewMemory()
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-1", GoogleEmail: "jsmith@cfmakers.com", UnifiUserID: "uid-1",
		FirstName: "Jane", LastName: "Smith", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive, WelcomeSent: true,
	})
	door := &fakeDoor{Users: []unifi.User{
		{ID: "uid-1", FirstName: "Jane", LastName: "Smith", Email: "jane@personal.com", Status: "DEACTIVATED"},
	}}
	w := &fakeWix{Orders: []domain.Order{{Status: domain.StatusEnded, BuyerMemberID: "wix-1"}}}
	eng := newTestEngine(w, dir, mail, door, st)

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if len(door.Reactivated) != 0 {
		t.Errorf("must not reactivate an unentitled member's door user, got %v", door.Reactivated)
	}
}

// The crucial guard: a manual active row with an empty Wix entitled set must NOT be
// deprovisioned (PLAN §11).
func TestReconcile_ManualMemberNeverDeprovisioned(t *testing.T) {
	ctx := context.Background()
	dir, mail, door, st := newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory()
	st.Upsert(ctx, &domain.Member{
		GoogleEmail: "dana@cfmakers.com", UnifiUserID: "uid-doug",
		FirstName: "Doug", LastName: "Maker", ManagedBy: domain.ManagedByManual,
		Status: domain.StatusMemberActive, WelcomeSent: true,
	})
	w := &fakeWix{Orders: nil} // empty entitled set
	eng := newTestEngine(w, dir, mail, door, st)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 0 {
		t.Errorf("suspended = %d, want 0 (manual member must survive)", sum.Suspended)
	}
	if len(dir.Suspended) != 0 || len(door.Deactivated) != 0 {
		t.Errorf("manual member must not be touched: suspended=%v deactivated=%v",
			dir.Suspended, door.Deactivated)
	}
	row, _ := st.GetByEmail(ctx, "dana@cfmakers.com")
	if row.Status != domain.StatusMemberActive {
		t.Errorf("manual member status = %q, want active", row.Status)
	}
}

func TestReconcile_RetriesPendingWelcome(t *testing.T) {
	ctx := context.Background()
	dir, mail, door, st := newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory()
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-1", GoogleEmail: "jsmith@cfmakers.com", GoogleUserID: "gid-1", UnifiUserID: "uid-1",
		FirstName: "Jane", LastName: "Smith", PersonalEmail: "jane@personal.com",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive, WelcomeSent: false,
	})
	w := &fakeWix{Orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-1"}}}
	eng := newTestEngine(w, dir, mail, door, st)

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	// pending welcome should be reset + re-sent
	if len(dir.PwReset) != 1 {
		t.Errorf("password resets = %d, want 1", len(dir.PwReset))
	}
	if len(mail.Sent) != 1 {
		t.Errorf("welcome emails = %d, want 1", len(mail.Sent))
	}
	row, _ := st.GetByEmail(ctx, "jsmith@cfmakers.com")
	if !row.WelcomeSent {
		t.Errorf("welcome should now be marked sent")
	}
}

// A Google create that conflicts (a prior, lost-response create already succeeded)
// must adopt the existing account, not fail — otherwise no row is stored and the
// next pass provisions jsmith2, orphaning the first account (issue #25).
func TestReconcile_AdoptsGoogleAccountOnCreateConflict(t *testing.T) {
	ctx := context.Background()
	w := &fakeWix{
		Orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1", PlanName: "Maker"}},
		Members: map[string]wix.Member{
			"wix-1": {ID: "wix-1", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@personal.com"},
		},
	}
	dir := newFakeDir()
	dir.CreateErr = &googleapi.Error{Code: 409, Message: "Entity already exists."}
	dir.UsersAfterConflict = []*admin.User{{Id: "gid-existing", PrimaryEmail: "jsmith@cfmakers.com"}}
	mail, door, st := &fakeMail{}, &fakeDoor{}, store.NewMemory()
	eng := newTestEngine(w, dir, mail, door, st)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Provisioned != 1 {
		t.Errorf("provisioned = %d, want 1 (conflict must be adopted, not failed)", sum.Provisioned)
	}
	row, err := st.GetByWixID(ctx, "wix-1")
	if err != nil {
		t.Fatalf("member not persisted after adoption: %v", err)
	}
	if row.GoogleUserID != "gid-existing" {
		t.Errorf("google user id = %q, want adopted gid-existing", row.GoogleUserID)
	}
}

// Same hazard on the UniFi side: a create conflict adopts the existing door user
// found by personal email rather than failing, adding the base policy alongside
// the user's own instead of replacing them.
func TestReconcile_AdoptsUnifiAccountOnCreateConflict(t *testing.T) {
	ctx := context.Background()
	w := &fakeWix{
		Orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1", PlanName: "Maker"}},
		Members: map[string]wix.Member{
			"wix-1": {ID: "wix-1", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@personal.com"},
		},
	}
	dir, mail, st := newFakeDir(), &fakeMail{}, store.NewMemory()
	door := &fakeDoor{
		CreateErr: &unifi.APIError{Op: "CreateUser", Status: 409, Code: "CODE_USER_ALREADY_EXISTS"},
		UsersAfterConflict: []unifi.User{{ID: "uid-existing", Email: "jane@personal.com", Status: unifi.StatusActive,
			AccessPolicyIDs: []string{"policy-shop"}}},
	}
	eng := newTestEngine(w, dir, mail, door, st)

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	row, err := st.GetByWixID(ctx, "wix-1")
	if err != nil {
		t.Fatalf("member not persisted: %v", err)
	}
	if row.UnifiUserID != "uid-existing" {
		t.Errorf("unifi user id = %q, want adopted uid-existing", row.UnifiUserID)
	}
	if len(door.Policies) != 0 {
		t.Errorf("AssignPolicy calls = %v, want none (it would replace the user's policies)", door.Policies)
	}
	if len(door.Ensured) == 0 || len(door.Ensured[0]) != 2 {
		t.Errorf("EnsurePolicy calls = %v, want policy-shop + policy-base", door.Ensured)
	}
}

// A read-only pass (apply=false) must read every system, refresh the snapshot,
// and record the plan of pending actions — but mutate nothing. Applying afterward
// must perform exactly the actions the read-only pass planned.
func TestReconcile_ReadOnlyPlansButDoesNotMutate(t *testing.T) {
	ctx := context.Background()
	w := &fakeWix{
		Orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1", PlanName: "Maker"}},
		Members: map[string]wix.Member{
			"wix-1": {ID: "wix-1", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@personal.com"},
		},
	}
	dir, mail, door, st := newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory()
	// A Wix-managed active member no longer entitled → should plan a deprovision.
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-gone", GoogleEmail: "gone@cfmakers.com", UnifiUserID: "uid-gone",
		FirstName: "Gone", LastName: "Member", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive, WelcomeSent: true,
	})
	eng := newTestEngine(w, dir, mail, door, st)

	sum, err := eng.ReconcileOnce(ctx, false) // read-only
	if err != nil {
		t.Fatal(err)
	}

	// Zero mutations on any downstream system.
	if len(dir.Created) != 0 || len(door.Created) != 0 || len(mail.Sent) != 0 ||
		len(dir.Suspended) != 0 || len(door.Deactivated) != 0 || len(dir.Reactivated) != 0 {
		t.Errorf("read-only pass mutated something: created=%v doorCreated=%v mail=%v suspended=%v deactivated=%v",
			dir.Created, door.Created, mail.Sent, dir.Suspended, door.Deactivated)
	}
	// The unentitled member must still be active (not suspended in the store).
	if row, _ := st.GetByEmail(ctx, "gone@cfmakers.com"); row.Status != domain.StatusMemberActive {
		t.Errorf("read-only pass changed member status to %q", row.Status)
	}
	// Summary reflects what *would* happen.
	if sum.Provisioned != 1 || sum.Suspended != 1 {
		t.Errorf("read-only summary: provisioned=%d suspended=%d, want 1 and 1", sum.Provisioned, sum.Suspended)
	}

	// The pass was recorded as read-only, with the plan, and the snapshot ran.
	runs, err := st.ListReconcileRuns(ctx, 1)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %v, err = %v", runs, err)
	}
	if !runs[0].DryRun {
		t.Errorf("read-only pass should be recorded with DryRun=true")
	}
	actions, err := st.ListPlanActions(ctx, runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	prov, _, susp, _ := countPlan(actions)
	if prov != 1 || susp != 1 {
		t.Errorf("planned actions: provision=%d suspend=%d, want 1 and 1", prov, susp)
	}
	// Provision label enriched with the resolved Wix name, not the plan name.
	for _, a := range actions {
		if a.Type == domain.ActionProvision && a.Label != "Jane Smith" {
			t.Errorf("provision label = %q, want resolved name %q", a.Label, "Jane Smith")
		}
	}
	if statuses, _ := st.ListMemberStatus(ctx); len(statuses) == 0 {
		t.Errorf("read-only pass should still refresh the dashboard snapshot")
	}

	// Now apply: the planned actions actually happen.
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if len(dir.Created) != 1 || len(door.Created) != 1 || len(dir.Suspended) != 1 {
		t.Errorf("apply pass did not perform the plan: created=%v suspended=%v", dir.Created, dir.Suspended)
	}
}

// A permanent (non-transient) 4xx from a create must not be retried into an
// adoption or a success — it fails the member and counts an error.
func TestReconcile_PermanentGoogleErrorFailsFast(t *testing.T) {
	ctx := context.Background()
	w := &fakeWix{
		Orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1", PlanName: "Maker"}},
		Members: map[string]wix.Member{
			"wix-1": {ID: "wix-1", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@personal.com"},
		},
	}
	dir := newFakeDir()
	dir.CreateErr = &googleapi.Error{Code: 400, Message: "Invalid Input"}
	mail, door, st := &fakeMail{}, &fakeDoor{}, store.NewMemory()
	eng := newTestEngine(w, dir, mail, door, st)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Provisioned != 0 {
		t.Errorf("provisioned = %d, want 0", sum.Provisioned)
	}
	if sum.Errors != 1 {
		t.Errorf("errors = %d, want 1", sum.Errors)
	}
	if _, err := st.GetByWixID(ctx, "wix-1"); err == nil {
		t.Errorf("no member row should be stored on permanent failure")
	}

	// The error text — not just the count — must survive into the summary and
	// the persisted run, so the dashboard can show why a pass failed (issue #51).
	if len(sum.ErrorMessages) != 1 || !strings.Contains(sum.ErrorMessages[0], "Invalid Input") {
		t.Errorf("ErrorMessages = %v, want one message containing the underlying error text", sum.ErrorMessages)
	}
	runs, err := st.ListReconcileRuns(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || len(runs[0].ErrorMessages) != 1 || runs[0].ErrorMessages[0] != sum.ErrorMessages[0] {
		t.Errorf("persisted run ErrorMessages = %v, want %v", runs[0].ErrorMessages, sum.ErrorMessages)
	}
}

func seedActiveWix(t *testing.T, st store.Store, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("wix-%d", i)
		if err := st.Upsert(context.Background(), &domain.Member{
			WixMemberID: id, GoogleEmail: id + "@cfmakers.com", UnifiUserID: "uid-" + id,
			ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive, WelcomeSent: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// An empty Wix order list (bad token, outage returning 200 []) must never
// suspend everyone.
func TestReconcile_EmptyWixListWithholdsSuspensions(t *testing.T) {
	ctx := context.Background()
	dir, door, st := newFakeDir(), &fakeDoor{}, store.NewMemory()
	seedActiveWix(t, st, 3)
	eng := newTestEngine(&fakeWix{}, dir, &fakeMail{}, door, st)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 0 || len(dir.Suspended) != 0 || len(door.Deactivated) != 0 {
		t.Errorf("suspended despite empty Wix list: sum=%d google=%v unifi=%v", sum.Suspended, dir.Suspended, door.Deactivated)
	}
	if sum.Errors == 0 || !strings.Contains(strings.Join(sum.ErrorMessages, "\n"), "withheld") {
		t.Errorf("expected a recorded 'withheld' error, got %v", sum.ErrorMessages)
	}
}

// A truncated-but-nonempty list that would suspend most members trips the
// ratio cap; a handful of genuine lapses still go through.
func TestReconcile_SuspendCap(t *testing.T) {
	ctx := context.Background()

	// 40 active, 1 entitled -> 39 planned, well over max(5, 10%) = 5.
	dir, door, st := newFakeDir(), &fakeDoor{}, store.NewMemory()
	seedActiveWix(t, st, 40)
	w := &fakeWix{Orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-0"}}}
	sum, err := newTestEngine(w, dir, &fakeMail{}, door, st).ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 0 || len(dir.Suspended) != 0 {
		t.Errorf("over-cap pass suspended %d", sum.Suspended)
	}

	// 40 active, 36 entitled -> 4 planned, under the floor of 5: applied.
	dir, door, st = newFakeDir(), &fakeDoor{}, store.NewMemory()
	seedActiveWix(t, st, 40)
	var orders []domain.Order
	for i := 0; i < 36; i++ {
		orders = append(orders, domain.Order{Status: domain.StatusActive, BuyerMemberID: fmt.Sprintf("wix-%d", i)})
	}
	sum, err = newTestEngine(&fakeWix{Orders: orders}, dir, &fakeMail{}, door, st).ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 4 {
		t.Errorf("under-cap suspended = %d, want 4", sum.Suspended)
	}
}
