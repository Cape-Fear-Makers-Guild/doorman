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

func TestHandleLinkExistingForm_Success(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	sponsor := seedWixMember(t, st)
	manual := seedManualMember(t, st, domain.StatusMemberActive)

	status, body := getBody(t, ts.URL, "/members/"+sponsor.ID+"/link-existing")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if !strings.Contains(body, sponsor.FirstName+" "+sponsor.LastName) {
		t.Errorf("form should mention the sponsor's name; body:\n%s", body)
	}
	if !strings.Contains(body, `action="/members/`+sponsor.ID+`/link-existing"`) {
		t.Errorf("form should post back to the sponsor-scoped route; body:\n%s", body)
	}
	if !strings.Contains(body, manual.FirstName+" "+manual.LastName) {
		t.Errorf("form should list the manual member as a candidate; body:\n%s", body)
	}
}

func TestHandleLinkExistingForm_ExcludesWixAndFamilyMembers(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	sponsor := seedWixMember(t, st)
	otherWix := &domain.Member{
		WixMemberID: "wix-2", GoogleEmail: "other-wix@cfmakers.com",
		FirstName: "Owen", LastName: "OtherWix",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive,
	}
	if err := st.Upsert(t.Context(), otherWix); err != nil {
		t.Fatal(err)
	}
	dep := seedFamilyMember(t, st, sponsor.ID, domain.StatusMemberActive)

	_, body := getBody(t, ts.URL, "/members/"+sponsor.ID+"/link-existing")
	if strings.Contains(body, otherWix.FirstName+" "+otherWix.LastName) {
		t.Error("another Wix member should not be offered as a link candidate")
	}
	if strings.Contains(body, dep.FirstName+" "+dep.LastName) {
		t.Error("an existing family dependent should not be offered as a link candidate")
	}
}

func TestHandleLinkExistingForm_IncludesLapsedWixMember(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	sponsor := seedWixMember(t, st)
	lapsed := &domain.Member{
		WixMemberID: "wix-lapsed", GoogleEmail: "lapsed@cfmakers.com",
		FirstName: "Larry", LastName: "Lapsed",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberSuspended,
	}
	if err := st.Upsert(t.Context(), lapsed); err != nil {
		t.Fatal(err)
	}

	_, body := getBody(t, ts.URL, "/members/"+sponsor.ID+"/link-existing")
	if !strings.Contains(body, lapsed.FirstName+" "+lapsed.LastName) {
		t.Errorf("form should offer a non-entitled Wix member as a candidate; body:\n%s", body)
	}
}

func TestHandleLinkExistingForm_ExcludesAlreadySponsoredWixMember(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	sponsor := seedWixMember(t, st)
	otherSponsor := &domain.Member{
		WixMemberID: "wix-other-sponsor", GoogleEmail: "other-sponsor@cfmakers.com",
		FirstName: "Other", LastName: "Sponsor",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive,
	}
	if err := st.Upsert(t.Context(), otherSponsor); err != nil {
		t.Fatal(err)
	}
	// Suspended (so it'd otherwise qualify) but already has a sponsor fallback.
	alreadyLinked := &domain.Member{
		WixMemberID: "wix-already-linked", SponsorID: otherSponsor.ID, GoogleEmail: "linked@cfmakers.com",
		FirstName: "Al", LastName: "Ready",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberSuspended,
	}
	if err := st.Upsert(t.Context(), alreadyLinked); err != nil {
		t.Fatal(err)
	}

	_, body := getBody(t, ts.URL, "/members/"+sponsor.ID+"/link-existing")
	if strings.Contains(body, alreadyLinked.FirstName+" "+alreadyLinked.LastName) {
		t.Error("a Wix member already linked to a sponsor should not be offered again")
	}
}

func TestHandleLinkExistingForm_RejectsNonWixSponsor(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	m := seedManualMember(t, st, domain.StatusMemberActive)

	status, _ := getBody(t, ts.URL, "/members/"+m.ID+"/link-existing")
	if status != http.StatusForbidden {
		t.Errorf("status = %d, want 403", status)
	}
}

func TestHandleLinkExistingForm_NilReconciler(t *testing.T) {
	ts, st := newTestServer(t)
	sponsor := seedWixMember(t, st)

	status, _ := getBody(t, ts.URL, "/members/"+sponsor.ID+"/link-existing")
	if status != http.StatusNotFound {
		t.Errorf("status = %d, want 404 (dashboard-only mode)", status)
	}
}

func TestHandleLinkExistingSubmit_Success(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	sponsor := seedWixMember(t, st)
	manual := seedManualMember(t, st, domain.StatusMemberActive)

	status, _ := postForm(t, ts.URL, "/members/"+sponsor.ID+"/link-existing", url.Values{"member_id": {manual.ID}})
	if status != http.StatusOK {
		// postForm follows redirects, landing on the sponsor page.
		t.Fatalf("status = %d, want 200 (after redirect)", status)
	}
	calls := fr.linkExistingCalls()
	if len(calls) != 1 {
		t.Fatalf("linkExistingCalls = %d, want 1", len(calls))
	}
	if calls[0].SponsorID != sponsor.ID || calls[0].MemberID != manual.ID {
		t.Errorf("LinkExistingDependent called with %+v", calls[0])
	}
	assertOneAudit(t, st, "member.link_existing_dependent", manual.ID, "admin")
}

func TestHandleLinkExistingSubmit_ValidationError(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	sponsor := seedWixMember(t, st)

	status, body := postForm(t, ts.URL, "/members/"+sponsor.ID+"/link-existing", url.Values{"member_id": {""}})
	if status != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", status)
	}
	if len(fr.linkExistingCalls()) != 0 {
		t.Error("LinkExistingDependent should not have been called")
	}
	if !strings.Contains(body, "pick a member to link") {
		t.Errorf("body missing validation message: %s", body)
	}
	assertNoAudit(t, st)
}

func TestHandleLinkExistingSubmit_BusyReconciler(t *testing.T) {
	fr := &fakeReconciler{linkExistingErr: reconcile.ErrLinkBusy}
	ts, st := newTestServerWith(t, fr)
	sponsor := seedWixMember(t, st)
	manual := seedManualMember(t, st, domain.StatusMemberActive)

	status, _ := postForm(t, ts.URL, "/members/"+sponsor.ID+"/link-existing", url.Values{"member_id": {manual.ID}})
	if status != http.StatusConflict {
		t.Errorf("status = %d, want 409", status)
	}
	assertNoAudit(t, st)
}

func TestHandleLinkExistingSubmit_RejectsNonWixSponsor(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	m := seedManualMember(t, st, domain.StatusMemberActive)

	status, _ := postForm(t, ts.URL, "/members/"+m.ID+"/link-existing", url.Values{"member_id": {"whatever"}})
	if status != http.StatusForbidden {
		t.Errorf("status = %d, want 403", status)
	}
	assertNoAudit(t, st)
}

func TestHandleLinkExistingSubmit_NilReconciler(t *testing.T) {
	ts, st := newTestServer(t)
	sponsor := seedWixMember(t, st)

	status, _ := postForm(t, ts.URL, "/members/"+sponsor.ID+"/link-existing", url.Values{"member_id": {"whatever"}})
	if status != http.StatusForbidden {
		t.Errorf("status = %d, want 403", status)
	}
}

func TestMemberPage_ShowsLinkExistingMemberButton_ForWixSponsor(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	sponsor := seedWixMember(t, st)

	status, body := getBody(t, ts.URL, "/members/"+sponsor.ID)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if !strings.Contains(body, ">Link existing member<") {
		t.Error("Wix sponsor's page should show the Link existing member button")
	}
	if !strings.Contains(body, `href="/members/`+sponsor.ID+`/link-existing"`) {
		t.Error("Link existing member button should link to the link-existing form")
	}
}

func TestMemberPage_HidesLinkExistingMemberButton_ForManualAndFamilyMembers(t *testing.T) {
	fr := &fakeReconciler{}
	ts, st := newTestServerWith(t, fr)
	manual := seedManualMember(t, st, domain.StatusMemberActive)
	sponsor := seedWixMember(t, st)
	dep := seedFamilyMember(t, st, sponsor.ID, domain.StatusMemberActive)

	_, manualBody := getBody(t, ts.URL, "/members/"+manual.ID)
	if strings.Contains(manualBody, ">Link existing member<") {
		t.Error("manual member page should not show Link existing member")
	}

	_, depBody := getBody(t, ts.URL, "/members/"+dep.ID)
	if strings.Contains(depBody, ">Link existing member<") {
		t.Error("family dependent's own page should not show Link existing member")
	}
}
