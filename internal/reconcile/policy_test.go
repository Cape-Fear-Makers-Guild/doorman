// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/unifi"
	"github.com/cfmakers/doorman/internal/wix"
)

var errNoPolicy = &unifi.APIError{Op: "GetAccessPolicy", Status: 404, Code: "CODE_NOT_EXISTS", Body: "policy not found"}

// latestPlan returns the actions recorded by the most recent pass.
func latestPlan(t *testing.T, st store.Store) []domain.PlannedAction {
	t.Helper()
	runs, err := st.ListReconcileRuns(context.Background(), 1)
	if err != nil || len(runs) != 1 {
		t.Fatalf("ListReconcileRuns = %v, %v", runs, err)
	}
	plan, err := st.ListPlanActions(context.Background(), runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func findAction(plan []domain.PlannedAction, typ string) (domain.PlannedAction, bool) {
	for _, a := range plan {
		if a.Type == typ {
			return a, true
		}
	}
	return domain.PlannedAction{}, false
}

func TestValidateBasePolicy(t *testing.T) {
	short := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), 30*time.Millisecond)
	}
	tests := []struct {
		name        string
		policyID    string
		err         error
		wantInvalid bool
		wantErr     bool
		wantName    string
	}{
		{name: "ok returns name", policyID: "policy-base", wantName: "Members"},
		{name: "404 is invalid", policyID: "policy-base", err: errNoPolicy, wantInvalid: true, wantErr: true},
		{name: "200 with non-SUCCESS code is invalid", policyID: "policy-base",
			err: &unifi.APIError{Op: "GetAccessPolicy", Status: 200, Code: "CODE_NOT_EXISTS"}, wantInvalid: true, wantErr: true},
		{name: "401 is not invalid", policyID: "policy-base",
			err: &unifi.APIError{Op: "GetAccessPolicy", Status: 401}, wantErr: true},
		{name: "503 is not invalid", policyID: "policy-base",
			err: &unifi.APIError{Op: "GetAccessPolicy", Status: 503}, wantErr: true},
		{name: "transport error is not invalid", policyID: "policy-base", err: errors.New("connection refused"), wantErr: true},
		{name: "empty id is invalid", policyID: "", wantInvalid: true, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			door := &fakeDoor{PolicyErr: tc.err, PolicyName: "Members"}
			eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, door, store.NewMemory())
			eng.opt.BaseAccessPolicyID = tc.policyID
			ctx, cancel := short()
			defer cancel()
			name, err := eng.ValidateBasePolicy(ctx)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if got := errors.Is(err, ErrPolicyInvalid); got != tc.wantInvalid {
				t.Errorf("errors.Is(ErrPolicyInvalid) = %v, want %v (err %v)", got, tc.wantInvalid, err)
			}
			if name != tc.wantName {
				t.Errorf("name = %q, want %q", name, tc.wantName)
			}
		})
	}
}

func TestRequirePolicy_Caches(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 4, 0, 0, 0, 0, time.UTC)
	door := &fakeDoor{PolicyErr: errNoPolicy}
	eng := New(&fakeWix{}, newFakeDir(), &fakeMail{}, door, store.NewMemory(), discardLogger(), Options{
		WorkspaceDomain: "cfmakers.com", BaseAccessPolicyID: "policy-base",
		Now: func() time.Time { return now },
	})
	for i := 0; i < 3; i++ {
		if err := eng.requirePolicy(ctx); !errors.Is(err, ErrPolicyInvalid) {
			t.Fatalf("call %d: err = %v, want ErrPolicyInvalid", i, err)
		}
	}
	if door.PolicyChecks != 1 {
		t.Errorf("checks within a minute = %d, want 1", door.PolicyChecks)
	}
	now = now.Add(policyRecheck + time.Second)
	door.PolicyErr = nil // the operator fixed it on the controller
	if err := eng.requirePolicy(ctx); err != nil {
		t.Fatalf("after recheck window: %v", err)
	}
	if door.PolicyChecks != 2 {
		t.Errorf("checks after window = %d, want 2", door.PolicyChecks)
	}
}

func TestRequirePolicy_TransientNotCached(t *testing.T) {
	door := &fakeDoor{PolicyErr: &unifi.APIError{Op: "GetAccessPolicy", Status: 401}}
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, door, store.NewMemory())
	for i := 0; i < 2; i++ {
		if err := eng.requirePolicy(context.Background()); err != nil {
			t.Fatalf("transient probe error must not block work, got %v", err)
		}
	}
	if door.PolicyChecks != 2 {
		t.Errorf("checks = %d, want 2 (a transient result is not cached)", door.PolicyChecks)
	}
}

// invalidPolicyFixture: one entitled member to provision, one lapsed active
// member to suspend.
func invalidPolicyFixture(t *testing.T, door *fakeDoor) (*Engine, *fakeDir, store.Store) {
	t.Helper()
	ctx := context.Background()
	dir, st := newFakeDir(), store.NewMemory()
	if err := st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-old", GoogleEmail: "old@cfmakers.com", UnifiUserID: "uid-old",
		FirstName: "Old", LastName: "Timer", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive, WelcomeSent: true,
	}); err != nil {
		t.Fatal(err)
	}
	w := &fakeWix{
		Orders: []domain.Order{
			{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1", PlanName: "Maker"},
			{ID: "o2", Status: domain.StatusEnded, BuyerMemberID: "wix-old"},
		},
		Members: map[string]wix.Member{
			"wix-1": {ID: "wix-1", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@personal.com"},
		},
	}
	return newTestEngine(w, dir, &fakeMail{}, door, st), dir, st
}

func TestReconcile_InvalidPolicyWithholdsProvisioning(t *testing.T) {
	ctx := context.Background()
	door := &fakeDoor{PolicyErr: errNoPolicy}
	eng, dir, st := invalidPolicyFixture(t, door)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(door.Created) != 0 || len(dir.Created) != 0 {
		t.Errorf("nothing may be created: door=%v google=%v", door.Created, dir.Created)
	}
	if sum.Errors < 1 {
		t.Errorf("errors = %d, want >= 1", sum.Errors)
	}
	plan := latestPlan(t, st)
	prov, ok := findAction(plan, domain.ActionProvision)
	if !ok || !strings.Contains(prov.Reason, "WITHHELD") {
		t.Errorf("provision action = %+v, want WITHHELD reason", prov)
	}
	// Suspension doesn't depend on the policy and must still happen.
	if len(door.Deactivated) != 1 || door.Deactivated[0] != "uid-old" {
		t.Errorf("deactivated = %v, want [uid-old]", door.Deactivated)
	}
	if sum.Suspended != 1 {
		t.Errorf("suspended = %d, want 1", sum.Suspended)
	}
}

func TestReconcile_TransientPolicyProbeStillProvisions(t *testing.T) {
	ctx := context.Background()
	door := &fakeDoor{PolicyErr: &unifi.APIError{Op: "GetAccessPolicy", Status: 401}}
	eng, _, _ := invalidPolicyFixture(t, door)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Provisioned != 1 || len(door.Created) != 1 {
		t.Errorf("provisioned = %d, door created = %v; want provisioning to proceed", sum.Provisioned, door.Created)
	}
}

func TestProvisionManualAndDependent_InvalidPolicyCreatesNothing(t *testing.T) {
	ctx := context.Background()
	door := &fakeDoor{PolicyErr: errNoPolicy}
	dir, st := newFakeDir(), store.NewMemory()
	w := &fakeWix{Orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-sponsor"}}}
	eng := newTestEngine(w, dir, &fakeMail{}, door, st)

	_, err := eng.ProvisionManual(ctx, ManualOptions{First: "Jane", Last: "Doe", WithGoogle: true, WithUnifi: true})
	if !errors.Is(err, ErrPolicyInvalid) {
		t.Errorf("ProvisionManual err = %v, want ErrPolicyInvalid", err)
	}
	sp := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberActive)
	_, err = eng.ProvisionDependent(ctx, DependentOptions{SponsorID: sp.ID, First: "Kid", Last: "Doe", WithGoogle: true, WithUnifi: true})
	if !errors.Is(err, ErrPolicyInvalid) {
		t.Errorf("ProvisionDependent err = %v, want ErrPolicyInvalid", err)
	}
	if len(dir.Created) != 0 || len(door.Created) != 0 {
		t.Errorf("nothing may be created: google=%v door=%v", dir.Created, door.Created)
	}
}

// A failed AssignPolicy keeps the door user id (no duplicate create next pass),
// records an error, and fix_unifi_policy repairs the member. The repair lands
// in the same pass (the snapshot lists door users after provisioning), and a
// later pass that still sees the user without the policy repairs it again.
func TestReconcile_AssignPolicyFailureIsRepairedNextPass(t *testing.T) {
	ctx := context.Background()
	door := &fakeDoor{AssignErr: &unifi.APIError{Op: "AssignPolicy", Status: 400}}
	w := &fakeWix{
		Orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1"}},
		Members: map[string]wix.Member{
			"wix-1": {ID: "wix-1", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@personal.com"},
		},
	}
	dir, st := newFakeDir(), store.NewMemory()
	eng := newTestEngine(w, dir, &fakeMail{}, door, st)

	sum, err := eng.ReconcileOnce(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Errors != 1 || !strings.Contains(sum.ErrorMessages[0], "no door access until repaired") {
		t.Errorf("errors = %d %v, want one assign failure", sum.Errors, sum.ErrorMessages)
	}
	row, err := st.GetByWixID(ctx, "wix-1")
	if err != nil || row.UnifiUserID == "" {
		t.Fatalf("row = %+v, %v; want unifi id persisted", row, err)
	}

	if len(door.Ensured) != 1 {
		t.Errorf("first pass ensured = %v, want one same-pass repair", door.Ensured)
	}

	// The controller lists the user without the policy again.
	door.Ensured = nil
	door.AssignErr = nil
	door.Users = []unifi.User{{ID: row.UnifiUserID, Status: unifi.StatusActive, Email: "jane@personal.com"}}
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if len(door.Created) != 1 {
		t.Errorf("door users created = %d, want 1 (no duplicate)", len(door.Created))
	}
	if _, ok := findAction(latestPlan(t, st), domain.ActionFixUnifiPolicy); !ok {
		t.Error("second pass should plan fix_unifi_policy")
	}
	if len(door.Ensured) != 1 || len(door.Ensured[0]) != 1 || door.Ensured[0][0] != "policy-base" {
		t.Errorf("ensured = %v, want [[policy-base]]", door.Ensured)
	}
}

func policyRepairFixture(t *testing.T, row domain.Member, users []unifi.User, orderStatus domain.OrderStatus, door *fakeDoor) (*Engine, store.Store) {
	t.Helper()
	st := store.NewMemory()
	if err := st.Upsert(context.Background(), &row); err != nil {
		t.Fatal(err)
	}
	door.Users = users
	w := &fakeWix{Orders: []domain.Order{{Status: orderStatus, BuyerMemberID: "wix-1"}}}
	return newTestEngine(w, newFakeDir(), &fakeMail{}, door, st), st
}

func activeRow() domain.Member {
	return domain.Member{
		WixMemberID: "wix-1", GoogleEmail: "jsmith@cfmakers.com", UnifiUserID: "uid-1",
		FirstName: "Jane", LastName: "Smith", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive, WelcomeSent: true,
	}
}

func TestReconcile_FixUnifiPolicy_CheckModePlansOnly_SyncApplies(t *testing.T) {
	ctx := context.Background()
	door := &fakeDoor{}
	users := []unifi.User{{ID: "uid-1", Status: unifi.StatusActive, AccessPolicyIDs: []string{"policy-other"}}}
	eng, st := policyRepairFixture(t, activeRow(), users, domain.StatusActive, door)

	if _, err := eng.ReconcileOnce(ctx, false); err != nil {
		t.Fatal(err)
	}
	if a, ok := findAction(latestPlan(t, st), domain.ActionFixUnifiPolicy); !ok || a.MemberID == "" {
		t.Fatalf("check mode should plan fix_unifi_policy, got %+v", a)
	}
	if len(door.Ensured) != 0 {
		t.Fatalf("check mode mutated: %v", door.Ensured)
	}

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	// Existing policies survive: the PUT carries the union.
	if len(door.Ensured) != 1 || strings.Join(door.Ensured[0], ",") != "policy-other,policy-base" {
		t.Errorf("ensured = %v, want [[policy-other policy-base]]", door.Ensured)
	}
}

func TestReconcile_FixUnifiPolicy_NotPlanned(t *testing.T) {
	suspended := activeRow()
	suspended.Status = domain.StatusMemberSuspended
	tests := []struct {
		name   string
		row    domain.Member
		users  []unifi.User
		status domain.OrderStatus
	}{
		{"suspended row", suspended, []unifi.User{{ID: "uid-1", Status: unifi.StatusActive}}, domain.StatusEnded},
		{"unentitled active row", activeRow(), []unifi.User{{ID: "uid-1", Status: unifi.StatusActive}}, domain.StatusEnded},
		{"deactivated user", activeRow(), []unifi.User{{ID: "uid-1", Status: unifi.StatusDeactivated}}, domain.StatusActive},
		{"already has policy", activeRow(), []unifi.User{{ID: "uid-1", Status: unifi.StatusActive, AccessPolicyIDs: []string{"policy-base"}}}, domain.StatusActive},
		{"user not on controller", activeRow(), []unifi.User{{ID: "uid-other", Status: unifi.StatusActive}}, domain.StatusActive},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			door := &fakeDoor{}
			eng, st := policyRepairFixture(t, tc.row, tc.users, tc.status, door)
			if _, err := eng.ReconcileOnce(context.Background(), true); err != nil {
				t.Fatal(err)
			}
			if _, ok := findAction(latestPlan(t, st), domain.ActionFixUnifiPolicy); ok {
				t.Error("fix_unifi_policy must not be planned")
			}
			if len(door.Ensured) != 0 {
				t.Errorf("ensured = %v, want none", door.Ensured)
			}
		})
	}
}

func TestReconcile_FixUnifiPolicy_WithheldWhenPolicyInvalid(t *testing.T) {
	door := &fakeDoor{PolicyErr: errNoPolicy}
	users := []unifi.User{{ID: "uid-1", Status: unifi.StatusActive}}
	eng, st := policyRepairFixture(t, activeRow(), users, domain.StatusActive, door)
	if _, err := eng.ReconcileOnce(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	a, ok := findAction(latestPlan(t, st), domain.ActionFixUnifiPolicy)
	if !ok || !strings.Contains(a.Reason, "WITHHELD") {
		t.Errorf("action = %+v, want planned and WITHHELD", a)
	}
	if len(door.Ensured) != 0 {
		t.Errorf("ensured = %v, want none", door.Ensured)
	}
}

func TestDiagnose_BasePolicyCheck(t *testing.T) {
	last := func(door *fakeDoor) domain.Check {
		eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, door, store.NewMemory())
		checks := eng.Diagnose(context.Background())
		return checks[len(checks)-1]
	}
	ok := last(&fakeDoor{PolicyName: "Members"})
	if !ok.OK || !strings.Contains(ok.Detail, `"Members"`) || !strings.Contains(ok.Detail, "policy-base") {
		t.Errorf("ok check = %+v", ok)
	}
	bad := last(&fakeDoor{PolicyErr: errNoPolicy})
	if bad.OK || !strings.Contains(bad.Detail, "invalid") {
		t.Errorf("invalid check = %+v", bad)
	}
}
