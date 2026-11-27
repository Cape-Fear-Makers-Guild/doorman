// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
)

func TestMemberPage_WaiverRow(t *testing.T) {
	ts, st := newTestServer(t)
	m := seedManualMember(t, st, domain.StatusMemberActive)

	// No waiver state (waivers off, or never pulled): no row at all.
	if err := st.SaveSnapshot(context.Background(), []domain.MemberStatus{{MemberID: m.ID}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, body := getBody(t, ts.URL, "/members/"+m.ID); strings.Contains(body, "<th>Waiver</th>") {
		t.Error("waiver row shown with waivers off")
	}

	signed := time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC)
	if err := st.SaveSnapshot(context.Background(), []domain.MemberStatus{{
		MemberID: m.ID, WaiverState: domain.WaiverStateValid, WaiverID: "wv-123",
		WaiverSignedAt: &signed, WaiverVia: "matched on jane@personal.com",
	}}, nil); err != nil {
		t.Fatal(err)
	}
	status, body := getBody(t, ts.URL, "/members/"+m.ID)
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	for _, want := range []string{"<th>Waiver</th>", ">signed<", "matched on jane@personal.com",
		`href="https://app.waiverforever.com/get_signed_doc/wv-123"`, "open in WaiverForever", "signed 2026-03-0"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}

	if err := st.SaveSnapshot(context.Background(), []domain.MemberStatus{{
		MemberID: m.ID, WaiverState: domain.WaiverStateNone,
	}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, body := getBody(t, ts.URL, "/members/"+m.ID); !strings.Contains(body, ">no waiver<") {
		t.Error("no-waiver badge missing")
	}
}

func TestMembersPage_WaiverColumn(t *testing.T) {
	ts, st := newTestServer(t)
	m := seedManualMember(t, st, domain.StatusMemberActive)
	if err := st.SaveSnapshot(context.Background(), []domain.MemberStatus{{MemberID: m.ID}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, body := getBody(t, ts.URL, "/members"); strings.Contains(body, "<th>Waiver</th>") {
		t.Error("Waiver column shown with waivers off")
	}

	if err := st.SaveSnapshot(context.Background(), []domain.MemberStatus{{
		MemberID: m.ID, WaiverState: domain.WaiverStateNone,
	}}, nil); err != nil {
		t.Fatal(err)
	}
	_, body := getBody(t, ts.URL, "/members")
	if !strings.Contains(body, "<th>Waiver</th>") || !strings.Contains(body, ">no waiver<") {
		t.Error("Waiver column missing")
	}

	// The live search keeps the column, matches on waiver status, and its
	// empty row spans it.
	_, rows := getBody(t, ts.URL, "/members/rows?q=no+waiver")
	if !strings.Contains(rows, "Jane") {
		t.Error("search for \"no waiver\" didn't match")
	}
	_, rows = getBody(t, ts.URL, "/members/rows?q=zzz")
	if !strings.Contains(rows, `colspan="8"`) {
		t.Errorf("empty search row = %s", rows)
	}
}

func TestProblemsPage_WaiverGroups(t *testing.T) {
	ts, st := newTestServer(t)
	m := seedManualMember(t, st, domain.StatusMemberActive)
	if err := st.SaveSnapshot(context.Background(), []domain.MemberStatus{{
		MemberID: m.ID, WaiverState: domain.WaiverStateNone, WaiverVia: "no waiver under jane@personal.com",
		Problems: []string{"missing_waiver"},
	}}, nil); err != nil {
		t.Fatal(err)
	}
	_, body := getBody(t, ts.URL, "/problems")
	for _, want := range []string{"No signed waiver (1)", "<th>Detail</th>", "no waiver under jane@personal.com"} {
		if !strings.Contains(body, want) {
			t.Errorf("problems page lacks %q", want)
		}
	}
}

// seedWaivers stores two approved waivers: Jon Smith's (with a minor) and
// Zed's, plus an unmatched-entry list as a pass would leave it, suggesting
// member for Jon's.
func seedWaivers(t *testing.T, st *store.Memory, memberID string) {
	t.Helper()
	ctx := context.Background()
	signed := time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC)
	if err := st.SaveWaivers(ctx, domain.WaiverSnapshot{PulledAt: signed, Waivers: []domain.Waiver{
		{ID: "w-jon", FirstName: "Jon", LastName: "Smith", Email: "jon@x.com", SignedAt: signed, Age: domain.WaiverAgeAdult,
			Minors: []domain.WaiverMinor{{Name: "Kid Smith"}}},
		{ID: "w-zed", FirstName: "Zed", LastName: "Q", Email: "zed@x.com", SignedAt: signed, Age: domain.WaiverAgeAdult},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveWaiverSuggestions(ctx, []domain.WaiverSuggestion{
		{WaiverID: "w-jon", Kind: domain.WaiverSuggestUnmatched},
		{WaiverID: "w-jon", MemberID: memberID, Kind: domain.WaiverSuggestName, Score: 2},
		{WaiverID: "w-jon", MinorName: "Kid Smith", Kind: domain.WaiverSuggestUnmatched},
		{WaiverID: "w-zed", Kind: domain.WaiverSuggestUnmatched},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWaiverLinkFlow(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	ctx := context.Background()
	m := seedManualMember(t, st, domain.StatusMemberActive)
	seedWaivers(t, st, m.ID)

	// The Links page lists the unmatched entries with Jon's suggested for Jane.
	_, body := getBody(t, ts.URL, "/links")
	for _, want := range []string{"Unmatched waivers (3)", "Kid Smith", "Zed Q", ">Confirm<", "jon@x.com",
		`href="https://app.waiverforever.com/get_signed_doc/w-jon"`, `href="https://app.waiverforever.com/get_signed_doc/w-zed"`} {
		if !strings.Contains(body, want) {
			t.Errorf("links page lacks %q", want)
		}
	}
	// The member's link page offers all three, the suggested one first.
	_, body = getBody(t, ts.URL, "/members/"+m.ID+"/waiver-link")
	if i, j := strings.Index(body, "Jon Smith"), strings.Index(body, "Zed Q"); i < 0 || j < 0 || i > j {
		t.Errorf("link page order: Jon at %d, Zed at %d", i, j)
	}

	// Confirm from the Links page: link stored, audited, no pass started,
	// back on /links with a notice saying to run a check.
	status, body := postForm(t, ts.URL, "/members/"+m.ID+"/waiver-link",
		url.Values{"waiver_id": {"w-jon"}, "return": {"links"}})
	if status != http.StatusOK || !strings.Contains(body, "Waiver linked.") || !strings.Contains(body, "Proposed links") {
		t.Fatalf("link: %d %.300s", status, body)
	}
	links, _ := st.ListWaiverLinks(ctx)
	if len(links) != 1 || links[0].MemberID != m.ID || links[0].WaiverID != "w-jon" || links[0].MinorName != "" || links[0].LinkedBy != "admin" {
		t.Fatalf("links = %+v", links)
	}
	if len(fr.triggers) != 0 {
		t.Errorf("triggers = %+v, want none: the notice asks for a check instead", fr.triggers)
	}
	if !strings.Contains(body, "update on the next sync pass; run a check from the Plan page") {
		t.Error("notice doesn't say to run a check")
	}
	assertOneAudit(t, st, "waiver.link", m.ID, "admin")
	// Jon's own entry left the list at once, without a pass (Kid Smith, a
	// minor on the same waiver, and Zed's remain), and Jane is no longer
	// suggested for anything.
	if !strings.Contains(body, "Unmatched waivers (2)") || strings.Contains(body, ">Confirm<") {
		t.Errorf("linked entry or its member still listed")
	}

	// The member page shows the link with an Unlink button.
	_, body = getBody(t, ts.URL, "/members/"+m.ID)
	if !strings.Contains(body, "Jon Smith&#39;s waiver") || !strings.Contains(body, ">Unlink<") {
		t.Errorf("member page lacks the link")
	}

	// Another member can't take the same entry; a minor entry is separate.
	other := &domain.Member{FirstName: "Kid", LastName: "Smith", ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive}
	if err := st.Upsert(ctx, other); err != nil {
		t.Fatal(err)
	}
	if status, _ := postForm(t, ts.URL, "/members/"+other.ID+"/waiver-link", url.Values{"waiver_id": {"w-jon"}}); status != http.StatusConflict {
		t.Errorf("second signer link: status %d, want 409", status)
	}
	if status, body := postForm(t, ts.URL, "/members/"+other.ID+"/waiver-link",
		url.Values{"waiver_id": {"w-jon"}, "minor_name": {"Kid Smith"}, "return": {"links"}}); status != http.StatusOK ||
		!strings.Contains(body, "Unmatched waivers (1)") {
		t.Errorf("minor link: status %d, want Kid Smith gone from the list", status)
	}
	if status, _ := postForm(t, ts.URL, "/members/"+other.ID+"/waiver-link",
		url.Values{"waiver_id": {"w-jon"}, "minor_name": {"Nobody"}}); status != http.StatusBadRequest {
		t.Errorf("unknown minor: status %d, want 400", status)
	}
	if status, _ := postForm(t, ts.URL, "/members/"+m.ID+"/waiver-link", url.Values{"waiver_id": {"w-gone"}}); status != http.StatusConflict {
		t.Errorf("waiver not in pull: status %d, want 409", status)
	}

	// Unlink.
	if status, body := postForm(t, ts.URL, "/members/"+m.ID+"/waiver-unlink", url.Values{"waiver_id": {"w-jon"}}); status != http.StatusOK ||
		!strings.Contains(body, "Waiver link removed.") {
		t.Fatalf("unlink: %d", status)
	}
	links, _ = st.ListWaiverLinks(ctx)
	if len(links) != 1 || links[0].MemberID != other.ID {
		t.Errorf("links after unlink = %+v", links)
	}
	// Unlinked, Jon's entry is back, suggested for Jane again.
	_, body = getBody(t, ts.URL, "/links")
	if !strings.Contains(body, "Unmatched waivers (2)") || !strings.Contains(body, ">Confirm<") {
		t.Errorf("unlinked entry not back on the Links page")
	}

	// Exempting Jane drops her as a suggestion; the entry stays.
	if status, _ := postForm(t, ts.URL, "/members/"+m.ID+"/waiver-exempt", url.Values{"reason": {"staff"}}); status != http.StatusOK {
		t.Fatalf("exempt: %d", status)
	}
	_, body = getBody(t, ts.URL, "/links")
	if !strings.Contains(body, "Unmatched waivers (2)") || strings.Contains(body, ">Confirm<") {
		t.Errorf("exempt member still suggested")
	}
}

func TestWaiverExemptFlow(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	ctx := context.Background()
	m := seedManualMember(t, st, domain.StatusMemberActive)
	if err := st.SaveSnapshot(ctx, []domain.MemberStatus{{MemberID: m.ID, WaiverState: domain.WaiverStateNone}}, nil); err != nil {
		t.Fatal(err)
	}

	if status, _ := postForm(t, ts.URL, "/members/"+m.ID+"/waiver-exempt", url.Values{"reason": {"  "}}); status != http.StatusBadRequest {
		t.Errorf("blank reason: status %d, want 400", status)
	}
	status, body := postForm(t, ts.URL, "/members/"+m.ID+"/waiver-exempt", url.Values{"reason": {"board  member"}})
	if status != http.StatusOK || !strings.Contains(body, "Exempted from the waiver requirement.") ||
		!strings.Contains(body, "board member") || !strings.Contains(body, ">Remove exemption<") {
		t.Fatalf("exempt: %d", status)
	}
	ex, _ := st.ListWaiverExemptions(ctx)
	if len(ex) != 1 || ex[0].Reason != "board member" || ex[0].ExemptedBy != "admin" {
		t.Fatalf("exemptions = %+v", ex)
	}
	assertOneAudit(t, st, "waiver.exempt", m.ID, "admin")

	if status, _ := postForm(t, ts.URL, "/members/"+m.ID+"/waiver-unexempt", nil); status != http.StatusOK {
		t.Fatalf("unexempt: %d", status)
	}
	if ex, _ := st.ListWaiverExemptions(ctx); len(ex) != 0 {
		t.Errorf("exemptions after removal = %+v", ex)
	}
}

func TestWaiverActionsReadOnly(t *testing.T) {
	ts, st := newTestServer(t)
	m := seedManualMember(t, st, domain.StatusMemberActive)
	seedWaivers(t, st, m.ID)
	for _, path := range []string{"waiver-link", "waiver-unlink", "waiver-exempt", "waiver-unexempt"} {
		if status, _ := postForm(t, ts.URL, "/members/"+m.ID+"/"+path, url.Values{"waiver_id": {"w-jon"}, "reason": {"x"}}); status != http.StatusForbidden {
			t.Errorf("%s in a read-only dashboard: status %d, want 403", path, status)
		}
	}
	if _, body := getBody(t, ts.URL, "/links"); strings.Contains(body, ">Confirm<") {
		t.Error("read-only Links page offers Confirm")
	}
}

func TestWaiverURL(t *testing.T) {
	if got := waiverURL("wnTsQOEDyI1772755190"); got != "https://app.waiverforever.com/get_signed_doc/wnTsQOEDyI1772755190" {
		t.Errorf("waiverURL = %q", got)
	}
	if got := waiverURL("a/b"); got != "https://app.waiverforever.com/get_signed_doc/a%2Fb" {
		t.Errorf("waiverURL escapes = %q", got)
	}
	if waiverURL("") != "" {
		t.Error("no waiver should mean no link")
	}
}
