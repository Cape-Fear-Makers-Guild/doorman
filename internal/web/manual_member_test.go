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

func seedManualMember(t *testing.T, st *store.Memory, status string) *domain.Member {
	t.Helper()
	m := &domain.Member{
		GoogleEmail: "jdoe@cfmakers.com", GoogleUserID: "gid-1", UnifiUserID: "uid-1",
		FirstName: "Jane", LastName: "Doe", PersonalEmail: "jane@personal.com",
		ManagedBy: domain.ManagedByManual, Status: status,
	}
	if err := st.Upsert(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	return m
}

// assertOneAudit fails the test unless exactly one audit_log entry with the
// given action/target/actor was recorded.
func assertOneAudit(t *testing.T, st *store.Memory, action, targetID, actor string) {
	t.Helper()
	entries, err := st.ListAuditEntries(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("audit entries = %d, want 1: %+v", len(entries), entries)
	}
	e := entries[0]
	if e.Action != action || e.TargetID != targetID || e.Actor != actor {
		t.Errorf("audit entry = %+v, want action=%q target=%q actor=%q", e, action, targetID, actor)
	}
	if e.Detail == "" {
		t.Errorf("audit entry has no detail: %+v", e)
	}
}

// assertNoAudit fails the test if any audit_log entry was recorded — used
// after a rejected/failed mutation attempt.
func assertNoAudit(t *testing.T, st *store.Memory) {
	t.Helper()
	entries, err := st.ListAuditEntries(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("audit entries = %+v, want none", entries)
	}
}

func seedWixMember(t *testing.T, st *store.Memory) *domain.Member {
	t.Helper()
	m := &domain.Member{
		WixMemberID: "wix-1", GoogleEmail: "wix@cfmakers.com",
		FirstName: "Wanda", LastName: "Wix",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive,
	}
	if err := st.Upsert(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	return m
}

func seedFamilyMember(t *testing.T, st *store.Memory, sponsorID, status string) *domain.Member {
	t.Helper()
	m := &domain.Member{
		SponsorID: sponsorID, GoogleEmail: "kid@cfmakers.com",
		FirstName: "Kid", LastName: "Doe", PersonalEmail: "kid@personal.com",
		ManagedBy: domain.ManagedByFamily, Status: status,
	}
	if err := st.Upsert(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	return m
}

// --- create ---

func TestHandleCreateManualMember_Success(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)

	req, _ := http.NewRequest("POST", ts.URL+"/members/new", strings.NewReader(url.Values{
		"first": {"Jane"}, "last": {"Doe"}, "personal_email": {"jane@personal.com"}, "role": {" Intern "},
		"with_google": {"on"}, "with_unifi": {"on"},
	}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth("admin", "secret")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/members/new-member-id" {
		t.Errorf("Location = %q, want /members/new-member-id", loc)
	}
	calls := fr.createCalls()
	if len(calls) != 1 {
		t.Fatalf("createCalls = %d, want 1", len(calls))
	}
	got := calls[0]
	if got.First != "Jane" || got.Last != "Doe" || got.PersonalEmail != "jane@personal.com" || got.Role != "Intern" || !got.WithGoogle || !got.WithUnifi {
		t.Errorf("CreateManualMember called with %+v", got)
	}
	assertOneAudit(t, st, "member.create", "new-member-id", "admin")
}

func TestHandleCreateManualMember_ValidationError(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)

	status, body := postForm(t, ts.URL, "/members/new", url.Values{"first": {""}, "last": {"Doe"}})
	if status != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", status)
	}
	if len(fr.createCalls()) != 0 {
		t.Error("CreateManualMember should not have been called")
	}
	if !strings.Contains(body, "first and last name are required") {
		t.Errorf("body missing validation message: %s", body)
	}
	assertNoAudit(t, st)
}

func TestHandleCreateManualMember_BusyReconciler(t *testing.T) {
	fr := &fakeReconciler{createErr: reconcile.ErrBusy}
	ts, st := newTestServerWith(t, fr)

	status, _ := postForm(t, ts.URL, "/members/new", url.Values{"first": {"Jane"}, "last": {"Doe"}})
	if status != http.StatusConflict {
		t.Errorf("status = %d, want 409", status)
	}
	assertNoAudit(t, st)
}

func TestHandleCreateManualMember_NilReconciler(t *testing.T) {
	ts, _ := newTestServer(t)

	status, _ := postForm(t, ts.URL, "/members/new", url.Values{"first": {"Jane"}, "last": {"Doe"}})
	if status != http.StatusForbidden {
		t.Errorf("status = %d, want 403", status)
	}

	getStatus, _ := getBody(t, ts.URL, "/members/new")
	if getStatus != http.StatusNotFound {
		t.Errorf("GET /members/new without reconciler: status = %d, want 404", getStatus)
	}
}

// --- edit ---

func TestHandleUpdateManualMember_Success(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	m := seedManualMember(t, st, domain.StatusMemberActive)

	status, _ := postForm(t, ts.URL, "/members/"+m.ID+"/edit", url.Values{
		"first": {"Janet"}, "last": {"Doerson"}, "personal_email": {"janet@personal.com"}, "role": {"Wired Wizard mentor"},
	})
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	calls := fr.updateCalls()
	if len(calls) != 1 || calls[0].ID != m.ID || calls[0].Opt.First != "Janet" || calls[0].Opt.Role != "Wired Wizard mentor" {
		t.Errorf("updateCalls = %+v", calls)
	}
	assertOneAudit(t, st, "member.edit", m.ID, "admin")
}

func TestHandleEditMemberForm_RejectsNonManual(t *testing.T) {
	// The GET form still pre-checks against the real store (see
	// handleEditMemberForm), so a Wix row 403s before any op runs. POST no
	// longer pre-checks — reconcile.Engine.UpdateManual enforces the rule via
	// domain.Allow — so the fake stands in for that rejection here.
	fr := &fakeReconciler{updateErr: fmt.Errorf("%w: member is not manually or family managed", domain.ErrNotAllowed)}
	ts, st := newTestServerWith(t, fr)
	m := seedWixMember(t, st)

	status, _ := getBody(t, ts.URL, "/members/"+m.ID+"/edit")
	if status != http.StatusForbidden {
		t.Errorf("GET edit form for Wix member: status = %d, want 403", status)
	}

	postStatus, _ := postForm(t, ts.URL, "/members/"+m.ID+"/edit", url.Values{"first": {"X"}, "last": {"Y"}})
	if postStatus != http.StatusForbidden {
		t.Errorf("POST edit for Wix member: status = %d, want 403", postStatus)
	}
}

func TestHandleUpdateManualMember_WorksForFamilyMember(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	sponsor := seedWixMember(t, st)
	dep := seedFamilyMember(t, st, sponsor.ID, domain.StatusMemberActive)

	status, _ := postForm(t, ts.URL, "/members/"+dep.ID+"/edit", url.Values{
		"first": {"Kiddo"}, "last": {"Doe"}, "personal_email": {"kiddo@personal.com"},
	})
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	calls := fr.updateCalls()
	if len(calls) != 1 || calls[0].ID != dep.ID || calls[0].Opt.First != "Kiddo" {
		t.Errorf("updateCalls = %+v", calls)
	}
	assertOneAudit(t, st, "member.edit", dep.ID, "admin")
}

func TestHandleEditMemberForm_UnknownID(t *testing.T) {
	fr := &fakeReconciler{}
	ts, _ := newTestServerWith(t, fr)

	status, _ := getBody(t, ts.URL, "/members/does-not-exist/edit")
	if status != http.StatusNotFound {
		t.Errorf("status = %d, want 404", status)
	}
}

// --- deprovision / reactivate / delete ---

func TestHandleDeprovisionManualMember_LeavesRowInPlace(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	m := seedManualMember(t, st, domain.StatusMemberActive)

	status, _ := postForm(t, ts.URL, "/members/"+m.ID+"/deprovision", nil)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if calls := fr.deprovisionCalls(); len(calls) != 1 || calls[0] != m.ID {
		t.Errorf("deprovisions = %v, want [%s]", calls, m.ID)
	}
	// Deprovision doesn't touch the store row itself in this fake — that's the
	// engine's job (see reconcile.DeprovisionManual, tested separately). Here we
	// only verify the handler routed to the right id and didn't delete anything.
	if _, err := st.GetByID(context.Background(), m.ID); err != nil {
		t.Errorf("row should still exist after deprovision: %v", err)
	}
	assertOneAudit(t, st, "member.deprovision", m.ID, "admin")
}

func TestHandleReactivateManualMember(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	m := seedManualMember(t, st, domain.StatusMemberSuspended)

	status, _ := postForm(t, ts.URL, "/members/"+m.ID+"/reactivate", nil)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if calls := fr.reactivateCalls(); len(calls) != 1 || calls[0] != m.ID {
		t.Errorf("reactivates = %v, want [%s]", calls, m.ID)
	}
	assertOneAudit(t, st, "member.reactivate", m.ID, "admin")
}

func TestHandleDeleteManualMember_RemovesRowAndRedirectsToList(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	m := seedManualMember(t, st, domain.StatusMemberActive)

	req, _ := http.NewRequest("POST", ts.URL+"/members/"+m.ID+"/delete", nil)
	req.SetBasicAuth("admin", "secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(resp.Request.URL.Path, "/members") || resp.Request.URL.Path == "/members/"+m.ID {
		t.Errorf("expected redirect to /members, landed on %s", resp.Request.URL.Path)
	}
	if calls := fr.deleteCalls(); len(calls) != 1 || calls[0] != m.ID {
		t.Errorf("deletes = %v, want [%s]", calls, m.ID)
	}
	// DeleteManualMember is a fake here (doesn't touch st), but the handler must
	// still have found+authorized the manual row before calling it.
	assertOneAudit(t, st, "member.delete", m.ID, "admin")
}

func TestHandleDeleteManualMember_WorksForFamilyMember(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	sponsor := seedWixMember(t, st)
	dep := seedFamilyMember(t, st, sponsor.ID, domain.StatusMemberActive)

	status, _ := postForm(t, ts.URL, "/members/"+dep.ID+"/delete", nil)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if calls := fr.deleteCalls(); len(calls) != 1 || calls[0] != dep.ID {
		t.Errorf("deletes = %v, want [%s]", calls, dep.ID)
	}
	assertOneAudit(t, st, "member.delete", dep.ID, "admin")
}

func TestHandleDeprovisionReactivateManualMember_RejectFamilyMember(t *testing.T) {
	// Neither op is pre-checked in web anymore — reconcile.Engine enforces the
	// manual-only rule via domain.Allow — so the fake stands in for it here.
	notAllowed := fmt.Errorf("%w: member is not manually managed", domain.ErrNotAllowed)
	fr := &fakeReconciler{deprovErr: notAllowed, reactivErr: notAllowed}
	ts, st := newTestServerWith(t, fr)
	sponsor := seedWixMember(t, st)
	dep := seedFamilyMember(t, st, sponsor.ID, domain.StatusMemberActive)

	for _, action := range []string{"deprovision", "reactivate"} {
		status, _ := postForm(t, ts.URL, "/members/"+dep.ID+"/"+action, nil)
		if status != http.StatusForbidden {
			t.Errorf("%s on family member: status = %d, want 403", action, status)
		}
	}
}

func TestHandleResendWelcomeManualMember(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	m := seedManualMember(t, st, domain.StatusMemberActive)

	status, _ := postForm(t, ts.URL, "/members/"+m.ID+"/resend-welcome", nil)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if calls := fr.resendCalls(); len(calls) != 1 || calls[0] != m.ID {
		t.Errorf("resends = %v, want [%s]", calls, m.ID)
	}
	assertOneAudit(t, st, "member.resend_welcome", m.ID, "admin")
}

func TestHandleResendWelcomeMember_WorksForWixMember(t *testing.T) {
	// Unlike deprovision/reactivate/delete, resend-welcome isn't manual-only.
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	m := seedWixMember(t, st)

	status, _ := postForm(t, ts.URL, "/members/"+m.ID+"/resend-welcome", nil)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if calls := fr.resendCalls(); len(calls) != 1 || calls[0] != m.ID {
		t.Errorf("resends = %v, want [%s]", calls, m.ID)
	}
	assertOneAudit(t, st, "member.resend_welcome", m.ID, "admin")
}

func TestHandleResendWelcomeMember_UnknownID(t *testing.T) {
	fr := &fakeReconciler{}
	ts, _ := newTestServerWith(t, fr)

	status, _ := postForm(t, ts.URL, "/members/nope/resend-welcome", nil)
	if status != http.StatusNotFound {
		t.Errorf("status = %d, want 404", status)
	}
}

func TestHandleManualMemberActions_RejectNonManual(t *testing.T) {
	// None of these are pre-checked in web anymore — reconcile.Engine enforces
	// the managed_by rule via domain.Allow — so the fake stands in for it here.
	notAllowed := fmt.Errorf("%w: member is not manually managed", domain.ErrNotAllowed)
	fr := &fakeReconciler{deprovErr: notAllowed, reactivErr: notAllowed, deleteErr: notAllowed}
	ts, st := newTestServerWith(t, fr)
	m := seedWixMember(t, st)

	for _, action := range []string{"deprovision", "reactivate", "delete"} {
		status, _ := postForm(t, ts.URL, "/members/"+m.ID+"/"+action, nil)
		if status != http.StatusForbidden {
			t.Errorf("%s on Wix member: status = %d, want 403", action, status)
		}
	}
}

func TestHandleManualMemberActions_BusyReconciler(t *testing.T) {
	fr := &fakeReconciler{deprovErr: reconcile.ErrBusy}
	ts, st := newTestServerWith(t, fr)
	m := seedManualMember(t, st, domain.StatusMemberActive)

	status, _ := postForm(t, ts.URL, "/members/"+m.ID+"/deprovision", nil)
	if status != http.StatusConflict {
		t.Errorf("status = %d, want 409", status)
	}
	assertNoAudit(t, st)
}

func TestHandleResendWelcomeManualMember_BusyReconciler(t *testing.T) {
	fr := &fakeReconciler{resendErr: reconcile.ErrBusy}
	ts, st := newTestServerWith(t, fr)
	m := seedManualMember(t, st, domain.StatusMemberActive)

	status, _ := postForm(t, ts.URL, "/members/"+m.ID+"/resend-welcome", nil)
	if status != http.StatusConflict {
		t.Errorf("status = %d, want 409", status)
	}
	assertNoAudit(t, st)
}

func TestHandleManualMemberActions_NilReconciler(t *testing.T) {
	ts, st := newTestServer(t)
	m := seedManualMember(t, st, domain.StatusMemberActive)

	for _, action := range []string{"deprovision", "reactivate", "delete", "resend-welcome"} {
		status, _ := postForm(t, ts.URL, "/members/"+m.ID+"/"+action, nil)
		if status != http.StatusForbidden {
			t.Errorf("%s without reconciler: status = %d, want 403", action, status)
		}
	}
}

// --- member detail page renders the right actions ---

func TestMemberPage_ShowsActionsOnlyWhenWritable(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	active := seedManualMember(t, st, domain.StatusMemberActive)

	status, body := getBody(t, ts.URL, "/members/"+active.ID)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	for _, want := range []string{">Edit<", ">Deprovision<", ">Delete<"} {
		if !strings.Contains(body, want) {
			t.Errorf("active manual member page missing %q", want)
		}
	}
	if strings.Contains(body, ">Reactivate<") {
		t.Error("active member should not show Reactivate")
	}
	// No snapshot saved for this member, so GoogleExists is false — resend
	// welcome has nothing to reset and shouldn't render.
	if strings.Contains(body, ">Resend welcome email<") {
		t.Error("member with no Google account should not show Resend welcome email")
	}

	// dashboard-only mode: no reconciler, so no action buttons at all.
	roTS, roSt := newTestServer(t)
	m2 := seedManualMember(t, roSt, domain.StatusMemberActive)
	_, roBody := getBody(t, roTS.URL, "/members/"+m2.ID)
	for _, unwanted := range []string{">Edit<", ">Deprovision<", ">Delete<"} {
		if strings.Contains(roBody, unwanted) {
			t.Errorf("dashboard-only member page must not show %q", unwanted)
		}
	}
}

func TestMemberPage_FamilyMemberShowsEditAndDeleteButNotDeprovisionReactivate(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	sponsor := seedWixMember(t, st)
	dep := seedFamilyMember(t, st, sponsor.ID, domain.StatusMemberActive)

	status, body := getBody(t, ts.URL, "/members/"+dep.ID)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	for _, want := range []string{">Edit<", ">Delete<"} {
		if !strings.Contains(body, want) {
			t.Errorf("family member page missing %q", want)
		}
	}
	for _, unwanted := range []string{">Deprovision<", ">Reactivate<"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("family member page must not show %q", unwanted)
		}
	}
}

func TestMemberPage_ShowsResendWelcomeOnlyWhenGoogleAccountExists(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	m := seedManualMember(t, st, domain.StatusMemberActive)
	if err := st.SaveSnapshot(context.Background(), []domain.MemberStatus{
		{MemberID: m.ID, GoogleExists: true},
	}, nil); err != nil {
		t.Fatal(err)
	}

	status, body := getBody(t, ts.URL, "/members/"+m.ID)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if !strings.Contains(body, ">Resend welcome email<") {
		t.Error("member with a Google account should show Resend welcome email")
	}
}

func TestMemberPage_WixMemberShowsOnlyResendWelcome(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	m := seedWixMember(t, st)
	if err := st.SaveSnapshot(context.Background(), []domain.MemberStatus{
		{MemberID: m.ID, GoogleExists: true},
	}, nil); err != nil {
		t.Fatal(err)
	}

	status, body := getBody(t, ts.URL, "/members/"+m.ID)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if !strings.Contains(body, ">Resend welcome email<") {
		t.Error("Wix member with a Google account should show Resend welcome email")
	}
	for _, unwanted := range []string{">Edit<", ">Deprovision<", ">Reactivate<", ">Delete<"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("Wix member page must not show %q", unwanted)
		}
	}
}

// --- member detail page dependents section ---

func TestMemberPage_ShowsDependents(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	sponsor := seedWixMember(t, st)
	dep := seedFamilyMember(t, st, sponsor.ID, domain.StatusMemberActive)

	status, body := getBody(t, ts.URL, "/members/"+sponsor.ID)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if !strings.Contains(body, ">Dependents<") {
		t.Error("sponsor with a dependent should show a Dependents section")
	}
	if !strings.Contains(body, `href="/members/`+dep.ID+`"`) {
		t.Error("dependent link missing from body")
	}
	if !strings.Contains(body, ">Kid Doe<") {
		t.Error("dependent name missing from body")
	}
}

func TestMemberPage_HidesDependentsSectionWhenNone(t *testing.T) {
	ts, st := newTestServer(t)
	sponsor := seedWixMember(t, st)

	status, body := getBody(t, ts.URL, "/members/"+sponsor.ID)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if strings.Contains(body, ">Dependents<") {
		t.Error("sponsor with no dependents should not show a Dependents section")
	}
}

// A Wix-managed member linked to a sponsor as a fallback (LinkExistingDependent
// on a lapsed Wix member, not a manual one) must show up in the sponsor's
// Dependents section and carry its own Sponsor row — the same as a
// ManagedByFamily dependent — even though it keeps ManagedBy=wix.
func TestMemberPage_ShowsWixMemberWithSponsorFallbackAsDependent(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	sponsor := seedWixMember(t, st)
	fallback := &domain.Member{
		WixMemberID: "wix-fallback", SponsorID: sponsor.ID, GoogleEmail: "fallback@cfmakers.com",
		FirstName: "Fallback", LastName: "Wixer",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive,
	}
	if err := st.Upsert(t.Context(), fallback); err != nil {
		t.Fatal(err)
	}

	status, sponsorBody := getBody(t, ts.URL, "/members/"+sponsor.ID)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if !strings.Contains(sponsorBody, ">Dependents<") {
		t.Error("sponsor should show a Dependents section for a Wix member with a sponsor fallback")
	}
	if !strings.Contains(sponsorBody, `href="/members/`+fallback.ID+`"`) {
		t.Error("fallback member link missing from sponsor's body")
	}

	_, depBody := getBody(t, ts.URL, "/members/"+fallback.ID)
	if !strings.Contains(depBody, ">Sponsor<") {
		t.Error("Wix member with sponsor fallback should show a Sponsor row on its own page")
	}
	if !strings.Contains(depBody, `href="/members/`+sponsor.ID+`"`) {
		t.Error("sponsor link missing from fallback member's body")
	}
}

func TestMemberPage_FamilyMemberNeverShowsDependents(t *testing.T) {
	ts, st := newTestServer(t)
	sponsor := seedWixMember(t, st)
	dep := seedFamilyMember(t, st, sponsor.ID, domain.StatusMemberActive)

	status, body := getBody(t, ts.URL, "/members/"+dep.ID)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if strings.Contains(body, ">Dependents<") {
		t.Error("a family-managed member's own page should never show a Dependents section")
	}
}

func TestHandleEditMemberForm_PrefillsRoleAndSuggestsExisting(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	m := seedManualMember(t, st, domain.StatusMemberActive)
	m.Role = "Intern"
	if err := st.Upsert(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	other := &domain.Member{
		GoogleEmail: "bwiz@cfmakers.com", FirstName: "Bo", LastName: "Wiz", Role: "Wired Wizard mentor",
		ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive,
	}
	if err := st.Upsert(context.Background(), other); err != nil {
		t.Fatal(err)
	}

	status, body := getBody(t, ts.URL, "/members/"+m.ID+"/edit")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	for _, want := range []string{
		`name="role" value="Intern"`,
		`<option value="Intern">`,
		`<option value="Wired Wizard mentor">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("edit form missing %q", want)
		}
	}
}

func TestRoleSuggestions_DistinctCaseInsensitiveSorted(t *testing.T) {
	got := roleSuggestions([]*domain.Member{
		{Role: "mentor"}, {Role: ""}, {Role: "Intern"}, {Role: "intern"}, {Role: "Board"},
	})
	want := []string{"Board", "Intern", "mentor"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("roleSuggestions = %v, want %v", got, want)
	}
}

func TestMemberRows_ShowAndSearchRole(t *testing.T) {
	ts, st := newTestServerWith(t, &fakeReconciler{})
	m := seedManualMember(t, st, domain.StatusMemberActive)
	m.Role = "Wired Wizard mentor"
	if err := st.Upsert(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	seedWixMember(t, st)

	_, body := getBody(t, ts.URL, "/members")
	if !strings.Contains(body, `data-sort="Wired Wizard mentor"`) {
		t.Errorf("members table should show the role in the Plan column")
	}
	_, rows := getBody(t, ts.URL, "/members/rows?q=wizard")
	if !strings.Contains(rows, "Jane") || strings.Contains(rows, "Wanda") {
		t.Errorf("search by role should match only Jane; got %s", rows)
	}
}

func TestPlanCell(t *testing.T) {
	for _, tc := range []struct{ plan, role, want string }{
		{"", "", ""},
		{"", "Intern", "Intern"},
		{"Family", "", "Family"},
		{"Family", "Spouse", "Family · Spouse"},
	} {
		v := memberView{Member: &domain.Member{Role: tc.role}, Status: domain.MemberStatus{WixPlanName: tc.plan}}
		if got := planCell(v); got != tc.want {
			t.Errorf("planCell(%q, %q) = %q, want %q", tc.plan, tc.role, got, tc.want)
		}
	}
}
