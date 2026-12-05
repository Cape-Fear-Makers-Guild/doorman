// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/unifi"
	"github.com/cfmakers/doorman/internal/wix"
	"google.golang.org/api/googleapi"
)

func auditRows(t *testing.T, st store.Store) []domain.AuditEntry {
	t.Helper()
	rows, err := st.ListAuditEntries(context.Background(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// auditByAction indexes rows by action code, failing on a duplicate: each
// applied action must produce exactly one row.
func auditByAction(t *testing.T, rows []domain.AuditEntry) map[string]domain.AuditEntry {
	t.Helper()
	out := make(map[string]domain.AuditEntry, len(rows))
	for _, r := range rows {
		if _, dup := out[r.Action]; dup {
			t.Errorf("more than one %q row: %+v", r.Action, rows)
		}
		out[r.Action] = r
	}
	return out
}

// auditFixture: one new entitled Wix member (provision), one active member
// who has lapsed (suspend), one suspended member who is entitled again
// (reactivate), and one active member whose welcome email never went out
// (resend welcome).
func auditFixture(t *testing.T) (*fakeWix, store.Store, map[string]string) {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemory()
	ids := map[string]string{}
	for _, m := range []*domain.Member{
		{WixMemberID: "wix-gone", GoogleEmail: "gone@cfmakers.com", UnifiUserID: "uid-gone", FirstName: "Gone", LastName: "Member",
			ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive, WelcomeSent: true},
		{WixMemberID: "wix-back", GoogleEmail: "back@cfmakers.com", UnifiUserID: "uid-back", FirstName: "Back", LastName: "Again",
			ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberSuspended, WelcomeSent: true},
		{WixMemberID: "wix-pending", GoogleEmail: "pending@cfmakers.com", GoogleUserID: "gid-pending", UnifiUserID: "uid-pending", PersonalEmail: "pending@personal.com",
			FirstName: "Pen", LastName: "Ding", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive},
	} {
		if err := st.Upsert(ctx, m); err != nil {
			t.Fatal(err)
		}
		ids[m.WixMemberID] = m.ID
	}
	w := &fakeWix{
		Orders: []domain.Order{
			{ID: "o-new", Status: domain.StatusActive, BuyerMemberID: "wix-new", PlanName: "Maker"},
			{ID: "o-back", Status: domain.StatusActive, BuyerMemberID: "wix-back", PlanName: "Maker"},
			{ID: "o-pending", Status: domain.StatusActive, BuyerMemberID: "wix-pending", PlanName: "Maker"},
		},
		Members: map[string]wix.Member{
			"wix-new": {ID: "wix-new", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@personal.com"},
		},
	}
	return w, st, ids
}

func TestAudit_AppliedPassRecordsEachAppliedAction(t *testing.T) {
	ctx := context.Background()
	w, st, ids := auditFixture(t)
	eng := newTestEngine(w, newFakeDir(), &fakeMail{}, &fakeDoor{}, st)

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	newRow, err := st.GetByWixID(ctx, "wix-new")
	if err != nil {
		t.Fatal(err)
	}

	rows := auditRows(t, st)
	got := auditByAction(t, rows)
	want := map[string]string{
		"member.provision":      newRow.ID,
		"member.deprovision":    ids["wix-gone"],
		"member.reactivate":     ids["wix-back"],
		"member.resend_welcome": ids["wix-pending"],
	}
	if len(rows) != len(want) {
		t.Errorf("got %d audit rows, want %d: %+v", len(rows), len(want), rows)
	}
	for action, target := range want {
		r, ok := got[action]
		if !ok {
			t.Errorf("no %q row", action)
			continue
		}
		if r.Actor != AuditActor || r.TargetID != target || r.At.IsZero() {
			t.Errorf("%s row = %+v, want actor %q, target %q, a time", action, r, AuditActor, target)
		}
	}
	if d := got["member.deprovision"].Detail; d != "Gone Member <gone@cfmakers.com>: no longer entitled; suspend" {
		t.Errorf("suspend detail = %q", d)
	}
	if d := got["member.provision"].Detail; !strings.HasPrefix(d, "Jane Smith <jane@personal.com>: entitled Wix member") {
		t.Errorf("provision detail = %q; want the resolved Wix name and the plan's reason", d)
	}

	// Nothing left to do: a second applied pass adds no rows.
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if n := len(auditRows(t, st)); n != len(rows) {
		t.Errorf("idle pass wrote %d new rows", n-len(rows))
	}
}

func TestAudit_ReadOnlyPassWritesNothing(t *testing.T) {
	w, st, _ := auditFixture(t)
	eng := newTestEngine(w, newFakeDir(), &fakeMail{}, &fakeDoor{}, st)

	if _, err := eng.ReconcileOnce(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if got := planTypes(t, st); len(got) == 0 {
		t.Fatal("read-only pass planned nothing; the fixture is broken")
	}
	if rows := auditRows(t, st); len(rows) != 0 {
		t.Errorf("read-only pass wrote audit rows: %+v", rows)
	}
}

// A failed provision gets one member.provision_failed row naming the error,
// and the tripped suspension guard one row for all it withheld, not one per
// member. A read-only pass over the same world writes nothing, and a second
// applied pass that fails the same way writes nothing new.
func TestAudit_FailedActionAndGuardTrip(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	seedActiveWix(t, st, 40)
	// 40 active, 1 entitled: 39 planned suspensions trip the guard. A new
	// member's Google create fails.
	w := &fakeWix{
		Orders: []domain.Order{
			{Status: domain.StatusActive, BuyerMemberID: "wix-0"},
			{ID: "o-new", Status: domain.StatusActive, BuyerMemberID: "wix-new", PlanName: "Maker"},
		},
		Members: map[string]wix.Member{"wix-new": {ID: "wix-new", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@personal.com"}},
	}
	dir := newFakeDir()
	dir.CreateErr = &googleapi.Error{Code: 400, Message: "Invalid Input"} // permanent: no retries
	eng := newTestEngine(w, dir, &fakeMail{}, &fakeDoor{}, st)

	if _, err := eng.ReconcileOnce(ctx, false); err != nil {
		t.Fatal(err)
	}
	if rows := auditRows(t, st); len(rows) != 0 {
		t.Fatalf("read-only pass wrote audit rows: %+v", rows)
	}
	if runs, _ := st.ListReconcileRuns(ctx, 1); len(runs) == 1 {
		actions, _ := st.ListPlanActions(ctx, runs[0].ID)
		for _, a := range actions {
			if a.Outcome != "" {
				t.Errorf("read-only pass saved an outcome: %+v", a)
			}
		}
	}

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 0 || sum.Provisioned != 0 {
		t.Fatalf("fixture applied something: %+v", sum)
	}
	rows := auditRows(t, st)
	got := auditByAction(t, rows)
	if len(rows) != 2 {
		t.Errorf("got %d rows, want a failure and a guard trip: %+v", len(rows), rows)
	}
	runs, _ := st.ListReconcileRuns(ctx, 1)
	saved, _ := st.ListPlanActions(ctx, runs[0].ID)
	outcomes := map[string]int{}
	for _, a := range saved {
		outcomes[a.Type+" "+a.Outcome]++
	}
	if outcomes["provision failed"] != 1 || outcomes["deprovision not_attempted"] != 39 {
		t.Errorf("saved outcomes = %v; want the provision failed and the 39 withheld suspensions not attempted", outcomes)
	}
	f := got["member.provision_failed"]
	if f.Actor != AuditActor || f.TargetID != "jane@personal.com" {
		t.Errorf("failure row = %+v, want actor %q and the new member's email as target", f, AuditActor)
	}
	if !strings.HasPrefix(f.Detail, "Jane Smith <jane@personal.com>: entitled Wix member") ||
		!strings.Contains(f.Detail, "failed: create google user failed") || !strings.Contains(f.Detail, "Invalid Input") {
		t.Errorf("failure detail = %q; want who, the plan's reason, the failed step, and the error", f.Detail)
	}
	g := got[AuditSuspensionsWithheld]
	if g.Actor != AuditActor || g.TargetID != "" || !strings.HasPrefix(g.Detail, "withheld 39: 39 suspensions planned") {
		t.Errorf("guard row = %+v", g)
	}

	// Still stuck: the next pass fails and trips the same way, quietly.
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if n := len(auditRows(t, st)); n != len(rows) {
		t.Errorf("repeat pass wrote %d new rows; a stuck failure is recorded once", n-len(rows))
	}
}

// A suspend that gets as far as Google and then fails at UniFi says so: the
// member is half suspended. Fixing UniFi lets the next pass finish it, with a
// row of its own.
func TestAudit_HalfDoneSuspendNamesWhatHappened(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	seedActiveWix(t, st, 30)
	gone := &domain.Member{WixMemberID: "wix-gone", GoogleEmail: "gone@cfmakers.com", UnifiUserID: "uid-gone",
		FirstName: "Gone", LastName: "Member", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive, WelcomeSent: true}
	if err := st.Upsert(ctx, gone); err != nil {
		t.Fatal(err)
	}
	orders := make([]domain.Order, 30)
	for i := range orders {
		orders[i] = domain.Order{Status: domain.StatusActive, BuyerMemberID: fmt.Sprintf("wix-%d", i)}
	}
	door := &fakeDoor{}
	door.Hook = func(op string) error {
		if op == "unifi.Deactivate" {
			return &unifi.APIError{Op: "Deactivate", Status: 400, Code: "CODE_PARAMS_INVALID", Body: "bad request"}
		}
		return nil
	}
	eng := newTestEngine(&fakeWix{Orders: orders}, newFakeDir(), &fakeMail{}, door, st)

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	rows := auditRows(t, st)
	if len(rows) != 1 || rows[0].Action != "member.deprovision_failed" || rows[0].TargetID != gone.ID {
		t.Fatalf("rows = %+v, want one member.deprovision_failed for %s", rows, gone.ID)
	}
	if d := rows[0].Detail; !strings.Contains(d, "deactivate unifi failed (already done: Google suspended)") {
		t.Errorf("detail = %q; want the failed step and that Google was already suspended", d)
	}

	// The saved plan says what happened to the suspend, for the Plan page.
	runs, _ := st.ListReconcileRuns(ctx, 1)
	actions, err := st.ListPlanActions(ctx, runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(actions) != 1 || actions[0].Outcome != domain.OutcomeFailed ||
		!strings.Contains(actions[0].Err, "deactivate unifi failed") {
		t.Errorf("saved plan = %+v; want the suspend saved as failed, with its error", actions)
	}

	door.Hook = nil
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	rows = auditRows(t, st)
	if len(rows) != 2 || rows[0].Action != "member.deprovision" {
		t.Errorf("after the fix, rows = %+v; want a member.deprovision row added", rows)
	}
	runs, _ = st.ListReconcileRuns(ctx, 1)
	actions, _ = st.ListPlanActions(ctx, runs[0].ID)
	if len(actions) != 1 || actions[0].Outcome != domain.OutcomeApplied || !actions[0].Done {
		t.Errorf("saved plan = %+v; want the suspend saved as applied", actions)
	}
}

// An action that goes through while a later step of it fails gets its
// ordinary row, which names the error.
func TestAudit_DoneWithErrorsSaysSo(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	seedBystander(st)
	back := &domain.Member{WixMemberID: "wix-back", GoogleEmail: "back@cfmakers.com", PersonalEmail: "back@personal.com",
		FirstName: "Back", LastName: "Again", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberSuspended, WelcomeSent: true}
	if err := st.Upsert(ctx, back); err != nil {
		t.Fatal(err)
	}
	w := &fakeWix{Orders: []domain.Order{{ID: "o-back", Status: domain.StatusActive, BuyerMemberID: "wix-back"}}}
	door := &fakeDoor{CreateErr: &unifi.APIError{Op: "CreateUser", Status: 400, Code: "CODE_PARAMS_INVALID", Body: "bad request"}}
	eng := newTestEngine(w, newFakeDir(), &fakeMail{}, door, st)

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	got := auditByAction(t, auditRows(t, st))
	r, ok := got["member.reactivate"]
	if !ok {
		t.Fatalf("no member.reactivate row: %+v", got)
	}
	if !strings.Contains(r.Detail, "(with errors: create unifi user failed") {
		t.Errorf("detail = %q; want the door-user failure noted", r.Detail)
	}
	if _, ok := got["member.reactivate_failed"]; ok {
		t.Error("a reactivation that went through also got a failure row")
	}
}

// A failure is recorded again only once it has cleared: a pass that planned
// the action but didn't attempt it doesn't clear it.
func TestAuditApplied_RecordsAFailureAgainAfterItClears(t *testing.T) {
	st := store.NewMemory()
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, &fakeDoor{}, st)
	failed := []domain.PlannedAction{{Type: domain.ActionDeprovision, MemberID: "m1", Reason: "r", Err: "boom"}}
	trip := guardTrips("", 0, "too many", 9, "", 0)
	ctx := context.Background()

	withheld := []domain.PlannedAction{{Type: domain.ActionDeprovision, MemberID: "m1", Reason: "r"}}

	eng.auditApplied(ctx, failed, nil, trip)   // recorded
	eng.auditApplied(ctx, failed, nil, trip)   // same again: not recorded
	eng.auditApplied(ctx, withheld, nil, trip) // not attempted: failure stands
	eng.auditApplied(ctx, failed, nil, nil)    // still not recorded; guard cleared
	eng.auditApplied(ctx, nil, nil, nil)       // no longer planned: cleared
	eng.auditApplied(ctx, failed, nil, trip)   // back: both recorded

	var fails, trips int
	for _, r := range auditRows(t, st) {
		switch r.Action {
		case "member.deprovision_failed":
			fails++
		case AuditSuspensionsWithheld:
			trips++
		default:
			t.Errorf("unexpected row %+v", r)
		}
	}
	if fails != 2 || trips != 2 {
		t.Errorf("got %d failure rows and %d guard rows, want 2 and 2", fails, trips)
	}
}

func TestTrimDetail(t *testing.T) {
	if got := trimDetail("short"); got != "short" {
		t.Errorf("trimDetail(short) = %q", got)
	}
	long := strings.Repeat("é", auditDetailMax) // 2 bytes each
	got := trimDetail(long)
	if len(got) > auditDetailMax || !strings.HasSuffix(got, "…") || !utf8.ValidString(got) {
		t.Errorf("trimDetail(long) = %d bytes, valid=%v; want at most %d, ending in …", len(got), utf8.ValidString(got), auditDetailMax)
	}
}

// A role member has no id until its row is stored; the row names it.
func TestAudit_RoleProvisionTargetsNewMember(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	door := &fakeDoor{
		Users: []unifi.User{
			{ID: "u-mason", FirstName: "Mason", LastName: "Wahlers", Email: "mason@gmail.com", Status: unifi.StatusActive},
			{ID: "u-ivy", FirstName: "Ivy", LastName: "Intern", Email: "ivy@gmail.com", Status: unifi.StatusActive},
		},
		Groups: roleGroups([]string{"u-mason"}, []string{"u-ivy"}, nil),
	}
	eng := newRoleEngine(someOrders(), newFakeDir(), &fakeMail{}, door, st)

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	var targets []string
	for _, r := range auditRows(t, st) {
		if r.Action != "member.provision_role" || r.Actor != AuditActor {
			t.Errorf("unexpected row %+v", r)
			continue
		}
		targets = append(targets, r.TargetID)
	}
	want := []string{memberByUnifi(t, st, "u-mason").ID, memberByUnifi(t, st, "u-ivy").ID}
	slices.Sort(targets)
	slices.Sort(want)
	if !slices.Equal(targets, want) {
		t.Errorf("provision_role targets = %v, want %v", targets, want)
	}
}

func TestAuditDetail(t *testing.T) {
	for _, tc := range []struct {
		a    domain.PlannedAction
		want string
	}{
		{domain.PlannedAction{Label: "Jo Doe", Email: "jo@x", Reason: "r"}, "Jo Doe <jo@x>: r"},
		{domain.PlannedAction{Label: "Jo Doe", Reason: "r"}, "Jo Doe: r"},
		{domain.PlannedAction{Email: "jo@x", Reason: "r"}, "<jo@x>: r"},
		{domain.PlannedAction{Reason: "r"}, "(unnamed): r"},
	} {
		if got := auditDetail(tc.a); got != tc.want {
			t.Errorf("auditDetail(%+v) = %q, want %q", tc.a, got, tc.want)
		}
	}
}
