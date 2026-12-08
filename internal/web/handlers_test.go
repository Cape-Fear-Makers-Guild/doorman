// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
)

// getBody performs an authenticated GET and returns the status and body.
func getBody(t *testing.T, url, path string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", url+path, nil)
	req.SetBasicAuth("admin", "secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func TestHandleProblems_GroupsMemberAndUnmatched(t *testing.T) {
	ctx := context.Background()
	ts, st := newTestServer(t)

	m := &domain.Member{
		WixMemberID: "wix-1", GoogleEmail: "aa@cfmakers.com", GoogleUserID: "g1",
		FirstName: "Ann", LastName: "Adams", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive,
	}
	if err := st.Upsert(ctx, m); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSnapshot(ctx,
		[]domain.MemberStatus{{
			MemberID: m.ID, Problems: []string{"no_access_method"}, SnapshotAt: time.Now(),
		}},
		[]domain.UnmatchedEntry{
			{Source: "unifi", Problem: "orphan_active_door", Label: "Stray Fob", SnapshotAt: time.Now()},
			{Source: "google", Problem: "orphan_account", Label: "ghost@cfmakers.com", SnapshotAt: time.Now()},
			{Source: "wix", Problem: "wix_canceled_unlinked", Label: "Cal Cancelled", SnapshotAt: time.Now()},
		},
	); err != nil {
		t.Fatal(err)
	}

	status, body := getBody(t, ts.URL, "/problems")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	// Member problem code rendered via its friendly label.
	for _, want := range []string{
		"No access method", "Ann Adams", "Stray Fob", "ghost@cfmakers.com",
		"Canceled Wix subscriber, UniFi/Google account not linked", "Cal Cancelled",
	} {
		if !contains(body, want) {
			t.Errorf("/problems body missing %q; body:\n%s", want, body)
		}
	}
}

// A UniFi/Google orphan sharing a last name with exactly one existing
// Wix-managed member already has a family-match proposal on the Links page,
// so it's excluded from the Problems page's bare orphan groups rather than
// listed twice with no extra information.
func TestHandleProblems_ExcludesEntriesWithACandidateSponsor(t *testing.T) {
	ctx := context.Background()
	ts, st := newTestServer(t)

	sponsor := &domain.Member{
		WixMemberID: "wix-sponsor", GoogleEmail: "alice.nguyen@cfmakers.com",
		FirstName: "Alice", LastName: "Nguyen", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive,
	}
	if err := st.Upsert(ctx, sponsor); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSnapshot(ctx, nil, []domain.UnmatchedEntry{
		{Source: "unifi", Problem: "orphan_active_door", ExternalID: "u-bao",
			Label: "Bao Nguyen", FirstName: "Bao", LastName: "Nguyen",
			Email: "bao.nguyen@personal.com", SnapshotAt: time.Now()},
		{Source: "google", Problem: "orphan_account", ExternalID: "g-nomatch",
			Label: "No Match", FirstName: "No", LastName: "Match", SnapshotAt: time.Now()},
	}); err != nil {
		t.Fatal(err)
	}

	status, body := getBody(t, ts.URL, "/problems")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if contains(body, "Bao Nguyen") {
		t.Error("Bao Nguyen has a candidate sponsor (Alice Nguyen) and should not appear in the bare orphan group")
	}
	if !contains(body, "No Match") {
		t.Error("an orphan with no candidate sponsor should still appear")
	}
	if !contains(body, "with no matching member or sponsor") {
		t.Error("orphan group heading should mention 'member or sponsor'")
	}
}

func TestHandleOverview_CountsProblems(t *testing.T) {
	ctx := context.Background()
	ts, st := newTestServer(t)

	m := &domain.Member{
		WixMemberID: "wix-1", GoogleEmail: "bb@cfmakers.com", GoogleUserID: "g2",
		FirstName: "Bea", LastName: "Bell", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive,
	}
	if err := st.Upsert(ctx, m); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSnapshot(ctx,
		[]domain.MemberStatus{{
			MemberID: m.ID, Problems: []string{"no_access_method", "missing_policy"}, SnapshotAt: time.Now(),
		}},
		[]domain.UnmatchedEntry{
			{Source: "unifi", Problem: "orphan_active_door", Label: "Stray", SnapshotAt: time.Now()},
		},
	); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveReconcileRun(ctx, domain.ReconcileRun{
		StartedAt: time.Now(), Duration: time.Second, Entitled: 1, Provisioned: 1,
	}, nil); err != nil {
		t.Fatal(err)
	}

	status, _ := getBody(t, ts.URL, "/")
	if status != http.StatusOK {
		t.Fatalf("overview status = %d, want 200", status)
	}
}

func TestHandleMemberRows_FiltersServerSide(t *testing.T) {
	ctx := context.Background()
	ts, st := newTestServer(t)

	for _, m := range []*domain.Member{
		{WixMemberID: "wix-1", GoogleEmail: "jane@cfmakers.com", GoogleUserID: "g1", FirstName: "Jane", LastName: "Smith", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive},
		{WixMemberID: "wix-2", GoogleEmail: "bob@cfmakers.com", GoogleUserID: "g2", FirstName: "Bob", LastName: "Jones", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive},
	} {
		if err := st.Upsert(ctx, m); err != nil {
			t.Fatal(err)
		}
	}

	status, body := getBody(t, ts.URL, "/members/rows?q=jane")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if !contains(body, "Jane Smith") {
		t.Errorf("/members/rows?q=jane missing match; body:\n%s", body)
	}
	if contains(body, "Bob Jones") {
		t.Errorf("/members/rows?q=jane should exclude non-matches; body:\n%s", body)
	}

	status, body = getBody(t, ts.URL, "/members/rows?q=zzz")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if !contains(body, "no members match") {
		t.Errorf("/members/rows?q=zzz should render the empty state; body:\n%s", body)
	}
}

// TestHandleMemberRows_ShowsAndSearchesUnifiRole checks the role a sync pass
// read from UniFi user groups shows in the Plan column and is searchable, so
// manual members (no Wix plan) can be found by role.
func TestHandleMemberRows_ShowsAndSearchesUnifiRole(t *testing.T) {
	ctx := context.Background()
	ts, st := newTestServer(t)

	mentor := &domain.Member{GoogleEmail: "sam@cfmakers.com", GoogleUserID: "g1", UnifiUserID: "u1", FirstName: "Sam", LastName: "Mentor", ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive}
	other := &domain.Member{GoogleEmail: "bob@cfmakers.com", GoogleUserID: "g2", FirstName: "Bob", LastName: "Jones", ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive}
	for _, m := range []*domain.Member{mentor, other} {
		if err := st.Upsert(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SaveSnapshot(ctx, []domain.MemberStatus{
		{MemberID: mentor.ID, UnifiExists: true, UnifiStatus: "ACTIVE", UnifiRole: "Wired Wizards Mentor", SnapshotAt: time.Now()},
	}, nil); err != nil {
		t.Fatal(err)
	}

	_, body := getBody(t, ts.URL, "/members/rows?q=wizards")
	if !contains(body, "Sam Mentor") || !contains(body, "Wired Wizards Mentor") {
		t.Errorf("/members/rows?q=wizards should match by role and show it; body:\n%s", body)
	}
	if contains(body, "Bob Jones") {
		t.Errorf("/members/rows?q=wizards should exclude members without the role; body:\n%s", body)
	}
}

// TestPagesRenderSortableTables checks every data-table page ships the markup the
// client-side column sorter needs: a table.sortable with a <thead>. The sorting
// itself is exercised in the browser (see cmd/screenshot), not here.
func TestPagesRenderSortableTables(t *testing.T) {
	ctx := context.Background()
	ts, st := newTestServer(t)

	// Seed one member + one recorded pass so members/overview/plan tables render.
	m := &domain.Member{
		WixMemberID: "wix-1", GoogleEmail: "cc@cfmakers.com", GoogleUserID: "g1",
		FirstName: "Cy", LastName: "Case", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive,
	}
	if err := st.Upsert(ctx, m); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSnapshot(ctx,
		[]domain.MemberStatus{{MemberID: m.ID, Problems: []string{"no_access_method"}, SnapshotAt: time.Now()}},
		[]domain.UnmatchedEntry{{Source: "unifi", Problem: "orphan_active_door", Label: "Stray", SnapshotAt: time.Now()}},
	); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveReconcileRun(ctx, domain.ReconcileRun{
		StartedAt: time.Now(), Duration: time.Second, Entitled: 1, Provisioned: 1,
	}, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordAuditEntry(ctx, domain.AuditEntry{
		Actor: "admin", Action: "member.create", TargetID: m.ID, Detail: "created manual member Cy Case",
	}); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{"/members", "/", "/plan", "/problems", "/audit", "/styleguide"} {
		status, body := getBody(t, ts.URL, path)
		if status != http.StatusOK {
			t.Fatalf("GET %s: status = %d, want 200", path, status)
		}
		if !contains(body, `class="sortable"`) {
			t.Errorf("GET %s: expected a sortable table; body:\n%s", path, body)
		}
		if !contains(body, "<thead>") {
			t.Errorf("GET %s: expected a <thead>; body:\n%s", path, body)
		}
	}
}

// contains is a tiny substring helper (avoids pulling strings into every assert).
func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// TestFailedPassRendering covers issue #8: a pass that failed before planning
// shows in the overview and Plan history as failed, with its error, while the
// figures and the current plan come from the latest pass that completed. Its
// detail page must not claim the plan converged.
func TestFailedPassRendering(t *testing.T) {
	ctx := context.Background()
	ts, st := newTestServer(t)

	now := time.Now()
	if err := st.SaveReconcileRun(ctx, domain.ReconcileRun{
		StartedAt: now.Add(-time.Hour), Duration: time.Second, Entitled: 7, DryRun: true,
	}, []domain.PlannedAction{
		{Type: domain.ActionProvision, WixMemberID: "wix-new", Label: "New Comer", Reason: "entitled Wix member with no account yet"},
	}); err != nil {
		t.Fatal(err)
	}
	const msg = "wix read failed: list orders: HTTP 503"
	if err := st.SaveReconcileRun(ctx, domain.ReconcileRun{
		StartedAt: now, Duration: time.Second, Errors: 1, ErrorMessages: []string{msg}, Failed: true,
	}, nil); err != nil {
		t.Fatal(err)
	}
	runs, err := st.ListReconcileRuns(ctx, 2)
	if err != nil || len(runs) != 2 || !runs[0].Failed {
		t.Fatalf("runs = %+v, %v; want the failed run newest", runs, err)
	}
	failedID := strconv.FormatInt(runs[0].ID, 10)

	_, overview := getBody(t, ts.URL, "/")
	for _, want := range []string{msg, ">failed<", `<div class="n">7</div><div class="l">entitled</div>`} {
		if !contains(overview, want) {
			t.Errorf("overview missing %q; body:\n%s", want, overview)
		}
	}

	_, plan := getBody(t, ts.URL, "/plan")
	for _, want := range []string{msg, ">New Comer<", `href="/plan/` + failedID + `"`} {
		if !contains(plan, want) {
			t.Errorf("/plan missing %q; body:\n%s", want, plan)
		}
	}

	status, detail := getBody(t, ts.URL, "/plan/"+failedID)
	if status != http.StatusOK {
		t.Fatalf("/plan/%s status = %d, want 200", failedID, status)
	}
	if !contains(detail, msg) || !contains(detail, "stopped before it could plan anything") {
		t.Errorf("failed pass detail should show the error and say nothing was planned; body:\n%s", detail)
	}
	if contains(detail, "everything is converged") {
		t.Errorf("failed pass detail claims the plan converged; body:\n%s", detail)
	}
}
