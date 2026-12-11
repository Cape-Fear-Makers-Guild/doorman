// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
)

// TestMemberDetailActivity covers issue #12: the member page lists the rows
// keyed on the member's own id and on its linked external ids, and nobody
// else's.
func TestMemberDetailActivity(t *testing.T) {
	ctx := context.Background()
	ts, st := newTestServer(t)

	m := &domain.Member{FirstName: "Jane", LastName: "Smith", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive, WixMemberID: "wix-jane", UnifiUserID: "unifi-jane"}
	other := &domain.Member{FirstName: "Other", LastName: "Person", ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive}
	for _, mm := range []*domain.Member{m, other} {
		if err := st.Upsert(ctx, mm); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range []domain.AuditEntry{
		{Actor: "admin", Action: "link.apply", TargetID: "wix-jane", Detail: "linked Wix member Jane"},
		{Actor: "admin", Action: "unmatched.restore", TargetID: "unifi-jane", Detail: "restored Jane's door user"},
		{Actor: reconcile.AuditActor, Action: "member.fix_unifi_policy", TargetID: m.ID, Detail: "fixed Jane's policy"},
		{Actor: reconcile.AuditActor, Action: "member.deprovision_failed", TargetID: m.ID, Detail: "suspend Jane failed"},
		{Actor: "admin", Action: "member.edit", TargetID: other.ID, Detail: "edited Other"},
		{Actor: "admin", Action: "plan.reconcile", Detail: "triggered a full sync pass"},
	} {
		if err := st.RecordAuditEntry(ctx, e); err != nil {
			t.Fatal(err)
		}
	}

	code, body := getBody(t, ts.URL, "/members/"+m.ID)
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if !strings.Contains(body, "<h2>Activity</h2>") {
		t.Fatalf("no Activity section; body:\n%s", body)
	}
	// Newest first.
	order := []string{"suspend Jane failed", "fixed Jane&#39;s policy", "restored Jane&#39;s door user", "linked Wix member Jane"}
	last := -1
	for _, want := range order {
		i := strings.Index(body, want)
		if i < 0 {
			t.Fatalf("Activity lacks %q; body:\n%s", want, body)
		}
		if i < last {
			t.Errorf("%q is out of order (want newest first)", want)
		}
		last = i
	}
	for _, unwanted := range []string{"edited Other", "triggered a full sync pass"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("Activity shows another row: %q", unwanted)
		}
	}
	if !strings.Contains(body, ">sync pass<") || !strings.Contains(body, ">failed<") {
		t.Errorf("Activity lacks the sync pass actor badge or the failed badge; body:\n%s", body)
	}
	if strings.Contains(body, "show all →") {
		t.Errorf("show all link with only 4 rows")
	}

	code, body = getBody(t, ts.URL, "/members/"+other.ID)
	if code != http.StatusOK || !strings.Contains(body, "edited Other") || strings.Contains(body, "linked Wix member Jane") {
		t.Errorf("other member's Activity is wrong (status %d); body:\n%s", code, body)
	}
}

// TestMemberDetailActivityCapAndShowAll: past memberActivityLimit rows the
// member page shows the newest ones and links to /audit?member=, which lists
// them all.
func TestMemberDetailActivityCapAndShowAll(t *testing.T) {
	ctx := context.Background()
	ts, st := newTestServer(t)

	m := &domain.Member{FirstName: "Jane", LastName: "Smith", ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive}
	other := &domain.Member{FirstName: "Other", LastName: "Person", ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive}
	for _, mm := range []*domain.Member{m, other} {
		if err := st.Upsert(ctx, mm); err != nil {
			t.Fatal(err)
		}
	}
	n := memberActivityLimit + 3
	for i := 1; i <= n; i++ {
		if err := st.RecordAuditEntry(ctx, domain.AuditEntry{Actor: "admin", Action: "member.edit", TargetID: m.ID,
			Detail: fmt.Sprintf("edit number %03d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.RecordAuditEntry(ctx, domain.AuditEntry{Actor: "admin", Action: "member.edit", TargetID: other.ID, Detail: "edited Other"}); err != nil {
		t.Fatal(err)
	}

	_, body := getBody(t, ts.URL, "/members/"+m.ID)
	if got := strings.Count(body, "edit number "); got != memberActivityLimit {
		t.Errorf("member page shows %d rows, want %d", got, memberActivityLimit)
	}
	if !strings.Contains(body, fmt.Sprintf("edit number %03d", n)) || strings.Contains(body, "edit number 001") {
		t.Errorf("member page should show the newest rows")
	}
	showAll := `href="/audit?member=` + url.QueryEscape(m.ID) + `"`
	if !strings.Contains(body, showAll) {
		t.Fatalf("no show all link %s; body:\n%s", showAll, body)
	}

	code, body := getBody(t, ts.URL, "/audit?member="+url.QueryEscape(m.ID))
	if code != http.StatusOK {
		t.Fatalf("/audit?member= status = %d", code)
	}
	if got := strings.Count(body, "edit number "); got != n {
		t.Errorf("/audit?member= shows %d rows, want %d", got, n)
	}
	if strings.Contains(body, "edited Other") {
		t.Errorf("/audit?member= shows another member's row")
	}
	if !strings.Contains(body, "Audit log: Jane Smith") {
		t.Errorf("/audit?member= doesn't name the member; body:\n%s", body)
	}

	if code, _ := getBody(t, ts.URL, "/audit?member=no-such-member"); code != http.StatusNotFound {
		t.Errorf("/audit?member=<unknown> status = %d, want 404", code)
	}
}
