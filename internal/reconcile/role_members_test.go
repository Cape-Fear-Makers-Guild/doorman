// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/unifi"
)

// Role fixtures: "Wired Wizards Mentor" and "Intern" carry the base policy
// (so they're roles); "Book club" doesn't (display only). Intern is the one
// role listed in GoogleRoles.
const (
	gMentor = "g-mentor"
	gIntern = "g-intern"
	gClub   = "g-club"
)

func roleGroups(mentors, interns, club []string) []fakeGroup {
	return []fakeGroup{
		{UserGroup: unifi.UserGroup{ID: gMentor, Name: "Wired Wizards Mentor"}, UserIDs: mentors, PolicyIDs: []string{"policy-base"}},
		{UserGroup: unifi.UserGroup{ID: gIntern, Name: "Intern"}, UserIDs: interns, PolicyIDs: []string{"other-policy", "policy-base"}},
		{UserGroup: unifi.UserGroup{ID: gClub, Name: "Book club"}, UserIDs: club, PolicyIDs: []string{"other-policy"}},
	}
}

func newRoleEngine(w WixClient, d Directory, m Mailer, door DoorAccess, st store.Store) *Engine {
	seedBystander(st)
	return New(w, d, m, door, st, discardLogger(), Options{
		WorkspaceDomain:    "cfmakers.com",
		BaseAccessPolicyID: "policy-base",
		GoogleRoles:        []string{"intern"}, // case-insensitive match
		Now:                func() time.Time { return time.Date(2026, 6, 4, 0, 0, 0, 0, time.UTC) },
	})
}

// someOrders keeps the suspend guard's "Wix returned no orders" check from
// withholding every suspension in tests that aren't about Wix at all. The
// order has ended, so it provisions no one.
func someOrders() *fakeWix {
	return &fakeWix{Orders: []domain.Order{{ID: "o1", Status: domain.StatusEnded, BuyerMemberID: "wix-other", PlanName: "Maker"}}}
}

func memberByUnifi(t *testing.T, st store.Store, uid string) *domain.Member {
	t.Helper()
	all, err := st.ListAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if m.UnifiUserID == uid {
			return m
		}
	}
	return nil
}

func planTypes(t *testing.T, st store.Store) []string {
	t.Helper()
	runs, err := st.ListReconcileRuns(context.Background(), 1)
	if err != nil || len(runs) == 0 {
		t.Fatalf("no run recorded: %v", err)
	}
	actions, err := st.ListPlanActions(context.Background(), runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, a := range actions {
		out = append(out, a.Type)
	}
	return out
}

// TestRoles_ProvisionsRoleMembers: a door user in a role with no row gets a
// role member linked to it; a mentor gets door access only, an intern also a
// Google account and the welcome email; someone only in a group without the
// base policy gets nothing.
func TestRoles_ProvisionsRoleMembers(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	dir, mail := newFakeDir(), &fakeMail{}
	door := &fakeDoor{
		Users: []unifi.User{
			{ID: "u-mason", FirstName: "Mason", LastName: "Wahlers", Email: "mason@gmail.com", Status: unifi.StatusActive, PINCode: []byte(`{"token":"x"}`)},
			{ID: "u-ivy", FirstName: "Ivy", LastName: "Intern", Email: "ivy@gmail.com", Status: unifi.StatusActive},
			{ID: "u-reader", FirstName: "Rea", LastName: "Der", Email: "rea@gmail.com", Status: unifi.StatusActive},
		},
		Groups: roleGroups([]string{"u-mason"}, []string{"u-ivy"}, []string{"u-reader"}),
	}
	eng := newRoleEngine(someOrders(), dir, mail, door, st)

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}

	mason := memberByUnifi(t, st, "u-mason")
	if mason == nil || mason.ManagedBy != domain.ManagedByUnifi || mason.Status != domain.StatusMemberActive ||
		mason.PersonalEmail != "mason@gmail.com" || mason.FirstName != "Mason" {
		t.Fatalf("mason = %+v, want an active role member linked to u-mason", mason)
	}
	if mason.GoogleEmail != "" {
		t.Errorf("mentor got a Google account %q; mentors are door-only", mason.GoogleEmail)
	}
	ivy := memberByUnifi(t, st, "u-ivy")
	if ivy == nil || ivy.GoogleEmail != "iintern@cfmakers.com" || !ivy.GoogleFromRole || !ivy.WelcomeSent {
		t.Fatalf("ivy = %+v, want a Google account held by the Intern role, welcomed", ivy)
	}
	if !slices.Equal(mail.Sent, []string{"ivy@gmail.com"}) {
		t.Errorf("welcome emails = %v, want only ivy's", mail.Sent)
	}
	if memberByUnifi(t, st, "u-reader") != nil {
		t.Error("a group without the base policy isn't a role, but its member got a row")
	}
	if len(door.Created) != 0 {
		t.Errorf("created door users %v; role members always link the existing one", door.Created)
	}

	// Second pass: nothing new to do.
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if got := planTypes(t, st); len(got) != 0 {
		t.Errorf("second pass planned %v, want nothing", got)
	}
	statuses, _ := st.ListMemberStatus(ctx)
	if got := statuses[mason.ID]; len(got.Problems) != 0 || !got.WixEntitled || !got.UnifiHasPolicy || got.UnifiRole != "Wired Wizards Mentor" {
		t.Errorf("mason status = %+v; want entitled, policy via the group, no problems", got)
	}
}

// TestRoles_LeavingRoleSuspends: a role member in no role any more is
// suspended across Google and UniFi; rejoining reactivates them.
func TestRoles_LeavingRoleSuspends(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	row := &domain.Member{UnifiUserID: "u-mason", GoogleEmail: "mwahlers@cfmakers.com", GoogleFromRole: true,
		FirstName: "Mason", ManagedBy: domain.ManagedByUnifi, Status: domain.StatusMemberActive, WelcomeSent: true}
	if err := st.Upsert(ctx, row); err != nil {
		t.Fatal(err)
	}
	dir := newFakeDir()
	door := &fakeDoor{
		Users:  []unifi.User{{ID: "u-mason", Status: unifi.StatusActive}},
		Groups: roleGroups(nil, nil, []string{"u-mason"}), // only in the non-role group
	}
	eng := newRoleEngine(someOrders(), dir, &fakeMail{}, door, st)

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetByID(ctx, row.ID); got.Status != domain.StatusMemberSuspended {
		t.Fatalf("status = %q, want suspended after leaving every role", got.Status)
	}
	if !slices.Equal(door.Deactivated, []string{"u-mason"}) || !slices.Equal(dir.Suspended, []string{"mwahlers@cfmakers.com"}) {
		t.Errorf("deactivated %v, suspended %v; want door user and Google account", door.Deactivated, dir.Suspended)
	}

	door.Groups = roleGroups([]string{"u-mason"}, nil, nil)
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetByID(ctx, row.ID); got.Status != domain.StatusMemberActive {
		t.Fatalf("status = %q, want active again after rejoining a role", got.Status)
	}
	if !slices.Equal(door.Reactivated, []string{"u-mason"}) || !slices.Equal(dir.Reactivated, []string{"mwahlers@cfmakers.com"}) {
		t.Errorf("reactivated door %v, google %v", door.Reactivated, dir.Reactivated)
	}
}

// TestReconcile_SourceReadFailureAborts: if the Wix orders, the door users or
// the role groups can't be read, the pass aborts. Nobody is suspended or
// created, no plan is recorded (so the last one stands), and the run is saved
// as failed with one error saying why (issue #8). Before, an unreachable
// controller made every role member a planned suspension.
func TestReconcile_SourceReadFailureAborts(t *testing.T) {
	down := &unifi.APIError{Op: "List", Status: 403} // non-transient: no retry backoff
	for _, tc := range []struct {
		name string
		wix  WixClient // nil: a working Wix
		door func(*fakeDoor)
		want string
	}{
		{"wix", &failingWix{}, func(*fakeDoor) {}, "wix read failed: "},
		{"groups", nil, func(d *fakeDoor) { d.GroupsErr = down }, "unifi read failed: list unifi user groups failed"},
		{"users", nil, func(d *fakeDoor) { d.ListErr = down }, "unifi read failed: list unifi users failed"},
	} {
		for _, apply := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/apply=%v", tc.name, apply), func(t *testing.T) {
				ctx := context.Background()
				st := store.NewMemory()
				row := &domain.Member{UnifiUserID: "u-mason", FirstName: "Mason", ManagedBy: domain.ManagedByUnifi,
					Status: domain.StatusMemberActive, WelcomeSent: true}
				if err := st.Upsert(ctx, row); err != nil {
					t.Fatal(err)
				}
				door := &fakeDoor{
					Users:  []unifi.User{{ID: "u-mason", Status: unifi.StatusActive}, {ID: "u-new", Status: unifi.StatusActive}},
					Groups: roleGroups([]string{"u-mason", "u-new"}, nil, nil),
				}
				tc.door(door)
				w := tc.wix
				if w == nil {
					w = someOrders()
				}
				eng := newRoleEngine(w, newFakeDir(), &fakeMail{}, door, st)

				if _, err := eng.ReconcileOnce(ctx, apply); err == nil {
					t.Fatal("pass succeeded despite a failed read")
				}
				if got, _ := st.GetByID(ctx, row.ID); got.Status != domain.StatusMemberActive || len(door.Deactivated) != 0 {
					t.Errorf("status = %q, deactivated %v; want no suspension", got.Status, door.Deactivated)
				}
				if memberByUnifi(t, st, "u-new") != nil {
					t.Error("created a role member while UniFi was unreadable")
				}
				runs, err := st.ListReconcileRuns(ctx, 1)
				if err != nil || len(runs) != 1 {
					t.Fatalf("runs = %v, %v; want the failed pass recorded", runs, err)
				}
				if run := runs[0]; !run.Failed || run.Errors != 1 || len(run.ErrorMessages) != 1 || !strings.HasPrefix(run.ErrorMessages[0], tc.want) {
					t.Errorf("run = failed %v, %d errors %q; want a failed run with one error starting %q", run.Failed, run.Errors, run.ErrorMessages, tc.want)
				}
				if run := runs[0]; run.DryRun != !apply {
					t.Errorf("run.DryRun = %v, want %v", run.DryRun, !apply)
				}
				if plan, _ := st.ListPlanActions(ctx, runs[0].ID); len(plan) != 0 {
					t.Errorf("plan = %v, want none for an aborted pass", plan)
				}
			})
		}
	}
}

// TestRoles_ConvertsManualMembers: a manual member in a role becomes a role
// member. Its Google account counts as held by the role only if one of its
// roles gets Google, so a mentor's pre-existing account is never suspended.
func TestRoles_ConvertsManualMembers(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	mentor := &domain.Member{UnifiUserID: "u-sam", GoogleEmail: "svarga@cfmakers.com", FirstName: "Sammy",
		ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive, WelcomeSent: true}
	intern := &domain.Member{UnifiUserID: "u-theo", GoogleEmail: "tbaker@cfmakers.com", FirstName: "Theo",
		ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive, WelcomeSent: true}
	plain := &domain.Member{UnifiUserID: "u-pat", FirstName: "Pat",
		ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive, WelcomeSent: true}
	for _, m := range []*domain.Member{mentor, intern, plain} {
		if err := st.Upsert(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	dir := newFakeDir()
	door := &fakeDoor{
		Users: []unifi.User{
			{ID: "u-sam", Status: unifi.StatusActive}, {ID: "u-theo", Status: unifi.StatusActive}, {ID: "u-pat", Status: unifi.StatusActive},
		},
		Groups: roleGroups([]string{"u-sam"}, []string{"u-theo"}, nil),
	}
	eng := newRoleEngine(someOrders(), dir, &fakeMail{}, door, st)

	for range 2 { // second pass: the converted rows take part in the cascade
		if _, err := eng.ReconcileOnce(ctx, true); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		m          *domain.Member
		managedBy  string
		fromRole   bool
		descriptor string
	}{
		{mentor, domain.ManagedByUnifi, false, "mentor"},
		{intern, domain.ManagedByUnifi, true, "intern"},
		{plain, domain.ManagedByManual, false, "manual member in no role"},
	} {
		got, _ := st.GetByID(ctx, c.m.ID)
		if got.ManagedBy != c.managedBy || got.GoogleFromRole != c.fromRole || got.Status != domain.StatusMemberActive {
			t.Errorf("%s = managed_by %q, google_from_role %v, status %q; want %q, %v, active",
				c.descriptor, got.ManagedBy, got.GoogleFromRole, got.Status, c.managedBy, c.fromRole)
		}
	}
	if len(dir.Suspended) != 0 || len(dir.Created) != 0 {
		t.Errorf("google suspended %v, created %v; conversion leaves accounts as they are", dir.Suspended, dir.Created)
	}
}

// TestRoles_GoogleFollowsGoogleRoles: dropping from Intern to Mentor-only
// suspends the Google account the Intern role was holding open but keeps
// door access; going back to Intern reactivates it; a mentor who becomes an
// intern with no account gets one.
func TestRoles_GoogleFollowsGoogleRoles(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	ivy := &domain.Member{UnifiUserID: "u-ivy", GoogleEmail: "iintern@cfmakers.com", GoogleFromRole: true, FirstName: "Ivy",
		LastName: "Intern", PersonalEmail: "ivy@gmail.com", ManagedBy: domain.ManagedByUnifi, Status: domain.StatusMemberActive, WelcomeSent: true}
	mo := &domain.Member{UnifiUserID: "u-mo", FirstName: "Mo", LastName: "Mentor", PersonalEmail: "mo@gmail.com",
		ManagedBy: domain.ManagedByUnifi, Status: domain.StatusMemberActive, WelcomeSent: true}
	for _, m := range []*domain.Member{ivy, mo} {
		if err := st.Upsert(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	dir, mail := newFakeDir(), &fakeMail{}
	door := &fakeDoor{
		Users:  []unifi.User{{ID: "u-ivy", Status: unifi.StatusActive}, {ID: "u-mo", Status: unifi.StatusActive}},
		Groups: roleGroups([]string{"u-ivy"}, []string{"u-mo"}, nil), // Ivy → mentor; Mo → intern
	}
	eng := newRoleEngine(someOrders(), dir, mail, door, st)

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	gotIvy, _ := st.GetByID(ctx, ivy.ID)
	if gotIvy.Status != domain.StatusMemberActive || gotIvy.GoogleFromRole || !slices.Equal(dir.Suspended, []string{"iintern@cfmakers.com"}) {
		t.Errorf("ivy = status %q google_from_role %v, google suspended %v; want active, false, her account",
			gotIvy.Status, gotIvy.GoogleFromRole, dir.Suspended)
	}
	if len(door.Deactivated) != 0 {
		t.Errorf("deactivated door users %v; a Google-only change keeps door access", door.Deactivated)
	}
	gotMo, _ := st.GetByID(ctx, mo.ID)
	if gotMo.GoogleEmail != "mmentor@cfmakers.com" || !gotMo.GoogleFromRole || !slices.Equal(mail.Sent, []string{"mo@gmail.com"}) {
		t.Errorf("mo = google %q from_role %v, welcomes %v; want a new account and welcome", gotMo.GoogleEmail, gotMo.GoogleFromRole, mail.Sent)
	}

	door.Groups = roleGroups(nil, []string{"u-ivy", "u-mo"}, nil) // Ivy back to intern
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	gotIvy, _ = st.GetByID(ctx, ivy.ID)
	if !gotIvy.GoogleFromRole || !slices.Equal(dir.Reactivated, []string{"iintern@cfmakers.com"}) {
		t.Errorf("ivy google_from_role %v, google reactivated %v; want her account back", gotIvy.GoogleFromRole, dir.Reactivated)
	}
}

// TestRoles_LapsedWixMemberInRoleStaysEntitled: a role entitles a Wix member
// whose subscription has lapsed, so they aren't suspended.
func TestRoles_LapsedWixMemberInRoleStaysEntitled(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	row := &domain.Member{WixMemberID: "wix-1", GoogleEmail: "jsmith@cfmakers.com", UnifiUserID: "u-jane", FirstName: "Jane",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive, WelcomeSent: true}
	if err := st.Upsert(ctx, row); err != nil {
		t.Fatal(err)
	}
	w := someOrders()
	w.Orders = append(w.Orders, domain.Order{ID: "o2", Status: domain.StatusEnded, BuyerMemberID: "wix-1", PlanName: "Maker"})
	door := &fakeDoor{
		Users:  []unifi.User{{ID: "u-jane", Status: unifi.StatusActive}},
		Groups: roleGroups([]string{"u-jane"}, nil, nil),
	}
	eng := newRoleEngine(w, newFakeDir(), &fakeMail{}, door, st)

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetByID(ctx, row.ID); got.Status != domain.StatusMemberActive || got.ManagedBy != domain.ManagedByWix {
		t.Errorf("jane = %q/%q; want still active and Wix-managed", got.Status, got.ManagedBy)
	}
	if len(door.Deactivated) != 0 {
		t.Errorf("deactivated %v; the role entitles her", door.Deactivated)
	}
}

// TestRoles_MatchingEmailIsNotDuplicated: a role door user whose email
// belongs to an existing, unlinked member doesn't get a second row.
func TestRoles_MatchingEmailIsNotDuplicated(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	row := &domain.Member{PersonalEmail: "Mare@Example.com", FirstName: "Mare", ManagedBy: domain.ManagedByManual,
		Status: domain.StatusMemberActive, WelcomeSent: true}
	if err := st.Upsert(ctx, row); err != nil {
		t.Fatal(err)
	}
	door := &fakeDoor{
		Users:  []unifi.User{{ID: "u-mare", FirstName: "Mare", Email: "mare@example.com", Status: unifi.StatusActive}},
		Groups: roleGroups([]string{"u-mare"}, nil, nil),
	}
	eng := newRoleEngine(someOrders(), newFakeDir(), &fakeMail{}, door, st)

	if _, err := eng.ReconcileOnce(ctx, false); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(planTypes(t, st), domain.ActionProvisionRole) {
		t.Error("planned a new role member for a door user an existing member matches by email")
	}
}

// TestRoles_RoleOnlyCount: the run's RoleOnly counts everyone a role alone
// entitles (a role member, a manual row in a role, a lapsed Wix member in a
// role, a door user in a role with no row yet) but not a paying member who is
// also in a role, since the Wix-entitled count already has them.
func TestRoles_RoleOnlyCount(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	for _, m := range []*domain.Member{
		{WixMemberID: "wix-paid", GoogleEmail: "ppaid@cfmakers.com", UnifiUserID: "u-paid", FirstName: "Paid",
			ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive, WelcomeSent: true},
		{WixMemberID: "wix-lapsed", GoogleEmail: "llapsed@cfmakers.com", UnifiUserID: "u-lapsed", FirstName: "Lapsed",
			ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive, WelcomeSent: true},
		{UnifiUserID: "u-role", FirstName: "Role", ManagedBy: domain.ManagedByUnifi, Status: domain.StatusMemberActive, WelcomeSent: true},
		{UnifiUserID: "u-manual", FirstName: "Manual", ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive, WelcomeSent: true},
	} {
		if err := st.Upsert(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	w := someOrders()
	w.Orders = append(w.Orders,
		domain.Order{ID: "o-paid", Status: domain.StatusActive, BuyerMemberID: "wix-paid", PlanName: "Maker"},
		domain.Order{ID: "o-lapsed", Status: domain.StatusEnded, BuyerMemberID: "wix-lapsed", PlanName: "Maker"})
	var users []unifi.User
	for _, id := range []string{"u-paid", "u-lapsed", "u-role", "u-manual", "u-new"} {
		users = append(users, unifi.User{ID: id, FirstName: id, Email: id + "@example.invalid", Status: unifi.StatusActive})
	}
	door := &fakeDoor{Users: users, Groups: roleGroups([]string{"u-paid", "u-lapsed", "u-role", "u-manual", "u-new"}, nil, nil)}
	eng := newRoleEngine(w, newFakeDir(), &fakeMail{}, door, st)

	sum, err := eng.ReconcileOnce(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if sum.RoleOnly != 4 || sum.Entitled != 1 {
		t.Errorf("role only = %d, entitled = %d; want 4 and 1", sum.RoleOnly, sum.Entitled)
	}
	runs, err := st.ListReconcileRuns(ctx, 1)
	if err != nil || len(runs) == 0 {
		t.Fatalf("no run recorded: %v", err)
	}
	if runs[0].RoleOnly != 4 {
		t.Errorf("recorded role only = %d, want 4", runs[0].RoleOnly)
	}
}
