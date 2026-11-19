// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"slices"
	"testing"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/wix"
)

// --- buildReport: the pure comparison rules ---

func act(typ, memberID, label string) domain.PlannedAction {
	return domain.PlannedAction{Type: typ, MemberID: memberID, Label: label}
}

func labels(actions []domain.PlannedAction) []string {
	var out []string
	for _, a := range actions {
		out = append(out, a.Label)
	}
	return out
}

func TestBuildReport_AppliedPassListsOnlyWhatItDid(t *testing.T) {
	done := act(domain.ActionDeprovision, "m1", "Done Dan")
	done.Done = true
	failed := act(domain.ActionDeprovision, "m2", "Failed Fay") // attempted, errored
	r := buildReport(domain.ReconcileRun{}, []domain.PlannedAction{done, failed}, baseline{})
	if got := labels(r.Changed); !slices.Equal(got, []string{"Done Dan"}) {
		t.Errorf("Changed = %v, want [Done Dan]", got)
	}
	if len(r.NowPending) > 0 || len(r.NoLongerPending) > 0 || r.PlanEmpty {
		t.Errorf("an applied pass must not report plan diffs: %+v", r)
	}
}

func TestBuildReport_NoOpCleanPassIsEmpty(t *testing.T) {
	for _, dryRun := range []bool{false, true} {
		r := buildReport(domain.ReconcileRun{DryRun: dryRun}, nil, baseline{})
		if !r.Empty() {
			t.Errorf("dryRun=%v: no-op clean pass reported %+v", dryRun, r)
		}
	}
}

func TestBuildReport_ErrorsOnOnsetChangeAndRecoveryOnly(t *testing.T) {
	cases := []struct {
		name          string
		prev, cur     []string
		wantErrors    []string
		wantRecovered bool
	}{
		{name: "onset", cur: []string{"boom"}, wantErrors: []string{"boom"}},
		{name: "unchanged", prev: []string{"boom"}, cur: []string{"boom"}},
		// Parts of the walk iterate maps, so the same errors can come back in a
		// different order; that's not a change.
		{name: "reordered", prev: []string{"a", "b"}, cur: []string{"b", "a"}},
		{name: "changed", prev: []string{"a"}, cur: []string{"b", "a"}, wantErrors: []string{"a", "b"}},
		{name: "recovered", prev: []string{"boom"}, wantRecovered: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := buildReport(domain.ReconcileRun{DryRun: true, ErrorMessages: c.cur}, nil, baseline{errors: c.prev})
			if !slices.Equal(r.Errors, c.wantErrors) || r.Recovered != c.wantRecovered {
				t.Errorf("Errors = %v, Recovered = %v; want %v, %v", r.Errors, r.Recovered, c.wantErrors, c.wantRecovered)
			}
		})
	}
}

func TestBuildReport_ReadOnlyPassDiffsThePlan(t *testing.T) {
	stay := act(domain.ActionDeprovision, "m1", "Stay")
	gone := act(domain.ActionDeprovision, "m2", "Gone")
	added := act(domain.ActionReactivate, "m3", "Added")
	// Same member, different action: a different pending action.
	sameMemberNewType := act(domain.ActionResendWelcome, "m1", "Stay")

	reworded := stay
	reworded.Reason = "a different reason"

	r := buildReport(domain.ReconcileRun{DryRun: true},
		[]domain.PlannedAction{reworded, added, sameMemberNewType},
		baseline{plan: []domain.PlannedAction{stay, gone}})
	if got := labels(r.NowPending); !slices.Equal(got, []string{"Added", "Stay"}) {
		t.Errorf("NowPending = %v, want [Added Stay(resend_welcome)]", got)
	}
	if got := labels(r.NoLongerPending); !slices.Equal(got, []string{"Gone"}) {
		t.Errorf("NoLongerPending = %v, want [Gone]", got)
	}
	if r.PlanEmpty {
		t.Error("PlanEmpty set with actions still pending")
	}
	if len(r.Changed) > 0 {
		t.Error("a read-only pass changed nothing")
	}
}

func TestBuildReport_PlanEmptiedOnce(t *testing.T) {
	prev := []domain.PlannedAction{act(domain.ActionDeprovision, "m1", "Last")}
	r := buildReport(domain.ReconcileRun{DryRun: true}, nil, baseline{plan: prev})
	if !r.PlanEmpty || len(r.NoLongerPending) != 1 {
		t.Errorf("want PlanEmpty with Last no longer pending, got %+v", r)
	}
	r = buildReport(domain.ReconcileRun{DryRun: true}, nil, baseline{})
	if !r.Empty() {
		t.Errorf("an already-empty plan must not be re-announced: %+v", r)
	}
}

func TestBuildReport_FailedPassReportsOnlyErrors(t *testing.T) {
	prev := []domain.PlannedAction{act(domain.ActionDeprovision, "m1", "Pending")}
	r := buildReport(domain.ReconcileRun{DryRun: true, Failed: true, ErrorMessages: []string{"wix read failed"}},
		nil, baseline{plan: prev})
	if !r.Failed || len(r.Errors) != 1 {
		t.Errorf("want a failed report with its error, got %+v", r)
	}
	if len(r.NoLongerPending) > 0 || r.PlanEmpty {
		t.Errorf("a failed pass has no plan, so must not report the old one as cleared: %+v", r)
	}
}

// --- through the engine and store ---

type recordingNotifier struct{ reports []PassReport }

func (n *recordingNotifier) Notify(r PassReport) { n.reports = append(n.reports, r) }

// take returns the latest report and clears the record, or nil if none.
func (n *recordingNotifier) take() *PassReport {
	if len(n.reports) == 0 {
		return nil
	}
	r := n.reports[len(n.reports)-1]
	n.reports = nil
	return &r
}

type failingWix struct{ fakeWix }

func (f *failingWix) ListEntitlementOrders(context.Context) ([]domain.Order, error) {
	// Non-transient, so retry gives up at once.
	return nil, &wix.APIError{Op: "list orders", Status: 401, Body: "unauthorized"}
}

func TestEngine_ReadOnlyPassesReportOnlyChanges(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-gone", GoogleEmail: "gone@cfmakers.com", UnifiUserID: "uid-gone",
		FirstName: "Gone", LastName: "Member", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive, WelcomeSent: true,
	})
	w := &fakeWix{orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-other"}}}
	n := &recordingNotifier{}
	eng := newTestEngine(w, newFakeDir(), &fakeMail{}, &fakeDoor{}, st)
	eng.SetNotifier(n)

	if _, err := eng.ReconcileOnce(ctx, false); err != nil {
		t.Fatal(err)
	}
	r := n.take()
	if r == nil || len(r.NowPending) == 0 {
		t.Fatalf("first read-only pass should report its plan as now pending, got %+v", r)
	}

	// Same state again: nothing new to say. A fresh engine stands in for a
	// restart — the comparison comes from the store, not memory.
	eng = newTestEngine(w, newFakeDir(), &fakeMail{}, &fakeDoor{}, st)
	eng.SetNotifier(n)
	if _, err := eng.ReconcileOnce(ctx, false); err != nil {
		t.Fatal(err)
	}
	if r := n.take(); r != nil {
		t.Errorf("unchanged pass after restart reported %+v", r)
	}
}

func TestEngine_FailedPassReportedOnOnsetAndRecovery(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	n := &recordingNotifier{}
	good := &fakeWix{}
	bad := &failingWix{}

	run := func(w WixClient) {
		eng := newTestEngine(w, newFakeDir(), &fakeMail{}, &fakeDoor{}, st)
		eng.SetNotifier(n)
		_, _ = eng.ReconcileOnce(ctx, true)
	}

	run(bad)
	r := n.take()
	if r == nil || !r.Failed || len(r.Errors) != 1 {
		t.Fatalf("onset: want one failed report, got %+v", r)
	}
	runs, _ := st.ListReconcileRuns(ctx, 10)
	if len(runs) != 1 || !runs[0].Failed {
		t.Fatalf("the failed pass should be recorded as failed: %+v", runs)
	}

	run(bad)
	if r := n.take(); r != nil {
		t.Errorf("unchanged failure reported again: %+v", r)
	}

	run(good)
	if r := n.take(); r == nil || !r.Recovered {
		t.Errorf("recovery: want a Recovered report, got %+v", r)
	}

	run(good)
	if r := n.take(); r != nil {
		t.Errorf("clean no-op pass reported %+v", r)
	}
}

func TestEngine_ShutdownIsNotAFailedPass(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	st := store.NewMemory()
	n := &recordingNotifier{}
	eng := newTestEngine(&failingWix{}, newFakeDir(), &fakeMail{}, &fakeDoor{}, st)
	eng.SetNotifier(n)
	_, _ = eng.ReconcileOnce(ctx, true)
	if runs, _ := st.ListReconcileRuns(context.Background(), 10); len(runs) != 0 || len(n.reports) != 0 {
		t.Errorf("a cancelled pass must record and report nothing: runs=%v reports=%v", runs, n.reports)
	}
}

func TestEngine_AppliedPassReportsDoneActionsWithSubscriptionLink(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	w := &fakeWix{
		orders: []domain.Order{{ID: "o1", SubscriptionID: "sub-1", Status: domain.StatusActive,
			BuyerMemberID: "wix-1", PlanName: "Maker"}},
		members: map[string]wix.Member{
			"wix-1": {ID: "wix-1", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@personal.com"},
		},
	}
	n := &recordingNotifier{}
	eng := newTestEngine(w, newFakeDir(), &fakeMail{}, &fakeDoor{}, st)
	eng.SetNotifier(n)
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	r := n.take()
	if r == nil || len(r.Changed) != 1 {
		t.Fatalf("want one change, got %+v", r)
	}
	if c := r.Changed[0]; c.Type != domain.ActionProvision || c.WixSubscriptionID != "sub-1" {
		t.Errorf("change = %+v, want a provision linked to sub-1", c)
	}

	// Nothing left to do: the next applied pass says nothing.
	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}
	if r := n.take(); r != nil {
		t.Errorf("no-op applied pass reported %+v", r)
	}
}

func TestEngine_ModesCompareAgainstTheirOwnMode(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-gone", GoogleEmail: "gone@cfmakers.com", UnifiUserID: "uid-gone",
		FirstName: "Gone", LastName: "Member", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive, WelcomeSent: true,
	})
	w := &fakeWix{orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-other"}}}
	n := &recordingNotifier{}
	eng := newTestEngine(w, newFakeDir(), &fakeMail{}, &fakeDoor{}, st)
	eng.SetNotifier(n)

	if _, err := eng.ReconcileOnce(ctx, false); err != nil { // pending: suspend Gone
		t.Fatal(err)
	}
	n.take()
	if _, err := eng.ReconcileOnce(ctx, true); err != nil { // applies it
		t.Fatal(err)
	}
	if r := n.take(); r == nil || len(r.Changed) != 1 {
		t.Fatalf("applied pass: want one change, got %+v", r)
	}
	// The read-only pass compares with the earlier read-only pass, not with the
	// applied one in between, so the suspension shows as no longer pending.
	if _, err := eng.ReconcileOnce(ctx, false); err != nil {
		t.Fatal(err)
	}
	r := n.take()
	if r == nil || !slices.Equal(labels(r.NoLongerPending), []string{"Gone Member"}) || len(r.NowPending) > 0 {
		t.Errorf("read-only pass: want only Gone Member no longer pending, got %+v", r)
	}
}

// A guard's withheld counts ride along with the errors that explain them:
// reported when the error list changes, not on every pass that repeats it.
func TestBuildReport_WithheldCountsFollowErrors(t *testing.T) {
	msg := []string{CreateGuardError + ": the members database is empty but 3 members would be created"}
	run := domain.ReconcileRun{ErrorMessages: msg, WithheldCreations: 3, WithheldSuspensions: 2}

	r := buildReport(run, nil, baseline{})
	if r.WithheldCreations != 3 || r.WithheldSuspensions != 2 {
		t.Errorf("first firing: withheld = %d/%d, want 3/2", r.WithheldCreations, r.WithheldSuspensions)
	}
	r = buildReport(run, nil, baseline{errors: msg})
	if r.WithheldCreations != 0 || r.WithheldSuspensions != 0 || !r.Empty() {
		t.Errorf("repeat firing: report = %+v, want empty", r)
	}
}
