// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
)

func mv(id, first, last, managedBy, sponsorID string) memberView {
	return memberView{Member: &domain.Member{
		ID: id, FirstName: first, LastName: last, ManagedBy: managedBy, SponsorID: sponsorID,
		Status: domain.StatusMemberActive,
	}}
}

func entitled(v memberView, ok bool, problems ...string) memberView {
	v.HasStatus, v.Status.WixEntitled, v.Status.Problems = true, ok, problems
	return v
}

func familyIDs(fv familiesView) []string {
	var out []string
	for _, f := range fv.Families {
		out = append(out, f.Sponsor.Member.ID)
	}
	return out
}

func TestBuildFamilies_GroupsFlagsAndOrphans(t *testing.T) {
	views := []memberView{
		entitled(mv("ann", "Ann", "Adams", domain.ManagedByWix, ""), true),
		entitled(mv("bo", "Bo", "Adams", domain.ManagedByFamily, "ann"), true),
		entitled(mv("cy", "Cy", "Adams", domain.ManagedByWix, "ann"), true), // fallback, sponsors dee
		entitled(mv("dee", "Dee", "Baker", domain.ManagedByFamily, "cy"), true),
		entitled(mv("eve", "Eve", "Cole", domain.ManagedByWix, ""), false), // unentitled sponsor
		entitled(mv("fay", "Fay", "Cole", domain.ManagedByFamily, "eve"), false),
		mv("gus", "Gus", "Dunn", domain.ManagedByManual, ""), // can't sponsor
		entitled(mv("hal", "Hal", "Dunn", domain.ManagedByFamily, "gus"), false, "sponsor_missing"),
		entitled(mv("ivy", "Ivy", "Ghost", domain.ManagedByFamily, "gone"), false, "sponsor_missing"),
		mv("jo", "Jo", "Solo", domain.ManagedByWix, ""), // no dependents → not a family
	}
	fv := buildFamilies(views)

	if got, want := strings.Join(familyIDs(fv), ","), "ann,cy,eve,gus"; got != want {
		t.Fatalf("family roots = %s, want %s", got, want)
	}
	if len(fv.Orphans) != 1 || fv.Orphans[0].Member.ID != "ivy" {
		t.Fatalf("orphans = %+v, want [ivy]", fv.Orphans)
	}

	ann := fv.Families[0]
	if len(ann.Dependents) != 2 || ann.Dependents[0].Fallback || !ann.Dependents[1].Fallback {
		t.Errorf("ann's dependents = %+v, want bo (family) then cy (fallback)", ann.Dependents)
	}
	if !ann.Dependents[1].SponsorsFamily {
		t.Error("cy sponsors dee, want SponsorsFamily")
	}
	if len(ann.Flags) != 0 || ann.HasProblems() {
		t.Errorf("ann's family flags = %+v, want none", ann.Flags)
	}

	eve := fv.Families[2]
	if len(eve.Flags) != 1 || eve.Flags[0].Class != "bad" || !strings.Contains(eve.Flags[0].Text, "not entitled") {
		t.Errorf("eve's flags = %+v, want one 'not entitled' flag", eve.Flags)
	}
	gus := fv.Families[3]
	if gus.SponsorValid || len(gus.Flags) != 1 || !strings.Contains(gus.Flags[0].Text, "isn't Wix-managed") {
		t.Errorf("gus: valid=%v flags=%+v, want invalid sponsor flag", gus.SponsorValid, gus.Flags)
	}
}

func TestFamiliesFilter(t *testing.T) {
	views := []memberView{
		entitled(mv("ann", "Ann", "Adams", domain.ManagedByWix, ""), true),
		entitled(mv("bo", "Bo", "Adams", domain.ManagedByFamily, "ann"), true),
		entitled(mv("eve", "Eve", "Cole", domain.ManagedByWix, ""), false),
		entitled(mv("fay", "Fay", "Cole", domain.ManagedByFamily, "eve"), false),
		entitled(mv("ivy", "Ivy", "Ghost", domain.ManagedByFamily, "gone"), false, "sponsor_missing"),
	}
	for _, tc := range []struct {
		q            string
		problemsOnly bool
		families     string
		orphans      int
	}{
		{"", false, "ann,eve", 1},
		{"bo", false, "ann", 0}, // a dependent's name matches the whole family
		{"", true, "eve", 1},
		{"ann", true, "", 0},
		{"GHOST", false, "", 1},
	} {
		fv := buildFamilies(views)
		fv.filter(tc.q, tc.problemsOnly)
		if got := strings.Join(familyIDs(fv), ","); got != tc.families || len(fv.Orphans) != tc.orphans {
			t.Errorf("filter(%q, %v) = families %q orphans %d, want %q / %d",
				tc.q, tc.problemsOnly, got, len(fv.Orphans), tc.families, tc.orphans)
		}
		if fv.TotalFamilies != 2 || fv.TotalOrphans != 1 {
			t.Errorf("filter(%q, %v) changed totals to %d/%d", tc.q, tc.problemsOnly, fv.TotalFamilies, fv.TotalOrphans)
		}
	}
}

func TestFamiliesPageAndLinks(t *testing.T) {
	ctx := context.Background()
	ts, st := newTestServer(t)

	sponsor := &domain.Member{WixMemberID: "wix-1", FirstName: "Ann", LastName: "Adams",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive}
	if err := st.Upsert(ctx, sponsor); err != nil {
		t.Fatal(err)
	}
	dep := &domain.Member{SponsorID: sponsor.ID, FirstName: "Bo", LastName: "Adams",
		ManagedBy: domain.ManagedByFamily, Status: domain.StatusMemberActive}
	orphan := &domain.Member{SponsorID: "gone", FirstName: "Ivy", LastName: "Ghost",
		ManagedBy: domain.ManagedByFamily, Status: domain.StatusMemberSuspended}
	for _, m := range []*domain.Member{dep, orphan} {
		if err := st.Upsert(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SaveSnapshot(ctx, []domain.MemberStatus{
		{MemberID: sponsor.ID, WixEntitled: true, WixOrderStatus: "ACTIVE", SnapshotAt: time.Now()},
		{MemberID: dep.ID, WixEntitled: true, SnapshotAt: time.Now()},
		{MemberID: orphan.ID, Problems: []string{"sponsor_missing"}, SnapshotAt: time.Now()},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveReconcileRun(ctx, domain.ReconcileRun{StartedAt: time.Now()}, nil); err != nil {
		t.Fatal(err)
	}

	status, body := getBody(t, ts.URL, "/families")
	if status != http.StatusOK {
		t.Fatalf("/families status = %d", status)
	}
	for _, want := range []string{
		`id="family-` + sponsor.ID + `"`, "Ann Adams", "Bo Adams",
		`id="orphans"`, "Ivy Ghost", "Orphaned dependents (1)",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/families missing %q", want)
		}
	}

	_, body = getBody(t, ts.URL, "/families?problems=1")
	if strings.Contains(body, "Bo Adams") || !strings.Contains(body, "Ivy Ghost") {
		t.Errorf("/families?problems=1 should hide the healthy family and keep the orphan")
	}
	if !strings.Contains(body, `name="problems" value="1" checked`) {
		t.Errorf("/families?problems=1 should re-render the toggle checked")
	}

	_, body = getBody(t, ts.URL, "/members/"+dep.ID)
	if !strings.Contains(body, `href="/families#family-`+sponsor.ID+`"`) {
		t.Errorf("dependent's detail page missing view-family link")
	}
	_, body = getBody(t, ts.URL, "/members/"+sponsor.ID)
	if !strings.Contains(body, `href="/families#family-`+sponsor.ID+`"`) {
		t.Errorf("sponsor's detail page missing view-family link")
	}
	_, body = getBody(t, ts.URL, "/members/"+orphan.ID)
	if !strings.Contains(body, `href="/families#orphans"`) {
		t.Errorf("orphan's detail page should link to the orphans section")
	}

	_, body = getBody(t, ts.URL, "/")
	if !strings.Contains(body, "orphaned dependents") {
		t.Errorf("overview missing orphaned-dependents tile")
	}
}

func TestHandleRemoveFromFamily(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	sponsor := seedWixMember(t, st)
	dep := seedFamilyMember(t, st, sponsor.ID, domain.StatusMemberActive)

	_, body := getBody(t, ts.URL, "/members/"+dep.ID)
	if !strings.Contains(body, "/members/"+dep.ID+"/remove-from-family") {
		t.Errorf("dependent's detail page missing Remove from family button")
	}
	_, body = getBody(t, ts.URL, "/members/"+sponsor.ID)
	if strings.Contains(body, "remove-from-family") {
		t.Errorf("sponsor (no SponsorID) should not offer Remove from family")
	}

	status, _ := postForm(t, ts.URL, "/members/"+dep.ID+"/remove-from-family", nil)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200 after redirect", status)
	}
	if calls := fr.removeFamilyCalls(); len(calls) != 1 || calls[0] != dep.ID {
		t.Errorf("removeFamily calls = %v, want [%s]", calls, dep.ID)
	}
	assertOneAudit(t, st, "member.remove_from_family", dep.ID, "admin")
}

func TestHandleRemoveFromFamily_Rejected(t *testing.T) {
	fr := &fakeReconciler{removeFamilyErr: fmt.Errorf("%w: no sponsor", domain.ErrNotAllowed)}
	ts, st := newTestServerWith(t, fr)
	m := seedWixMember(t, st)

	status, _ := postForm(t, ts.URL, "/members/"+m.ID+"/remove-from-family", nil)
	if status != http.StatusForbidden {
		t.Errorf("status = %d, want 403", status)
	}
	assertNoAudit(t, st)
}

func TestHandleRemoveFromFamily_ReadOnly(t *testing.T) {
	ts, st := newTestServer(t)
	sponsor := seedWixMember(t, st)
	dep := seedFamilyMember(t, st, sponsor.ID, domain.StatusMemberActive)
	status, _ := postForm(t, ts.URL, "/members/"+dep.ID+"/remove-from-family", nil)
	if status != http.StatusForbidden {
		t.Errorf("status = %d, want 403", status)
	}
}

func TestRemoveFromFamilyConfirm(t *testing.T) {
	dep := memberView{SponsorName: "Ann Adams", Member: &domain.Member{FirstName: "Bo", LastName: "Adams",
		ManagedBy: domain.ManagedByFamily, Status: domain.StatusMemberActive}}
	if got := removeFromFamilyConfirm(dep); !strings.Contains(got, "becomes a manual member") || !strings.Contains(got, "Ann Adams") {
		t.Errorf("family confirm = %q", got)
	}
	fb := dep
	fb.Member = &domain.Member{FirstName: "Cy", ManagedBy: domain.ManagedByWix}
	if got := removeFromFamilyConfirm(fb); !strings.Contains(got, "own Wix plan") {
		t.Errorf("fallback confirm = %q", got)
	}
}
