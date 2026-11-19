// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"slices"
	"strings"
	"testing"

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
		orders: []domain.Order{
			{ID: "o-new", Status: domain.StatusActive, BuyerMemberID: "wix-new", PlanName: "Maker"},
			{ID: "o-back", Status: domain.StatusActive, BuyerMemberID: "wix-back", PlanName: "Maker"},
			{ID: "o-pending", Status: domain.StatusActive, BuyerMemberID: "wix-pending", PlanName: "Maker"},
		},
		members: map[string]wix.Member{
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

// A withheld suspension and a failed provision are planned but not applied,
// so neither gets a row.
func TestAudit_WithheldAndFailedActionsWriteNothing(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	seedActiveWix(t, st, 40)
	// 40 active, 1 entitled: 39 planned suspensions trip the guard. A new
	// member's Google create fails.
	w := &fakeWix{
		orders: []domain.Order{
			{Status: domain.StatusActive, BuyerMemberID: "wix-0"},
			{ID: "o-new", Status: domain.StatusActive, BuyerMemberID: "wix-new", PlanName: "Maker"},
		},
		members: map[string]wix.Member{"wix-new": {ID: "wix-new", FirstName: "Jane", LastName: "Smith"}},
	}
	dir := newFakeDir()
	dir.createErr = &googleapi.Error{Code: 400, Message: "Invalid Input"} // permanent: no retries
	eng := newTestEngine(w, dir, &fakeMail{}, &fakeDoor{}, st)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Suspended != 0 || sum.Provisioned != 0 {
		t.Fatalf("fixture applied something: %+v", sum)
	}
	if rows := auditRows(t, st); len(rows) != 0 {
		t.Errorf("withheld/failed actions wrote audit rows: %+v", rows)
	}
}

// A role member has no id until its row is stored; the row names it.
func TestAudit_RoleProvisionTargetsNewMember(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	door := &fakeDoor{
		unifiUsers: []unifi.User{
			{ID: "u-mason", FirstName: "Mason", LastName: "Wahlers", Email: "mason@gmail.com", Status: unifi.StatusActive},
			{ID: "u-ivy", FirstName: "Ivy", LastName: "Intern", Email: "ivy@gmail.com", Status: unifi.StatusActive},
		},
		groups: roleGroups([]string{"u-mason"}, []string{"u-ivy"}, nil),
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
