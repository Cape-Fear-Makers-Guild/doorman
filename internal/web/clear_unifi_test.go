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
	"github.com/cfmakers/doorman/internal/store"
)

func seedStaleUnifi(t *testing.T, st *store.Memory, problems ...string) *domain.Member {
	t.Helper()
	m := &domain.Member{
		WixMemberID: "wix-stale", GoogleEmail: "owen@cfmakers.com", UnifiUserID: "uid-old",
		FirstName: "Owen", LastName: "Brandt", PersonalEmail: "owen@personal.com",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberSuspended,
	}
	ctx := context.Background()
	if err := st.Upsert(ctx, m); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSnapshot(ctx, []domain.MemberStatus{{MemberID: m.ID, Problems: problems}}, nil); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestHandleClearStaleUnifi(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	m := seedStaleUnifi(t, st, "stale_unifi_id")

	_, body := getBody(t, ts.URL, "/members/"+m.ID)
	if !strings.Contains(body, "/members/"+m.ID+"/clear-stale-unifi") {
		t.Fatalf("detail page missing Clear stale UniFi id button")
	}
	status, body := postForm(t, ts.URL, "/members/"+m.ID+"/clear-stale-unifi", nil)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200 after redirect", status)
	}
	if len(fr.clearUnifi) != 1 || fr.clearUnifi[0] != m.ID {
		t.Errorf("clearUnifi calls = %v, want [%s]", fr.clearUnifi, m.ID)
	}
	if got := fr.calls(); len(got) != 1 || got[0] {
		t.Errorf("triggers = %v, want one read-only check", got)
	}
	if !strings.Contains(body, "Cleared 1 stale UniFi id.") || !strings.Contains(body, "A check is running") {
		t.Errorf("member page missing the clear notice")
	}
	assertOneAudit(t, st, "member.clear_stale_unifi", m.ID, "admin")
}

// With a pass already in flight, no second one is started and the notice says
// the running pass will refresh the page.
func TestHandleClearStaleUnifi_PassAlreadyRunning(t *testing.T) {
	fr := &fakeReconciler{triggerNoop: true}
	ts, st := newTestServerWith(t, fr)
	m := seedStaleUnifi(t, st, "stale_unifi_id")

	_, body := postForm(t, ts.URL, "/members/"+m.ID+"/clear-stale-unifi", nil)
	if !strings.Contains(body, "A pass is already running") {
		t.Errorf("member page missing the already-running notice")
	}
}

func TestHandleClearStaleUnifi_ButtonOnlyWhenStale(t *testing.T) {
	ts, st := newTestServerWith(t, &fakeReconciler{})
	m := seedStaleUnifi(t, st, "unifi_inactive_drift")
	if _, body := getBody(t, ts.URL, "/members/"+m.ID); strings.Contains(body, "clear-stale-unifi") {
		t.Errorf("button shown for a member without stale_unifi_id")
	}
}

func TestHandleClearStaleUnifi_NotStaleIsConflict(t *testing.T) {
	fr := &fakeReconciler{clearUnifiErr: fmt.Errorf("member x: %w", reconcile.ErrUnifiIDNotStale)}
	ts, st := newTestServerWith(t, fr)
	m := seedStaleUnifi(t, st, "stale_unifi_id")

	if status, _ := postForm(t, ts.URL, "/members/"+m.ID+"/clear-stale-unifi", nil); status != http.StatusConflict {
		t.Errorf("status = %d, want 409", status)
	}
	assertNoAudit(t, st)
}

func TestClearStaleUnifiConfirm(t *testing.T) {
	base := domain.Member{FirstName: "Owen", LastName: "Brandt", PersonalEmail: "owen@personal.com", UnifiUserID: "u"}
	for _, tc := range []struct {
		name string
		edit func(m *domain.Member)
		want string
	}{
		{"suspended wix", func(m *domain.Member) { m.ManagedBy, m.Status = domain.ManagedByWix, domain.StatusMemberSuspended }, "If they're reactivated, they get a door user: the existing one with owen@personal.com"},
		{"active wix", func(m *domain.Member) { m.ManagedBy, m.Status = domain.ManagedByWix, domain.StatusMemberActive }, "On the next sync pass"},
		{"active manual", func(m *domain.Member) { m.ManagedBy, m.Status = domain.ManagedByManual, domain.StatusMemberActive }, "Deprovision and then Reactivate"},
		{"active family", func(m *domain.Member) { m.ManagedBy, m.Status = domain.ManagedByFamily, domain.StatusMemberActive }, "Links page"},
	} {
		m := base
		tc.edit(&m)
		if got := clearStaleUnifiConfirm(memberView{Member: &m}); !strings.Contains(got, tc.want) {
			t.Errorf("%s: confirm = %q, want it to contain %q", tc.name, got, tc.want)
		}
	}
}

func TestHandleClearAllStaleUnifi(t *testing.T) {
	ctx := context.Background()
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	a := &domain.Member{WixMemberID: "w-a", UnifiUserID: "uid-a", FirstName: "Ann", LastName: "A", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberSuspended}
	b := &domain.Member{WixMemberID: "w-b", UnifiUserID: "uid-b", FirstName: "Bo", LastName: "B", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive}
	for _, m := range []*domain.Member{a, b} {
		if err := st.Upsert(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SaveSnapshot(ctx, []domain.MemberStatus{
		{MemberID: a.ID, Problems: []string{"stale_unifi_id"}},
		{MemberID: b.ID, Problems: []string{"stale_unifi_id"}},
	}, nil); err != nil {
		t.Fatal(err)
	}

	_, body := getBody(t, ts.URL, "/problems")
	if !strings.Contains(body, `action="/problems/clear-stale-unifi"`) {
		t.Fatal("Problems page missing Clear all stale UniFi ids")
	}
	for _, want := range []string{"1 suspended", "1 active on their own Wix plan", "<th>Status</th>",
		`badge-bad">suspended`, `badge-ok">active`} {
		if !strings.Contains(body, want) {
			t.Errorf("confirm text missing %q", want)
		}
	}

	fr.clearManyResult = reconcile.ClearStaleUnifiResult{Cleared: []*domain.Member{a}, Skipped: 1}
	form := url.Values{"member_id": {a.ID, b.ID}}
	status, body := postForm(t, ts.URL, "/problems/clear-stale-unifi", form)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200 after redirect", status)
	}
	if !strings.Contains(body, "Cleared 1 stale UniFi id. Skipped 1") {
		t.Errorf("Problems page missing the clear notice")
	}
	if len(fr.clearUnifiMany) != 1 || len(fr.clearUnifiMany[0]) != 2 {
		t.Errorf("bulk calls = %v, want one with both ids", fr.clearUnifiMany)
	}
	assertOneAudit(t, st, "member.clear_stale_unifi_bulk", a.ID, "admin")
	if got := fr.calls(); len(got) != 1 || got[0] {
		t.Errorf("triggers = %v, want one read-only check", got)
	}
}

// When every member was skipped nothing changed, so no check is started.
func TestHandleClearAllStaleUnifi_NothingClearedNoCheck(t *testing.T) {
	fr := &fakeReconciler{clearManyResult: reconcile.ClearStaleUnifiResult{Skipped: 2}}
	ts, _ := newTestServerWith(t, fr)

	_, body := postForm(t, ts.URL, "/problems/clear-stale-unifi", url.Values{"member_id": {"a", "b"}})
	if got := fr.calls(); len(got) != 0 {
		t.Errorf("triggers = %v, want none", got)
	}
	if !strings.Contains(body, "Cleared 0 stale UniFi ids. Skipped 2") {
		t.Errorf("Problems page missing the skipped notice")
	}
}

func TestHandleClearAllStaleUnifi_ReadOnlyHasNoButton(t *testing.T) {
	ts, st := newTestServer(t)
	seedStaleUnifi(t, st, "stale_unifi_id")
	if _, body := getBody(t, ts.URL, "/problems"); strings.Contains(body, "clear-stale-unifi") {
		t.Error("read-only dashboard shows Clear all")
	}
	if status, _ := postForm(t, ts.URL, "/problems/clear-stale-unifi", url.Values{"member_id": {"x"}}); status != http.StatusForbidden {
		t.Errorf("status = %d, want 403", status)
	}
}
