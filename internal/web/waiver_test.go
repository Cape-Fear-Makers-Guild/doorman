// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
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
	for _, want := range []string{"<th>Waiver</th>", ">signed<", "matched on jane@personal.com", "wv-123", "signed 2026-03-0"} {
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
