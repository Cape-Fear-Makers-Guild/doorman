// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/unifi"
)

func TestMatchAdoptable(t *testing.T) {
	me := &domain.Member{ID: "me", PersonalEmail: " Jane@Personal.com "}
	other := &domain.Member{ID: "other", FirstName: "Janet", UnifiUserID: "u-taken"}
	rows := []*domain.Member{me, other}
	for _, tc := range []struct {
		name      string
		row       *domain.Member
		users     []unifi.User
		wantID    string
		wantOwner string
		wantAmbig int
	}{
		{"one free match, case and spaces ignored", me, []unifi.User{{ID: "u1", Email: "jane@personal.com "}}, "u1", "", 0},
		{"no match", me, []unifi.User{{ID: "u1", Email: "someone@else.com"}}, "", "", 0},
		{"only match is claimed", me, []unifi.User{{ID: "u-taken", Email: "jane@personal.com"}}, "", "other", 0},
		{"claimed plus one free: adopt the free one", me, []unifi.User{
			{ID: "u-taken", Email: "jane@personal.com"}, {ID: "u2", Email: "jane@personal.com"}}, "u2", "", 0},
		{"two free: ambiguous", me, []unifi.User{
			{ID: "u1", Email: "jane@personal.com"}, {ID: "u2", Email: "JANE@personal.com"}}, "", "", 2},
		{"no personal email never matches", &domain.Member{ID: "x"}, []unifi.User{{ID: "u1", Email: ""}}, "", "", 0},
	} {
		m := matchAdoptable(tc.row, tc.users, rows)
		if got := map[bool]string{true: m.User.ID}[m.Found]; got != tc.wantID {
			t.Errorf("%s: adopted %q, want %q", tc.name, got, tc.wantID)
		}
		owner := ""
		if m.Owner != nil {
			owner = m.Owner.ID
		}
		if owner != tc.wantOwner || m.Ambiguous != tc.wantAmbig {
			t.Errorf("%s: owner=%q ambiguous=%d, want %q and %d", tc.name, owner, m.Ambiguous, tc.wantOwner, tc.wantAmbig)
		}
	}
}

// Two unlinked users with the member's email: neither is adopted and no third
// is created.
func TestCompleteUnifi_AmbiguousCreatesAndAdoptsNothing(t *testing.T) {
	ctx := context.Background()
	door := &fakeDoor{unifiUsers: []unifi.User{
		{ID: "u1", Email: "jane@personal.com"}, {ID: "u2", Email: "jane@personal.com"}}}
	st := store.NewMemory()
	m := staleRow(t, st, "", domain.StatusMemberActive)
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, door, st)

	sum := &Summary{}
	if eng.completeUnifi(ctx, m, sum) {
		t.Fatal("completeUnifi linked a user despite two candidates")
	}
	if sum.Errors != 1 || len(door.created) != 0 || len(door.reactivated)+len(door.ensured) != 0 {
		t.Errorf("errors=%d created=%v reactivated=%v ensured=%v; want one error and no UniFi changes",
			sum.Errors, door.created, door.reactivated, door.ensured)
	}
}

// The 409 fallback applies the same ambiguity rule.
func TestCompleteUnifi_ConflictAmbiguousLinksNothing(t *testing.T) {
	ctx := context.Background()
	door := &fakeDoor{createErr: conflict409, usersAfterConflict: []unifi.User{
		{ID: "u1", Email: "jane@personal.com"}, {ID: "u2", Email: "jane@personal.com"}}}
	st := store.NewMemory()
	m := staleRow(t, st, "", domain.StatusMemberActive)
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, door, st)

	if eng.completeUnifi(ctx, m, &Summary{}) {
		t.Fatal("completeUnifi linked a user despite two candidates")
	}
	if row, _ := st.GetByID(ctx, m.ID); row.UnifiUserID != "" {
		t.Errorf("stored unifi id = %q, want none", row.UnifiUserID)
	}
}

// planReasons runs a read-only pass and returns the plan reason for each
// action type.
func planReasons(t *testing.T, door *fakeDoor, rows ...*domain.Member) map[string]string {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemory()
	var orders []domain.Order
	for _, r := range rows {
		if err := st.Upsert(ctx, r); err != nil {
			t.Fatal(err)
		}
		orders = append(orders, domain.Order{Status: domain.StatusActive, BuyerMemberID: r.WixMemberID})
	}
	eng := newTestEngine(&fakeWix{orders: orders}, newFakeDir(), &fakeMail{}, door, st)
	if _, err := eng.ReconcileOnce(ctx, false); err != nil {
		t.Fatal(err)
	}
	runs, _ := st.ListReconcileRuns(ctx, 1)
	actions, err := st.ListPlanActions(ctx, runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, a := range actions {
		out[a.Type] = a.Reason
	}
	return out
}

func callum(status string) *domain.Member {
	return &domain.Member{WixMemberID: "wix-c", GoogleEmail: "cbranwell@cfmakers.com", FirstName: "Callum",
		LastName: "Branwell", PersonalEmail: "dougbranwell@example.com", ManagedBy: domain.ManagedByWix,
		Status: status, WelcomeSent: true}
}

// The plan says whether the pass will adopt an existing door user or create
// one, instead of always "create".
func TestPlan_SaysAdoptOrCreate(t *testing.T) {
	migrated := unifi.User{ID: "u-new", FirstName: "Callum", LastName: "Branwell", Email: "dougbranwell@example.com",
		Status: unifi.StatusDeactivated}
	for _, tc := range []struct {
		name   string
		door   *fakeDoor
		status string
		action string
		want   string
	}{
		{"active, adopt", &fakeDoor{unifiUsers: []unifi.User{migrated}}, domain.StatusMemberActive, domain.ActionCompleteUnifi,
			"will adopt existing UniFi user Callum Branwell (dougbranwell@example.com, deactivated, will reactivate)"},
		{"active, create", &fakeDoor{}, domain.StatusMemberActive, domain.ActionCompleteUnifi, "will create a new UniFi user"},
		{"active, ambiguous", &fakeDoor{unifiUsers: []unifi.User{migrated, {ID: "u-dup", Email: "dougbranwell@example.com"}}},
			domain.StatusMemberActive, domain.ActionCompleteUnifi, "WITHHELD: 2 unlinked UniFi users have dougbranwell@example.com"},
		{"active, list failed", &fakeDoor{listErr: errors.New("down")}, domain.StatusMemberActive, domain.ActionCompleteUnifi,
			"couldn't list UniFi users"},
		{"reactivate, adopt", &fakeDoor{unifiUsers: []unifi.User{migrated}}, domain.StatusMemberSuspended, domain.ActionReactivate,
			"no UniFi door user, will adopt existing UniFi user Callum Branwell"},
	} {
		got := planReasons(t, tc.door, callum(tc.status))[tc.action]
		if !strings.Contains(got, tc.want) {
			t.Errorf("%s: %s reason = %q, want it to contain %q", tc.name, tc.action, got, tc.want)
		}
	}
}

// The plan names the member who already has the user with this email.
func TestPlan_NamesOwnerOfMatchingUser(t *testing.T) {
	doug := &domain.Member{WixMemberID: "wix-d", FirstName: "Doug", LastName: "Branwell", UnifiUserID: "u-doug",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive, WelcomeSent: true}
	door := &fakeDoor{unifiUsers: []unifi.User{{ID: "u-doug", Email: "dougbranwell@example.com", Status: unifi.StatusActive}}}
	got := planReasons(t, door, doug, callum(domain.StatusMemberActive))[domain.ActionCompleteUnifi]
	if !strings.Contains(got, "belongs to Doug Branwell") {
		t.Errorf("reason = %q, want it to name Doug Branwell", got)
	}
}

// adoptPass seeds an entitled sponsor (Callum) plus rows, runs one applied
// pass against door, and returns the store and the pass's plan by type.
func adoptPass(t *testing.T, door *fakeDoor, sponsorEntitled bool, rows ...*domain.Member) (store.Store, map[string][]domain.PlannedAction) {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemory()
	sp := callum(domain.StatusMemberActive)
	sp.UnifiUserID = "u-callum"
	if err := st.Upsert(ctx, sp); err != nil {
		t.Fatal(err)
	}
	door.unifiUsers = append(door.unifiUsers, unifi.User{ID: "u-callum", Email: sp.PersonalEmail,
		Status: unifi.StatusActive, AccessPolicyIDs: []string{"policy-base"}})
	for _, r := range rows {
		if r.ManagedBy == domain.ManagedByFamily {
			r.SponsorID = sp.ID
		}
		if err := st.Upsert(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	var orders []domain.Order
	if sponsorEntitled {
		orders = []domain.Order{{Status: domain.StatusActive, BuyerMemberID: sp.WixMemberID}}
	}
	eng := newTestEngine(&fakeWix{orders: orders}, newFakeDir(), &fakeMail{}, door, st)
	eng.opt.MaxSuspendPerPass = 10 // let the unentitled case suspend
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	runs, _ := st.ListReconcileRuns(ctx, 1)
	actions, err := st.ListPlanActions(ctx, runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]domain.PlannedAction{}
	for _, a := range actions {
		out[a.Type] = append(out[a.Type], a)
	}
	return st, out
}

func corbin() *domain.Member {
	return &domain.Member{GoogleEmail: "cpell@cfmakers.com", FirstName: "Corbin", LastName: "Pell",
		PersonalEmail: "corbinpell@example.com", ManagedBy: domain.ManagedByFamily, Status: domain.StatusMemberActive}
}

func rocco() *domain.Member {
	return &domain.Member{GoogleEmail: "rquint@cfmakers.com", FirstName: "Rocco", LastName: "Quint",
		PersonalEmail: "roccoquint@example.com", ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive}
}

// An active family dependent or manual member with no door user is linked to
// the unlinked UniFi user with their personal email, which is reactivated and
// given the base policy if it lacks them. Nothing is created.
func TestReconcile_AdoptsDoorUserForDependentAndManual(t *testing.T) {
	ctx := context.Background()
	door := &fakeDoor{unifiUsers: []unifi.User{
		{ID: "u-corbin", FirstName: "Corbin", LastName: "Pell", Email: "CorbinPell@example.com", Status: unifi.StatusActive},
		{ID: "u-rocco", Email: "roccoquint@example.com", Status: unifi.StatusDeactivated,
			AccessPolicyIDs: []string{"policy-base"}},
	}}
	c, m := corbin(), rocco()
	st, plan := adoptPass(t, door, true, c, m)

	for _, tc := range []struct {
		row  *domain.Member
		want string
	}{{c, "u-corbin"}, {m, "u-rocco"}} {
		got, _ := st.GetByID(ctx, tc.row.ID)
		if got.UnifiUserID != tc.want {
			t.Errorf("%s: unifi id = %q, want %q", tc.row.FirstName, got.UnifiUserID, tc.want)
		}
	}
	if len(door.created) != 0 {
		t.Errorf("created %v, want no new door users", door.created)
	}
	if len(door.reactivated) != 1 || door.reactivated[0] != "u-rocco" {
		t.Errorf("reactivated %v, want [u-rocco]", door.reactivated)
	}
	// Corbin's user lacks the policy. (The fake's listing doesn't change, so
	// the pass's policy repair step may ask again; EnsurePolicy is idempotent.)
	if len(door.ensured) == 0 {
		t.Error("base policy not added to Corbin's adopted door user")
	}
	adopts := plan[domain.ActionAdoptUnifi]
	if len(adopts) != 2 {
		t.Fatalf("adopt actions = %+v, want two", adopts)
	}
	for _, a := range adopts {
		if !strings.Contains(a.Reason, "will adopt existing UniFi user") {
			t.Errorf("reason = %q", a.Reason)
		}
	}
	if _, ok := plan[domain.ActionCompleteUnifi]; ok {
		t.Error("planned complete_unifi for a non-own row")
	}
}

// With no matching door user, or one another member already has, nothing is
// planned or created: the row stays missing_unifi_account.
func TestReconcile_AdoptSkipsNoMatchAndClaimed(t *testing.T) {
	ctx := context.Background()
	other := &domain.Member{WixMemberID: "wix-o", FirstName: "Other", LastName: "Person", UnifiUserID: "u-taken",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberSuspended, WelcomeSent: true}
	door := &fakeDoor{unifiUsers: []unifi.User{{ID: "u-taken", Email: "roccoquint@example.com", Status: unifi.StatusDeactivated}}}
	c, m := corbin(), rocco()
	st, plan := adoptPass(t, door, true, other, c, m)

	for _, r := range []*domain.Member{c, m} {
		if got, _ := st.GetByID(ctx, r.ID); got.UnifiUserID != "" {
			t.Errorf("%s linked to %q, want none", r.FirstName, got.UnifiUserID)
		}
	}
	if _, ok := plan[domain.ActionAdoptUnifi]; ok || len(door.created) != 0 || len(door.reactivated) != 0 {
		t.Errorf("plan=%v created=%v reactivated=%v; want no adopt and no UniFi changes", plan, door.created, door.reactivated)
	}
}

// A dependent whose sponsor lapsed is being suspended, not given door access.
func TestReconcile_AdoptSkipsUnentitledDependent(t *testing.T) {
	ctx := context.Background()
	door := &fakeDoor{unifiUsers: []unifi.User{{ID: "u-corbin", Email: "corbinpell@example.com", Status: unifi.StatusActive}}}
	c := corbin()
	st, plan := adoptPass(t, door, false, c)
	if got, _ := st.GetByID(ctx, c.ID); got.UnifiUserID != "" {
		t.Errorf("unentitled dependent linked to %q", got.UnifiUserID)
	}
	if _, ok := plan[domain.ActionAdoptUnifi]; ok {
		t.Error("planned adopt_unifi for an unentitled dependent")
	}
}
