// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/link"
	"github.com/cfmakers/doorman/internal/store"
)

// seedLinkable writes the snapshot behind one email-match proposal (Jane, whose
// addresses agree everywhere) and one name-match proposal (Chris, whose door
// account carries a different address).
func seedLinkable(t *testing.T, st *store.Memory) {
	t.Helper()
	now := time.Now()
	entries := []domain.UnmatchedEntry{
		{Source: "wix", Problem: "entitled_not_provisioned", ExternalID: "wix-jane",
			Label: "Jane Doe", FirstName: "Jane", LastName: "Doe",
			Email: "jane.doe@example.com", Detail: "Maker", SnapshotAt: now},
		{Source: "google", Problem: "orphan_account", ExternalID: "g-jane",
			Label: "Jane Doe", FirstName: "Jane", LastName: "Doe",
			Email: "jane.doe@example.com", SnapshotAt: now},

		{Source: "wix", Problem: "entitled_not_provisioned", ExternalID: "wix-chris",
			Label: "Chris Ray", FirstName: "Chris", LastName: "Ray",
			Email: "chris.ray@example.com", Detail: "Maker", SnapshotAt: now},
		{Source: "unifi", Problem: "orphan_active_door", ExternalID: "u-chris",
			Label: "Chris Ray", FirstName: "Chris", LastName: "Ray",
			Email: "cray@old-address.example", SnapshotAt: now},
	}
	if err := st.SaveSnapshot(context.Background(), nil, entries); err != nil {
		t.Fatal(err)
	}
}

// candidateID recomputes a proposal's id the way the handler does, so a test can
// post one without scraping the HTML.
func candidateIDFor(t *testing.T, st *store.Memory, wixID string) string {
	t.Helper()
	entries, err := st.ListUnmatched(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range link.Propose(entries) {
		if c.Wix.ExternalID == wixID {
			return c.ID
		}
	}
	t.Fatalf("no proposal for %s", wixID)
	return ""
}

func postForm(t *testing.T, tsURL, path string, form url.Values) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", tsURL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth("admin", "secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func TestHandleLinks_RendersBothTiers(t *testing.T) {
	fr := &fakeReconciler{}
	fr.linkApply.Store(true)
	ts, st := newTestServerWith(t, fr)
	seedLinkable(t, st)

	status, body := getBody(t, ts.URL, "/links")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	for _, want := range []string{"Email matches (1)", "Name matches (1)", "Jane Doe", "Chris Ray",
		"email → chris.ray@example.com"} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q", want)
		}
	}
}

func TestHandleLinks_FlagsCanceledWixCandidateForDeactivation(t *testing.T) {
	fr := &fakeReconciler{}
	fr.linkApply.Store(true)
	ts, st := newTestServerWith(t, fr)

	now := time.Now()
	entries := []domain.UnmatchedEntry{
		{Source: "wix", Problem: "wix_canceled_unlinked", ExternalID: "wix-lapsed",
			Label: "Lapsed Member", FirstName: "Lapsed", LastName: "Member",
			Email: "lapsed@example.com", Detail: "Maker", SnapshotAt: now},
		{Source: "unifi", Problem: "orphan_active_door", ExternalID: "u-lapsed",
			Label: "Lapsed Member", FirstName: "Lapsed", LastName: "Member",
			Email: "lapsed@example.com", SnapshotAt: now},
	}
	if err := st.SaveSnapshot(context.Background(), nil, entries); err != nil {
		t.Fatal(err)
	}

	status, body := getBody(t, ts.URL, "/links")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	for _, want := range []string{"Lapsed Member", "will deactivate", "canceled"} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q; body:\n%s", want, body)
		}
	}
	if strings.Contains(body, "already canceled") {
		t.Error("door user is still active — should show 'will deactivate', not 'already canceled'")
	}
}

// A canceled Wix buyer matched to a door user that's already deactivated is a
// no-op link: each side shows its own status badge, but the confirm area gets
// no "will deactivate"/"will reactivate" badge since nothing is pending.
func TestHandleLinks_CanceledAndAlreadySuspendedIsANoopLink(t *testing.T) {
	fr := &fakeReconciler{}
	fr.linkApply.Store(true)
	ts, st := newTestServerWith(t, fr)

	now := time.Now()
	entries := []domain.UnmatchedEntry{
		{Source: "wix", Problem: "wix_canceled_unlinked", ExternalID: "wix-gone",
			Label: "Gone Member", FirstName: "Gone", LastName: "Member",
			Email: "gone@example.com", Detail: "Maker", SnapshotAt: now},
		{Source: "unifi", Problem: "orphan_inactive_door", ExternalID: "u-gone",
			Label: "Gone Member", FirstName: "Gone", LastName: "Member",
			Email: "gone@example.com", SnapshotAt: now},
	}
	if err := st.SaveSnapshot(context.Background(), nil, entries); err != nil {
		t.Fatal(err)
	}

	status, body := getBody(t, ts.URL, "/links")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	for _, want := range []string{"Gone Member", "badge-warn\">canceled", "badge-warn\">deactivated"} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q; body:\n%s", want, body)
		}
	}
	if strings.Contains(body, "will deactivate") || strings.Contains(body, "will reactivate") {
		t.Error("a canceled buyer already matched to a deactivated door user has nothing pending")
	}
}

// Linking an entitled member to a deactivated door user is a local-only
// operation now — doorman no longer reactivates UniFi as part of a link, so
// this candidate needs no apply-mode gating or reactivation badge. The
// reconcile loop restores door access on its own once the row is entitled and
// active.
func TestHandleLinks_DeactivatedUnifiCandidateNeedsNoApply(t *testing.T) {
	fr := &fakeReconciler{}
	fr.linkApply.Store(false)
	ts, st := newTestServerWith(t, fr)

	now := time.Now()
	entries := []domain.UnmatchedEntry{
		{Source: "wix", Problem: "entitled_not_provisioned", ExternalID: "wix-resub",
			Label: "Resub Member", FirstName: "Resub", LastName: "Member",
			Email: "resub@example.com", Detail: "Maker", SnapshotAt: now},
		{Source: "unifi", Problem: "orphan_inactive_door", ExternalID: "u-resub",
			Label: "Resub Member", FirstName: "Resub", LastName: "Member",
			Email: "resub@example.com", SnapshotAt: now},
	}
	if err := st.SaveSnapshot(context.Background(), nil, entries); err != nil {
		t.Fatal(err)
	}

	status, body := getBody(t, ts.URL, "/links")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if !strings.Contains(body, "Resub Member") {
		t.Errorf("body missing %q; body:\n%s", "Resub Member", body)
	}
	if strings.Contains(body, "will reactivate") {
		t.Error("body should not advertise a reactivation that no longer happens")
	}
	if strings.Contains(body, `disabled title="needs apply mode"`) {
		t.Error("linking a deactivated door user should not require apply mode")
	}
}

func TestHandleLinks_HidesAlreadyLinkedEntries(t *testing.T) {
	ctx := context.Background()
	fr := &fakeReconciler{}
	fr.linkApply.Store(true)
	ts, st := newTestServerWith(t, fr)
	seedLinkable(t, st)

	// Jane has since been linked; the snapshot won't catch up until the next pass,
	// so the page has to drop her proposal itself.
	if err := st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-jane", GoogleEmail: "jane.doe@example.com", GoogleUserID: "g-jane",
		FirstName: "Jane", LastName: "Doe", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive, WelcomeSent: true,
	}); err != nil {
		t.Fatal(err)
	}

	_, body := getBody(t, ts.URL, "/links")
	if !strings.Contains(body, "Email matches (0)") {
		t.Error("an already-linked proposal is still being offered")
	}
	if !strings.Contains(body, "Name matches (1)") {
		t.Error("the unrelated proposal should still be listed")
	}
}

func TestHandleLinkApply_ForwardsTheProposal(t *testing.T) {
	fr := &fakeReconciler{}
	fr.linkApply.Store(true)
	ts, st := newTestServerWith(t, fr)
	seedLinkable(t, st)

	id := candidateIDFor(t, st, "wix-jane")
	status, _ := postForm(t, ts.URL, "/links/apply", url.Values{"candidate_id": {id}})
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	calls := fr.linkCalls()
	if len(calls) != 1 {
		t.Fatalf("got %d link calls, want 1", len(calls))
	}
	want := domain.LinkRequest{
		WixMemberID: "wix-jane", FirstName: "Jane", LastName: "Doe",
		PersonalEmail: "jane.doe@example.com", PlanName: "Maker",
		GoogleEmail: "jane.doe@example.com", GoogleUserID: "g-jane",
	}
	if calls[0] != want {
		t.Errorf("link request = %+v, want %+v", calls[0], want)
	}
	assertOneAudit(t, st, "link.apply", "wix-jane", "admin")
}

func TestHandleLinkApply_NameMatchCarriesTheEmailFix(t *testing.T) {
	fr := &fakeReconciler{}
	fr.linkApply.Store(true)
	ts, st := newTestServerWith(t, fr)
	seedLinkable(t, st)

	id := candidateIDFor(t, st, "wix-chris")
	if status, body := postForm(t, ts.URL, "/links/apply", url.Values{"candidate_id": {id}}); status != http.StatusOK {
		t.Fatalf("status = %d (%s), want 200", status, body)
	}
	calls := fr.linkCalls()
	if len(calls) != 1 || calls[0].UnifiEmailFix != "chris.ray@example.com" {
		t.Errorf("link calls = %+v, want one carrying the personal email as the fix", calls)
	}
	assertOneAudit(t, st, "link.apply", "wix-chris", "admin")
}

// Read-only mode still links what needs no third-party call, but not the tier
// that rewrites a live door user's email.
func TestHandleLinkApply_NameMatchNeedsApplyMode(t *testing.T) {
	fr := &fakeReconciler{} // apply left false
	ts, st := newTestServerWith(t, fr)
	seedLinkable(t, st)

	nameID := candidateIDFor(t, st, "wix-chris")
	if status, _ := postForm(t, ts.URL, "/links/apply", url.Values{"candidate_id": {nameID}}); status != http.StatusForbidden {
		t.Errorf("name match in read-only mode: status = %d, want 403", status)
	}
	if calls := fr.linkCalls(); len(calls) != 0 {
		t.Errorf("refused link still reached the engine: %+v", calls)
	}

	emailID := candidateIDFor(t, st, "wix-jane")
	if status, body := postForm(t, ts.URL, "/links/apply", url.Values{"candidate_id": {emailID}}); status != http.StatusOK {
		t.Errorf("email match in read-only mode: status = %d (%s), want 200", status, body)
	}

	// The button for the blocked proposal renders disabled, not missing.
	_, page := getBody(t, ts.URL, "/links")
	if !strings.Contains(page, "disabled") {
		t.Error("expected a disabled Link button for the name match")
	}
	// Only the successful email-match apply should have been audited.
	assertOneAudit(t, st, "link.apply", "wix-jane", "admin")
}

// A dashboard-only deployment reads a database another process owns and holds the
// flock for, so it must not write to it at all.
func TestHandleLinkApply_ForbiddenWithoutReconciler(t *testing.T) {
	ts, st := newTestServerWith(t, nil)
	seedLinkable(t, st)

	id := candidateIDFor(t, st, "wix-jane")
	if status, _ := postForm(t, ts.URL, "/links/apply", url.Values{"candidate_id": {id}}); status != http.StatusForbidden {
		t.Errorf("status = %d, want 403", status)
	}
	if _, body := getBody(t, ts.URL, "/links"); !strings.Contains(body, "not apply them") {
		t.Error("read-only viewer should be told it can't apply proposals")
	}
	assertNoAudit(t, st)
}

func TestHandleLinkApply_RejectsStaleAndMissingIDs(t *testing.T) {
	fr := &fakeReconciler{}
	fr.linkApply.Store(true)
	ts, st := newTestServerWith(t, fr)
	seedLinkable(t, st)

	if status, _ := postForm(t, ts.URL, "/links/apply", url.Values{"candidate_id": {"deadbeef"}}); status != http.StatusConflict {
		t.Errorf("stale id: status = %d, want 409", status)
	}
	if status, _ := postForm(t, ts.URL, "/links/apply", url.Values{}); status != http.StatusBadRequest {
		t.Errorf("missing id: status = %d, want 400", status)
	}
	if calls := fr.linkCalls(); len(calls) != 0 {
		t.Errorf("rejected posts still reached the engine: %+v", calls)
	}
	assertNoAudit(t, st)
}

// A pass holds the runner's lock for its whole duration; the link would block the
// request rather than apply promptly, so it's refused with a reason instead.
func TestHandleLinkApply_RefusedWhileAPassRuns(t *testing.T) {
	fr := &fakeReconciler{}
	fr.linkApply.Store(true)
	fr.running.Store(true)
	ts, st := newTestServerWith(t, fr)
	seedLinkable(t, st)

	id := candidateIDFor(t, st, "wix-jane")
	if status, _ := postForm(t, ts.URL, "/links/apply", url.Values{"candidate_id": {id}}); status != http.StatusConflict {
		t.Errorf("status = %d, want 409", status)
	}
	if calls := fr.linkCalls(); len(calls) != 0 {
		t.Errorf("link reached the engine mid-pass: %+v", calls)
	}
	assertNoAudit(t, st)
}

func TestHandleLinkApplyBulk_AppliesEveryValidSelection(t *testing.T) {
	fr := &fakeReconciler{}
	fr.linkApply.Store(true)
	ts, st := newTestServerWith(t, fr)
	seedLinkable(t, st)

	jane := candidateIDFor(t, st, "wix-jane")
	chris := candidateIDFor(t, st, "wix-chris")
	status, body := postForm(t, ts.URL, "/links/apply-bulk", url.Values{"candidate_id": {jane, chris}})
	if status != http.StatusOK {
		t.Fatalf("status = %d (%s), want 200", status, body)
	}
	if calls := fr.linkCalls(); len(calls) != 2 {
		t.Fatalf("got %d link calls, want 2: %+v", len(calls), calls)
	}
	if !strings.Contains(body, "Linked 2.") {
		t.Errorf("body missing bulk summary: %s", body)
	}
	entries, err := st.ListAuditEntries(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("audit entries = %d, want 2: %+v", len(entries), entries)
	}
	for _, e := range entries {
		if e.Action != "link.apply_bulk" || e.Actor != "admin" {
			t.Errorf("audit entry = %+v, want action=link.apply_bulk actor=admin", e)
		}
	}
}

// A stale selection (the snapshot moved on since the page was loaded) doesn't
// abort the rest of the batch — the still-current ones apply, and the stale
// one is reported rather than silently dropped.
func TestHandleLinkApplyBulk_ContinuesPastAStaleID(t *testing.T) {
	fr := &fakeReconciler{}
	fr.linkApply.Store(true)
	ts, st := newTestServerWith(t, fr)
	seedLinkable(t, st)

	jane := candidateIDFor(t, st, "wix-jane")
	status, body := postForm(t, ts.URL, "/links/apply-bulk", url.Values{"candidate_id": {jane, "deadbeef"}})
	if status != http.StatusOK {
		t.Fatalf("status = %d (%s), want 200", status, body)
	}
	if calls := fr.linkCalls(); len(calls) != 1 {
		t.Fatalf("got %d link calls, want 1: %+v", len(calls), calls)
	}
	for _, want := range []string{"Linked 1 of 2.", "no longer current"} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q: %s", want, body)
		}
	}
	assertOneAudit(t, st, "link.apply_bulk", "wix-jane", "admin")
}

// A name match selected without apply mode is skipped with a reason, same as
// the single-apply path, but doesn't block the email match alongside it.
func TestHandleLinkApplyBulk_SkipsNameMatchWithoutApplyMode(t *testing.T) {
	fr := &fakeReconciler{} // apply left false
	ts, st := newTestServerWith(t, fr)
	seedLinkable(t, st)

	jane := candidateIDFor(t, st, "wix-jane")
	chris := candidateIDFor(t, st, "wix-chris")
	status, body := postForm(t, ts.URL, "/links/apply-bulk", url.Values{"candidate_id": {jane, chris}})
	if status != http.StatusOK {
		t.Fatalf("status = %d (%s), want 200", status, body)
	}
	calls := fr.linkCalls()
	if len(calls) != 1 || calls[0].WixMemberID != "wix-jane" {
		t.Fatalf("link calls = %+v, want only Jane's email match applied", calls)
	}
	for _, want := range []string{"Linked 1 of 2.", "Chris Ray", "needs apply mode"} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q: %s", want, body)
		}
	}
	assertOneAudit(t, st, "link.apply_bulk", "wix-jane", "admin")
}

// An error from the engine itself (not a stale id, not a mode gate) is
// reported per-candidate too, rather than failing the whole request.
func TestHandleLinkApplyBulk_ReportsEngineErrorsPerCandidate(t *testing.T) {
	fr := &fakeReconciler{linkErr: errors.New("unifi: connection refused")}
	fr.linkApply.Store(true)
	ts, st := newTestServerWith(t, fr)
	seedLinkable(t, st)

	jane := candidateIDFor(t, st, "wix-jane")
	status, body := postForm(t, ts.URL, "/links/apply-bulk", url.Values{"candidate_id": {jane}})
	if status != http.StatusOK {
		t.Fatalf("status = %d (%s), want 200", status, body)
	}
	for _, want := range []string{"Linked 0 of 1.", "Jane Doe", "unifi: connection refused"} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q: %s", want, body)
		}
	}
	assertNoAudit(t, st)
}

func TestHandleLinkApplyBulk_ForbiddenWithoutReconciler(t *testing.T) {
	ts, st := newTestServerWith(t, nil)
	seedLinkable(t, st)

	id := candidateIDFor(t, st, "wix-jane")
	if status, _ := postForm(t, ts.URL, "/links/apply-bulk", url.Values{"candidate_id": {id}}); status != http.StatusForbidden {
		t.Errorf("status = %d, want 403", status)
	}
	assertNoAudit(t, st)
}

func TestHandleLinkApplyBulk_RefusedWhileAPassRuns(t *testing.T) {
	fr := &fakeReconciler{}
	fr.linkApply.Store(true)
	fr.running.Store(true)
	ts, st := newTestServerWith(t, fr)
	seedLinkable(t, st)

	id := candidateIDFor(t, st, "wix-jane")
	if status, _ := postForm(t, ts.URL, "/links/apply-bulk", url.Values{"candidate_id": {id}}); status != http.StatusConflict {
		t.Errorf("status = %d, want 409", status)
	}
	if calls := fr.linkCalls(); len(calls) != 0 {
		t.Errorf("link reached the engine while a pass was running: %+v", calls)
	}
	assertNoAudit(t, st)
}

func TestHandleLinkApplyBulk_RejectsEmptySelection(t *testing.T) {
	fr := &fakeReconciler{}
	fr.linkApply.Store(true)
	ts, st := newTestServerWith(t, fr)
	seedLinkable(t, st)

	if status, _ := postForm(t, ts.URL, "/links/apply-bulk", url.Values{}); status != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", status)
	}
	assertNoAudit(t, st)
}

// seedFamilyMatch writes an existing Wix-managed sponsor member plus a UniFi
// orphan sharing their last name, so the /links family tier has one proposal.
func seedFamilyMatch(t *testing.T, st *store.Memory) (sponsorID string) {
	t.Helper()
	sponsor := &domain.Member{
		WixMemberID: "wix-sponsor", GoogleEmail: "alice.nguyen@cfmakers.com",
		FirstName: "Alice", LastName: "Nguyen", ManagedBy: domain.ManagedByWix,
		Status: domain.StatusMemberActive, WelcomeSent: true,
	}
	if err := st.Upsert(context.Background(), sponsor); err != nil {
		t.Fatal(err)
	}
	entries := []domain.UnmatchedEntry{
		{Source: "unifi", Problem: "orphan_active_door", ExternalID: "u-bao",
			Label: "Bao Nguyen", FirstName: "Bao", LastName: "Nguyen",
			Email: "bao.nguyen@personal.com", SnapshotAt: time.Now()},
	}
	if err := st.SaveSnapshot(context.Background(), nil, entries); err != nil {
		t.Fatal(err)
	}
	return sponsor.ID
}

func familyCandidateIDFor(t *testing.T, st *store.Memory) string {
	t.Helper()
	entries, err := st.ListUnmatched(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	members, err := st.ListAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := link.ProposeFamily(entries, members)
	if len(got) == 0 {
		t.Fatal("no family candidates proposed")
	}
	return got[0].ID
}

func TestHandleLinks_RendersFamilyTier(t *testing.T) {
	fr := &fakeReconciler{}
	fr.linkApply.Store(true)
	ts, st := newTestServerWith(t, fr)
	seedFamilyMatch(t, st)

	status, body := getBody(t, ts.URL, "/links")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	for _, want := range []string{"Family matches (1)", "Bao Nguyen", "Alice Nguyen"} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q", want)
		}
	}
}

func TestHandleLinkApply_ConfirmsFamilyCandidate(t *testing.T) {
	fr := &fakeReconciler{}
	fr.linkApply.Store(true)
	ts, st := newTestServerWith(t, fr)
	sponsorID := seedFamilyMatch(t, st)
	id := familyCandidateIDFor(t, st)

	status, _ := postForm(t, ts.URL, "/links/apply", url.Values{"candidate_id": {id}})
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	calls := fr.familyLinkCalls()
	if len(calls) != 1 {
		t.Fatalf("got %d LinkFamily calls, want 1", len(calls))
	}
	if calls[0].SponsorID != sponsorID || calls[0].UnifiUserID != "u-bao" {
		t.Errorf("call = %+v, want sponsor %s and unifi u-bao", calls[0], sponsorID)
	}
	assertOneAudit(t, st, "link.apply", sponsorID, "admin")
}

func TestHandleLinkApply_StaleFamilyCandidateRejected(t *testing.T) {
	fr := &fakeReconciler{}
	fr.linkApply.Store(true)
	ts, st := newTestServerWith(t, fr)
	seedFamilyMatch(t, st)

	status, _ := postForm(t, ts.URL, "/links/apply", url.Values{"candidate_id": {"deadbeef"}})
	if status != http.StatusConflict {
		t.Errorf("status = %d, want 409", status)
	}
	assertNoAudit(t, st)
}

// An unlinked UniFi user whose email is an existing member's personal email
// belongs to that member: it isn't proposed as a new family dependent of a
// same-last-name sponsor, and so stays listed on the Problems page.
func TestLinks_FamilyTierSkipsAccountWithMemberEmail(t *testing.T) {
	ctx := context.Background()
	ts, st := newTestServerWith(t, &fakeReconciler{})
	seedFamilyMatch(t, st) // sponsor Alice Nguyen + UniFi orphan Bao Nguyen (bao.nguyen@personal.com)
	bao := &domain.Member{WixMemberID: "wix-bao", FirstName: "Bao", LastName: "Nguyen",
		PersonalEmail: "Bao.Nguyen@personal.com", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive}
	if err := st.Upsert(ctx, bao); err != nil {
		t.Fatal(err)
	}

	_, body := getBody(t, ts.URL, "/links")
	if strings.Contains(body, "Family matches (1)") {
		t.Error("Links proposed Bao's own door user as a new family dependent")
	}
	_, body = getBody(t, ts.URL, "/problems")
	if !strings.Contains(body, "bao.nguyen@personal.com") {
		t.Error("Problems page no longer lists the unlinked door user")
	}
}
