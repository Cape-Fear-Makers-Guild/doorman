// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
)

func TestHandleNewDependentForm_Success(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	sponsor := seedWixMember(t, st)

	status, body := getBody(t, ts.URL, "/members/"+sponsor.ID+"/new-dependent")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if !strings.Contains(body, sponsor.FirstName+" "+sponsor.LastName) {
		t.Errorf("form should mention the sponsor's name; body:\n%s", body)
	}
	if !strings.Contains(body, `action="/members/`+sponsor.ID+`/new-dependent"`) {
		t.Errorf("form should post back to the sponsor-scoped route; body:\n%s", body)
	}
}

func TestHandleNewDependentForm_RejectsNonWixSponsor(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	m := seedManualMember(t, st, domain.StatusMemberActive)

	status, _ := getBody(t, ts.URL, "/members/"+m.ID+"/new-dependent")
	if status != http.StatusForbidden {
		t.Errorf("status = %d, want 403", status)
	}
}

func TestHandleNewDependentForm_UnknownID(t *testing.T) {
	fr := &fakeReconciler{}
	ts, _ := newTestServerWith(t, fr)

	status, _ := getBody(t, ts.URL, "/members/does-not-exist/new-dependent")
	if status != http.StatusNotFound {
		t.Errorf("status = %d, want 404", status)
	}
}

func TestHandleNewDependentForm_NilReconciler(t *testing.T) {
	ts, st := newTestServer(t)
	sponsor := seedWixMember(t, st)

	status, _ := getBody(t, ts.URL, "/members/"+sponsor.ID+"/new-dependent")
	if status != http.StatusNotFound {
		t.Errorf("status = %d, want 404 (dashboard-only mode)", status)
	}
}

func TestHandleCreateFamilyDependent_Success(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	sponsor := seedWixMember(t, st)

	req, _ := http.NewRequest("POST", ts.URL+"/members/"+sponsor.ID+"/new-dependent", strings.NewReader(url.Values{
		"first": {"Kid"}, "last": {"Doe"}, "personal_email": {"kid@personal.com"},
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
	if loc := resp.Header.Get("Location"); loc != "/members/"+sponsor.ID {
		t.Errorf("Location = %q, want /members/%s (the sponsor's page)", loc, sponsor.ID)
	}
	calls := fr.dependentCalls()
	if len(calls) != 1 {
		t.Fatalf("dependentCalls = %d, want 1", len(calls))
	}
	got := calls[0]
	if got.SponsorID != sponsor.ID || got.First != "Kid" || got.Last != "Doe" ||
		got.PersonalEmail != "kid@personal.com" || !got.WithGoogle || !got.WithUnifi {
		t.Errorf("CreateFamilyDependent called with %+v", got)
	}
	assertOneAudit(t, st, "member.create_dependent", "new-dependent-id", "admin")
}

func TestHandleCreateFamilyDependent_ValidationError(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	sponsor := seedWixMember(t, st)

	status, body := postForm(t, ts.URL, "/members/"+sponsor.ID+"/new-dependent", url.Values{"first": {""}, "last": {"Doe"}})
	if status != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", status)
	}
	if len(fr.dependentCalls()) != 0 {
		t.Error("CreateFamilyDependent should not have been called")
	}
	if !strings.Contains(body, "first and last name are required") {
		t.Errorf("body missing validation message: %s", body)
	}
	assertNoAudit(t, st)
}

func TestHandleCreateFamilyDependent_BusyReconciler(t *testing.T) {
	fr := &fakeReconciler{dependentErr: reconcile.ErrLinkBusy}
	ts, st := newTestServerWith(t, fr)
	sponsor := seedWixMember(t, st)

	status, _ := postForm(t, ts.URL, "/members/"+sponsor.ID+"/new-dependent", url.Values{"first": {"Kid"}, "last": {"Doe"}})
	if status != http.StatusConflict {
		t.Errorf("status = %d, want 409", status)
	}
	assertNoAudit(t, st)
}

func TestHandleCreateFamilyDependent_RejectsNonWixSponsor(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	m := seedManualMember(t, st, domain.StatusMemberActive)

	status, _ := postForm(t, ts.URL, "/members/"+m.ID+"/new-dependent", url.Values{"first": {"Kid"}, "last": {"Doe"}})
	if status != http.StatusForbidden {
		t.Errorf("status = %d, want 403", status)
	}
	assertNoAudit(t, st)
}

func TestHandleCreateFamilyDependent_NilReconciler(t *testing.T) {
	ts, st := newTestServer(t)
	sponsor := seedWixMember(t, st)

	status, _ := postForm(t, ts.URL, "/members/"+sponsor.ID+"/new-dependent", url.Values{"first": {"Kid"}, "last": {"Doe"}})
	if status != http.StatusForbidden {
		t.Errorf("status = %d, want 403", status)
	}
}

func TestMemberPage_ShowsAddFamilyMemberButton_ForWixSponsor(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	sponsor := seedWixMember(t, st)

	status, body := getBody(t, ts.URL, "/members/"+sponsor.ID)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if !strings.Contains(body, ">Add family member<") {
		t.Error("Wix sponsor's page should show the Add family member button")
	}
	if !strings.Contains(body, `href="/members/`+sponsor.ID+`/new-dependent"`) {
		t.Error("Add family member button should link to the new-dependent form")
	}
}

func TestMemberPage_HidesAddFamilyMemberButton_ForManualAndFamilyMembers(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	manual := seedManualMember(t, st, domain.StatusMemberActive)
	sponsor := seedWixMember(t, st)
	dep := seedFamilyMember(t, st, sponsor.ID, domain.StatusMemberActive)

	_, manualBody := getBody(t, ts.URL, "/members/"+manual.ID)
	if strings.Contains(manualBody, ">Add family member<") {
		t.Error("manual member page should not show Add family member")
	}

	_, depBody := getBody(t, ts.URL, "/members/"+dep.ID)
	if strings.Contains(depBody, ">Add family member<") {
		t.Error("family dependent's own page should not show Add family member")
	}
}
