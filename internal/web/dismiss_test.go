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

// seedDismissable saves a snapshot with two canceled Wix subscribers, one of
// whom (Priya) has a matching UniFi orphan the Links page proposes, plus an
// active orphan door user, which must never be dismissable.
func seedDismissable(t *testing.T, st *store.Memory) {
	t.Helper()
	now := time.Now()
	if err := st.SaveSnapshot(context.Background(), nil, []domain.UnmatchedEntry{
		{Source: "wix", Problem: "wix_canceled_unlinked", ExternalID: "wix-priya", Label: "Priya Kapoor",
			Email: "priya.kapoor@example.com", FirstName: "Priya", LastName: "Kapoor", SnapshotAt: now},
		{Source: "unifi", Problem: "orphan_inactive_door", ExternalID: "u-priya", Label: "Priya Kapoor",
			Email: "priya.kapoor@example.com", FirstName: "Priya", LastName: "Kapoor", SnapshotAt: now},
		{Source: "wix", Problem: "wix_canceled_unlinked", ExternalID: "wix-old", Label: "Olden Times",
			Email: "olden@example.com", FirstName: "Olden", LastName: "Times", SnapshotAt: now},
		{Source: "unifi", Problem: "orphan_active_door", ExternalID: "u-stray", Label: "Stray Fob",
			FirstName: "Stray", LastName: "Fob", SnapshotAt: now},
	}); err != nil {
		t.Fatal(err)
	}
}

func dismissedIDs(t *testing.T, st *store.Memory) map[string]bool {
	t.Helper()
	got, err := st.ListUnmatched(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, u := range got {
		if u.Dismissed {
			out[u.ExternalID] = true
		}
	}
	return out
}

func keyForm(source, id, problem string) url.Values {
	return url.Values{"source": {source}, "external_id": {id}, "problem": {problem}}
}

// sectionAfter returns the part of body from the first occurrence of marker.
func sectionAfter(body, marker string) string {
	if i := strings.Index(body, marker); i >= 0 {
		return body[i:]
	}
	return ""
}

func TestDismissUnmatched_HidesFromProblemsAndCounts(t *testing.T) {
	ts, st := newTestServerWith(t, &fakeReconciler{})
	seedDismissable(t, st)

	_, body := getBody(t, ts.URL, "/problems")
	if !contains(body, "Dismiss all in this group") {
		t.Error("canceled group with 2 entries should offer Dismiss all")
	}
	if contains(body, "Dismissed (") {
		t.Error("no Dismissed section expected before anything is dismissed")
	}

	status, body := postForm(t, ts.URL, "/problems/dismiss", keyForm("wix", "wix-old", "wix_canceled_unlinked"))
	if status != http.StatusOK {
		t.Fatalf("dismiss status = %d, body %s", status, body)
	}
	if got := dismissedIDs(t, st); !got["wix-old"] || len(got) != 1 {
		t.Fatalf("dismissed = %v, want only wix-old", got)
	}
	assertOneAudit(t, st, "unmatched.dismiss", "wix-old", "admin")

	// Redirected back to /problems: Olden moved to the Dismissed section with
	// a Restore button.
	dismissedSection := sectionAfter(body, "Dismissed (1)")
	if dismissedSection == "" {
		t.Fatal("Dismissed (1) section missing")
	}
	if !contains(dismissedSection, "Olden Times") || !contains(dismissedSection, "Restore") {
		t.Error("Olden Times should be listed under Dismissed with a Restore button")
	}
	if contains(strings.TrimSuffix(body, dismissedSection), "Olden Times") {
		t.Error("Olden Times should no longer be in the canceled group")
	}

	// Overview tile: 4 entries, 1 dismissed. Tiles need a completed pass.
	if err := st.SaveReconcileRun(context.Background(), domain.ReconcileRun{StartedAt: time.Now()}, nil); err != nil {
		t.Fatal(err)
	}
	_, overview := getBody(t, ts.URL, "/")
	if !contains(overview, `<div class="n">3</div><div class="l">unmatched entries`) {
		t.Error("overview unmatched count should exclude the dismissed entry")
	}

	// The Links page still proposes Priya after she is dismissed.
	if status, _ := postForm(t, ts.URL, "/problems/dismiss", keyForm("wix", "wix-priya", "wix_canceled_unlinked")); status != http.StatusOK {
		t.Fatalf("dismiss priya status = %d", status)
	}
	if _, links := getBody(t, ts.URL, "/links"); !contains(links, "Priya Kapoor") {
		t.Error("a dismissed entry should still be matched on the Links page")
	}
}

func TestDismissUnmatched_RejectsOtherProblems(t *testing.T) {
	ts, st := newTestServerWith(t, &fakeReconciler{})
	seedDismissable(t, st)

	status, _ := postForm(t, ts.URL, "/problems/dismiss", keyForm("unifi", "u-stray", "orphan_active_door"))
	if status != http.StatusForbidden {
		t.Errorf("dismiss orphan_active_door status = %d, want 403", status)
	}
	status, _ = postForm(t, ts.URL, "/problems/dismiss-all",
		url.Values{"problem": {"orphan_active_door"}, "external_id": {"u-stray"}})
	if status != http.StatusForbidden {
		t.Errorf("dismiss-all orphan_active_door status = %d, want 403", status)
	}
	if got := dismissedIDs(t, st); len(got) != 0 {
		t.Errorf("dismissed = %v, want none", got)
	}

	_, body := getBody(t, ts.URL, "/problems")
	stray := sectionAfter(body, "Stray Fob")
	if end := strings.Index(stray, "</tr>"); end >= 0 {
		stray = stray[:end]
	}
	if contains(stray, "Dismiss") {
		t.Error("orphan_active_door rows must not have a Dismiss button")
	}
}

func TestDismissUnmatched_StaleEntry(t *testing.T) {
	ts, st := newTestServerWith(t, &fakeReconciler{})
	seedDismissable(t, st)

	status, _ := postForm(t, ts.URL, "/problems/dismiss", keyForm("wix", "wix-gone", "wix_canceled_unlinked"))
	if status != http.StatusConflict {
		t.Errorf("dismiss unknown entry status = %d, want 409", status)
	}
}

func TestDismissAllUnmatched_OnlySubmittedEntries(t *testing.T) {
	ts, st := newTestServerWith(t, &fakeReconciler{})
	seedDismissable(t, st)

	// The page was loaded when only Olden was listed; Priya appeared later.
	// An id that's no longer current is skipped.
	status, body := postForm(t, ts.URL, "/problems/dismiss-all", url.Values{
		"problem": {"wix_canceled_unlinked"}, "external_id": {"wix-old", "wix-gone"},
	})
	if status != http.StatusOK {
		t.Fatalf("dismiss-all status = %d, body %s", status, body)
	}
	if got := dismissedIDs(t, st); !got["wix-old"] || len(got) != 1 {
		t.Fatalf("dismissed = %v, want only wix-old", got)
	}
	assertOneAudit(t, st, "unmatched.dismiss_bulk", "wix-old", "admin")
}

func TestRestoreUnmatched(t *testing.T) {
	ts, st := newTestServerWith(t, &fakeReconciler{})
	seedDismissable(t, st)
	if err := st.DismissUnmatched(context.Background(), "wix", "wix-old", "wix_canceled_unlinked"); err != nil {
		t.Fatal(err)
	}

	status, body := postForm(t, ts.URL, "/problems/restore", keyForm("wix", "wix-old", "wix_canceled_unlinked"))
	if status != http.StatusOK {
		t.Fatalf("restore status = %d, body %s", status, body)
	}
	if got := dismissedIDs(t, st); len(got) != 0 {
		t.Fatalf("dismissed after restore = %v, want none", got)
	}
	assertOneAudit(t, st, "unmatched.restore", "wix-old", "admin")
	if contains(body, "Dismissed (") {
		t.Error("Dismissed section should be gone once nothing is dismissed")
	}
}

func TestDismissUnmatched_ReadOnly(t *testing.T) {
	ts, st := newTestServer(t)
	seedDismissable(t, st)
	if err := st.DismissUnmatched(context.Background(), "wix", "wix-priya", "wix_canceled_unlinked"); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{"/problems/dismiss", "/problems/restore"} {
		if status, _ := postForm(t, ts.URL, path, keyForm("wix", "wix-old", "wix_canceled_unlinked")); status != http.StatusForbidden {
			t.Errorf("POST %s status = %d, want 403", path, status)
		}
	}
	_, body := getBody(t, ts.URL, "/problems")
	if contains(body, "Dismiss all") || contains(body, ">Dismiss<") || contains(body, ">Restore<") {
		t.Error("read-only dashboard should show no dismiss/restore buttons")
	}
	if !contains(body, "Dismissed (1)") {
		t.Error("read-only dashboard should still list dismissed entries")
	}
}
