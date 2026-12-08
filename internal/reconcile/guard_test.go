// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/unifi"
	"github.com/cfmakers/doorman/internal/wix"
)

// Tests for the safety guards (issue #114): the mass-creation guard, the
// empty-database tripwire, the mass-suspension guard, and a person's
// override of each.

func newGuardEngine(w WixClient, dir Directory, door DoorAccess, st store.Store) *Engine {
	return New(w, dir, &fakeMail{}, door, st, discardLogger(), Options{
		WorkspaceDomain:    "cfmakers.com",
		BaseAccessPolicyID: "policy-base",
		Now:                func() time.Time { return time.Date(2026, 6, 4, 0, 0, 0, 0, time.UTC) },
	})
}

// guardFixture is a Wix site with `existing` entitled members who already
// have complete rows, and `fresh` entitled members with no row yet.
func guardFixture(t *testing.T, existing, fresh int) (*fakeWix, store.Store) {
	t.Helper()
	ctx := context.Background()
	w := &fakeWix{Members: map[string]wix.Member{}}
	st := store.NewMemory()
	add := func(id string) {
		w.Orders = append(w.Orders, domain.Order{ID: "o-" + id, Status: domain.StatusActive, BuyerMemberID: id, PlanName: "Maker"})
		w.Members[id] = wix.Member{ID: id, FirstName: "First" + id, LastName: "Last", LoginEmail: id + "@personal.com"}
	}
	for i := range existing {
		id := fmt.Sprintf("old%d", i)
		add(id)
		if err := st.Upsert(ctx, &domain.Member{
			WixMemberID: id, FirstName: "First" + id, LastName: "Last", PersonalEmail: id + "@personal.com",
			GoogleEmail: id + "@cfmakers.com", GoogleUserID: "g-" + id, UnifiUserID: "u-" + id,
			ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive, WelcomeSent: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range fresh {
		add(fmt.Sprintf("new%d", i))
	}
	return w, st
}

func latestRun(t *testing.T, st store.Store) (domain.ReconcileRun, []domain.PlannedAction) {
	t.Helper()
	runs, err := st.ListReconcileRuns(context.Background(), 1)
	if err != nil || len(runs) == 0 {
		t.Fatalf("no run recorded: %v", err)
	}
	actions, err := st.ListPlanActions(context.Background(), runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	return runs[0], actions
}

func countWithheld(actions []domain.PlannedAction, typ string) (planned, withheld int) {
	for _, a := range actions {
		if a.Type != typ {
			continue
		}
		planned++
		if strings.Contains(a.Reason, "WITHHELD") {
			withheld++
		}
	}
	return
}

func hasError(msgs []string, prefix string) bool {
	for _, m := range msgs {
		if strings.HasPrefix(m, prefix+": ") {
			return true
		}
	}
	return false
}

func TestCreateGuard(t *testing.T) {
	e := newGuardEngine(&fakeWix{}, newFakeDir(), &fakeDoor{}, store.NewMemory())
	cases := []struct {
		name                           string
		rows, planned, entitled, allow int
		withheld                       bool
	}{
		{"nothing planned", 0, 0, 0, 0, false},
		{"empty database, one creation", 0, 1, 0, 0, true},
		{"empty database, overridden", 0, 84, 0, 84, false},
		{"at the floor", 10, 5, 10, 0, false},
		{"just over the floor", 10, 6, 10, 0, true},
		{"at 10% of entitled", 200, 20, 200, 0, false},
		{"just over 10% of entitled", 200, 21, 200, 0, true},
		{"override covers it", 200, 21, 200, 21, false},
		{"override too small", 200, 22, 200, 21, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := e.createGuard(c.rows, c.planned, c.entitled, c.allow)
			if (got != "") != c.withheld {
				t.Errorf("createGuard(%d, %d, %d, %d) = %q, want withheld=%v",
					c.rows, c.planned, c.entitled, c.allow, got, c.withheld)
			}
		})
	}
}

func TestSuspendGuard(t *testing.T) {
	e := newGuardEngine(&fakeWix{}, newFakeDir(), &fakeDoor{}, store.NewMemory())
	cases := []struct {
		name                           string
		orders, planned, active, allow int
		withheld                       bool
	}{
		{"nothing planned", 0, 0, 10, 0, false},
		{"no Wix orders", 0, 1, 10, 0, true},
		{"no Wix orders, overridden", 0, 10, 10, 10, false},
		{"at the floor", 5, 5, 10, 0, false},
		{"just over the floor", 5, 6, 10, 0, true},
		{"at 10% of active", 5, 20, 200, 0, false},
		{"just over 10% of active", 5, 21, 200, 0, true},
		{"override covers it", 5, 21, 200, 21, false},
		{"override too small", 5, 22, 200, 21, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := e.suspendGuard(c.orders, c.planned, c.active, c.allow, "")
			if (got != "") != c.withheld {
				t.Errorf("suspendGuard(%d, %d, %d, %d) = %q, want withheld=%v",
					c.orders, c.planned, c.active, c.allow, got, c.withheld)
			}
		})
	}
}

// TestCreateGuard_AtLimitApplies: with 10 existing entitled members the
// limit is the floor of 5, so 5 new members are created.
func TestCreateGuard_AtLimitApplies(t *testing.T) {
	w, st := guardFixture(t, 10, 5)
	dir, door := newFakeDir(), &fakeDoor{}
	eng := newGuardEngine(w, dir, door, st)

	sum, err := eng.ReconcileOnce(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Provisioned != 5 || sum.WithheldCreations != 0 {
		t.Errorf("provisioned=%d withheld=%d, want 5/0", sum.Provisioned, sum.WithheldCreations)
	}
	if len(dir.Created) != 5 {
		t.Errorf("google creates = %d, want 5", len(dir.Created))
	}
	run, _ := latestRun(t, st)
	if hasError(run.ErrorMessages, CreateGuardError) {
		t.Errorf("errors = %v, want no creation guard error", run.ErrorMessages)
	}
}

// TestCreateGuard_OverLimitWithholdsAll: one over the limit withholds every
// creation, records an error, and marks each planned provision WITHHELD.
func TestCreateGuard_OverLimitWithholdsAll(t *testing.T) {
	w, st := guardFixture(t, 10, 6)
	dir, door := newFakeDir(), &fakeDoor{}
	eng := newGuardEngine(w, dir, door, st)

	sum, err := eng.ReconcileOnce(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Provisioned != 0 || sum.WithheldCreations != 6 {
		t.Errorf("provisioned=%d withheld=%d, want 0/6", sum.Provisioned, sum.WithheldCreations)
	}
	if len(dir.Created) != 0 || len(door.Created) != 0 {
		t.Errorf("creates google=%v unifi=%v, want none", dir.Created, door.Created)
	}
	run, actions := latestRun(t, st)
	if planned, withheld := countWithheld(actions, domain.ActionProvision); planned != 6 || withheld != 6 {
		t.Errorf("provisions planned=%d withheld=%d, want 6/6", planned, withheld)
	}
	if !hasError(run.ErrorMessages, CreateGuardError) {
		t.Errorf("errors = %v, want a creation guard error", run.ErrorMessages)
	}
	if run.WithheldCreations != 6 {
		t.Errorf("run.WithheldCreations = %d, want 6", run.WithheldCreations)
	}
}

// TestCreateGuard_ReadOnlyPassRecordsWithheld: a read-only pass reports the
// guard the same way, so the dashboard can offer the override before anyone
// applies anything.
func TestCreateGuard_ReadOnlyPassRecordsWithheld(t *testing.T) {
	w, st := guardFixture(t, 10, 6)
	eng := newGuardEngine(w, newFakeDir(), &fakeDoor{}, st)
	if _, err := eng.ReconcileOnce(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	run, actions := latestRun(t, st)
	if _, withheld := countWithheld(actions, domain.ActionProvision); withheld != 6 || run.WithheldCreations != 6 {
		t.Errorf("withheld actions=%d run.WithheldCreations=%d, want 6/6", withheld, run.WithheldCreations)
	}
}

// TestCreateGuard_OverrideApplies: approving the withheld count lets the
// pass create them; approving fewer than are planned doesn't.
func TestCreateGuard_OverrideApplies(t *testing.T) {
	t.Run("covers", func(t *testing.T) {
		w, st := guardFixture(t, 10, 6)
		dir := newFakeDir()
		eng := newGuardEngine(w, dir, &fakeDoor{}, st)
		sum, err := eng.Reconcile(context.Background(), PassOptions{Apply: true, AllowCreations: 6})
		if err != nil {
			t.Fatal(err)
		}
		if sum.Provisioned != 6 || sum.WithheldCreations != 0 || len(dir.Created) != 6 {
			t.Errorf("provisioned=%d withheld=%d creates=%d, want 6/0/6", sum.Provisioned, sum.WithheldCreations, len(dir.Created))
		}
	})
	t.Run("too small", func(t *testing.T) {
		w, st := guardFixture(t, 10, 7)
		dir := newFakeDir()
		eng := newGuardEngine(w, dir, &fakeDoor{}, st)
		sum, err := eng.Reconcile(context.Background(), PassOptions{Apply: true, AllowCreations: 6})
		if err != nil {
			t.Fatal(err)
		}
		if sum.Provisioned != 0 || sum.WithheldCreations != 7 || len(dir.Created) != 0 {
			t.Errorf("provisioned=%d withheld=%d creates=%d, want 0/7/0", sum.Provisioned, sum.WithheldCreations, len(dir.Created))
		}
	})
}

// TestCreateGuard_CountsRoleMembers: unclaimed role door users count toward
// the cap alongside new Wix members, and are withheld with them.
func TestCreateGuard_CountsRoleMembers(t *testing.T) {
	w, st := guardFixture(t, 10, 3)
	door := &fakeDoor{Groups: roleGroups([]string{"u-r1", "u-r2", "u-r3"}, nil, nil)}
	for i := 1; i <= 3; i++ {
		door.Users = append(door.Users, unifi.User{
			ID: fmt.Sprintf("u-r%d", i), FirstName: "Role", LastName: fmt.Sprint(i),
			Email: fmt.Sprintf("role%d@gmail.com", i), Status: unifi.StatusActive,
		})
	}
	eng := newGuardEngine(w, newFakeDir(), door, st)
	sum, err := eng.ReconcileOnce(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.WithheldCreations != 6 || sum.Provisioned != 0 {
		t.Errorf("withheld=%d provisioned=%d, want 6/0 (3 Wix + 3 role)", sum.WithheldCreations, sum.Provisioned)
	}
	_, actions := latestRun(t, st)
	if planned, withheld := countWithheld(actions, domain.ActionProvisionRole); planned != 3 || withheld != 3 {
		t.Errorf("role provisions planned=%d withheld=%d, want 3/3", planned, withheld)
	}
	if memberByUnifi(t, st, "u-r1") != nil {
		t.Error("role member created despite the guard")
	}
}

// TestCreateGuard_EmptyDatabaseTripwire: with no member rows at all, even a
// single creation (well under the floor) is withheld, and nothing is
// mutated anywhere.
func TestCreateGuard_EmptyDatabaseTripwire(t *testing.T) {
	w, st := guardFixture(t, 0, 1)
	dir, door := newFakeDir(), &fakeDoor{}
	eng := newGuardEngine(w, dir, door, st)

	sum, err := eng.ReconcileOnce(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Provisioned != 0 || sum.WithheldCreations != 1 {
		t.Errorf("provisioned=%d withheld=%d, want 0/1", sum.Provisioned, sum.WithheldCreations)
	}
	if len(dir.Created)+len(dir.Suspended)+len(door.Created)+len(door.Deactivated) != 0 {
		t.Errorf("mutations: google created=%v suspended=%v, unifi created=%v deactivated=%v; want none",
			dir.Created, dir.Suspended, door.Created, door.Deactivated)
	}
	if all, _ := st.ListAll(context.Background()); len(all) != 0 {
		t.Errorf("rows = %d, want 0", len(all))
	}
	run, actions := latestRun(t, st)
	if !hasError(run.ErrorMessages, CreateGuardError) || !strings.Contains(strings.Join(run.ErrorMessages, "\n"), "empty") {
		t.Errorf("errors = %v, want the empty-database tripwire", run.ErrorMessages)
	}
	if _, withheld := countWithheld(actions, domain.ActionProvision); withheld != 1 {
		t.Errorf("withheld provisions = %d, want 1", withheld)
	}

	// The override is how a first deployment gets started.
	sum, err = eng.Reconcile(context.Background(), PassOptions{Apply: true, AllowCreations: 1})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Provisioned != 1 || len(dir.Created) != 1 {
		t.Errorf("after override: provisioned=%d creates=%d, want 1/1", sum.Provisioned, len(dir.Created))
	}
}

// TestSuspendGuard_OverrideApplies: suspensions over the limit are withheld
// until a person approves that many.
func TestSuspendGuard_OverrideApplies(t *testing.T) {
	// 10 members, 6 of whom lapse: over the floor of 5.
	w, st := guardFixture(t, 10, 0)
	var keep []domain.Order
	for _, o := range w.Orders {
		if o.BuyerMemberID >= "old6" {
			keep = append(keep, o)
		}
	}
	w.Orders = keep
	dir := newFakeDir()
	eng := newGuardEngine(w, dir, &fakeDoor{}, st)

	sum, err := eng.ReconcileOnce(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 0 || sum.WithheldSuspensions != 6 {
		t.Fatalf("suspended=%d withheld=%d, want 0/6", sum.Suspended, sum.WithheldSuspensions)
	}
	run, _ := latestRun(t, st)
	if run.WithheldSuspensions != 6 || !hasError(run.ErrorMessages, SuspendGuardError) {
		t.Errorf("run withheld=%d errors=%v, want 6 and a suspension guard error", run.WithheldSuspensions, run.ErrorMessages)
	}

	sum, err = eng.Reconcile(context.Background(), PassOptions{Apply: true, AllowSuspensions: 6})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 6 || sum.WithheldSuspensions != 0 || len(dir.Suspended) != 6 {
		t.Errorf("after override: suspended=%d withheld=%d google suspends=%d, want 6/0/6",
			sum.Suspended, sum.WithheldSuspensions, len(dir.Suspended))
	}
}

// TestSuspendGuard_UnknownOrderStatus (issue #9): one order with a status
// doorman doesn't recognize makes the whole Wix read untrusted. Even a single
// lapse, well under the mass-suspension limit, is withheld and marked so in
// the plan, and the run's errors name the odd order. Provisioning still runs,
// and a person's override still applies the suspension.
func TestSuspendGuard_UnknownOrderStatus(t *testing.T) {
	w, st := guardFixture(t, 10, 1)
	w.Orders[0].Status = "SUSPENDED_BY_WIX" // old0: entitled no more, as far as doorman can tell
	dir := newFakeDir()
	door := &fakeDoor{}
	eng := newGuardEngine(w, dir, door, st)

	sum, err := eng.ReconcileOnce(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 0 || sum.WithheldSuspensions != 1 || len(dir.Suspended) != 0 {
		t.Fatalf("suspended=%d withheld=%d google suspends=%v, want 0/1/none",
			sum.Suspended, sum.WithheldSuspensions, dir.Suspended)
	}
	if sum.Provisioned != 1 {
		t.Errorf("provisioned=%d, want 1 (only suspensions are withheld)", sum.Provisioned)
	}
	run, actions := latestRun(t, st)
	if planned, withheld := countWithheld(actions, domain.ActionDeprovision); planned != 1 || withheld != 1 {
		t.Errorf("suspensions planned=%d withheld=%d, want 1/1", planned, withheld)
	}
	if !hasError(run.ErrorMessages, UnknownStatusError) || !hasError(run.ErrorMessages, SuspendGuardError) {
		t.Errorf("errors = %v, want an unknown-status error and a suspension guard error", run.ErrorMessages)
	}
	if msgs := strings.Join(run.ErrorMessages, "\n"); !strings.Contains(msgs, "o-old0:SUSPENDED_BY_WIX") {
		t.Errorf("errors = %v, want the order id and status named", run.ErrorMessages)
	}

	sum, err = eng.Reconcile(context.Background(), PassOptions{Apply: true, AllowSuspensions: 1})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 1 || sum.WithheldSuspensions != 0 {
		t.Errorf("after override: suspended=%d withheld=%d, want 1/0", sum.Suspended, sum.WithheldSuspensions)
	}
}

// TestUnknownOrderStatus_NothingToSuspend: with no suspension planned, an
// unknown status is still recorded but withholds nothing.
func TestUnknownOrderStatus_NothingToSuspend(t *testing.T) {
	w, st := guardFixture(t, 3, 0)
	w.Orders = append(w.Orders, domain.Order{ID: "o-x", Status: "MYSTERY", BuyerMemberID: "nobody"})
	eng := newGuardEngine(w, newFakeDir(), &fakeDoor{}, st)

	sum, err := eng.ReconcileOnce(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.WithheldSuspensions != 0 {
		t.Errorf("withheld=%d, want 0", sum.WithheldSuspensions)
	}
	run, _ := latestRun(t, st)
	if !hasError(run.ErrorMessages, UnknownStatusError) || hasError(run.ErrorMessages, SuspendGuardError) {
		t.Errorf("errors = %v, want only the unknown-status error", run.ErrorMessages)
	}
}

// TestBadEndDate_RecordsError (issue #9): an end date Wix sent that didn't
// parse reads as open-ended, so the CANCELED order still entitles its buyer,
// but the pass records an error naming it instead of passing it over.
func TestBadEndDate_RecordsError(t *testing.T) {
	w, st := guardFixture(t, 3, 0)
	w.Orders[0].Status = domain.StatusCanceled
	w.Orders[0].BadEndDate = "next tuesday"
	dir := newFakeDir()
	eng := newGuardEngine(w, dir, &fakeDoor{}, st)

	sum, err := eng.ReconcileOnce(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 0 || sum.WithheldSuspensions != 0 {
		t.Errorf("suspended=%d withheld=%d, want 0/0", sum.Suspended, sum.WithheldSuspensions)
	}
	run, _ := latestRun(t, st)
	if !hasError(run.ErrorMessages, BadEndDateError) ||
		!strings.Contains(strings.Join(run.ErrorMessages, "\n"), `o-old0:"next tuesday"`) {
		t.Errorf("errors = %v, want a bad end date error naming o-old0", run.ErrorMessages)
	}
}
