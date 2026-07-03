// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package audit

import (
	"testing"

	"github.com/cfmakers/doorman/internal/unifi"
)

func TestCrossReference(t *testing.T) {
	users := []unifi.User{
		// Matched, entitled — no findings.
		{ID: "u1", FullName: "Good User", Email: "good@example.com", Status: unifi.StatusActive},
		// ACTIVE with no Wix member behind it.
		{ID: "u2", FullName: "Orphan Door", Email: "orphan@example.com", Status: unifi.StatusActive},
		// Matches an unentitled member while still ACTIVE (the security case).
		{ID: "u3", FullName: "Lapsed Member", Email: "Lapsed@Example.com", Status: unifi.StatusActive},
		// Unmatchable: org-domain email.
		{ID: "u4", FullName: "Stale Entry", Email: "stale@cfmakers.com", Status: unifi.StatusActive},
		// Unmatchable: no email.
		{ID: "u5", FullName: "No Email", Status: unifi.StatusActive},
		// Deactivated: never flagged on the UniFi side, but still counts as an
		// "entry" for entitled members (the reconciler can reactivate it).
		{ID: "u6", FullName: "Returning Member", Email: "returning@example.com", Status: unifi.StatusDeactivated},
	}
	members := []WixMember{
		{ID: "m1", Name: "Good User", Email: "good@example.com", Emails: []string{"good@example.com"}, Entitled: true},
		{ID: "m2", Name: "Lapsed Member", Email: "lapsed@example.com", Emails: []string{"lapsed@example.com"}, Entitled: false},
		// Entitled but no door user at all.
		{ID: "m3", Name: "New Member", Email: "new@example.com", Emails: []string{"new@example.com"}, Entitled: true},
		// Entitled with only a DEACTIVATED door user: has an entry, not flagged.
		{ID: "m4", Name: "Returning Member", Email: "returning@example.com", Emails: []string{"returning@example.com"}, Entitled: true},
		// Entitled but unmatchable: no email known.
		{ID: "m5", Name: "Ghost Member", Entitled: true},
		// Unentitled with no door user — nothing to report.
		{ID: "m6", Name: "Long Gone", Email: "gone@example.com", Emails: []string{"gone@example.com"}, Entitled: false},
	}

	findings := CrossReference(users, "cfmakers.com", members)

	byCategory := func(cat string) []Finding {
		var out []Finding
		for _, f := range findings {
			if f.Category == cat {
				out = append(out, f)
			}
		}
		return out
	}

	wantOnly := func(cat string, wantNames ...string) {
		t.Helper()
		got := byCategory(cat)
		if len(got) != len(wantNames) {
			t.Fatalf("%s: got %d finding(s) %+v, want %d", cat, len(got), got, len(wantNames))
		}
		for i, want := range wantNames {
			if got[i].Name != want {
				t.Errorf("%s: finding %d name = %q, want %q", cat, i, got[i].Name, want)
			}
		}
	}

	wantOnly(CategoryEntitledNoDoor, "New Member")
	wantOnly(CategoryUnentitledActiveDoor, "Lapsed Member")
	wantOnly(CategoryOrphanActiveDoor, "Orphan Door")
	wantOnly(CategoryUnmatchable, "Ghost Member", "Stale Entry", "No Email")
}

func TestCrossReferenceCleanIsEmpty(t *testing.T) {
	users := []unifi.User{
		{ID: "u1", FullName: "Only Member", Email: "only@example.com", Status: unifi.StatusActive},
	}
	members := []WixMember{
		{ID: "m1", Name: "Only Member", Email: "only@example.com", Emails: []string{"only@example.com"}, Entitled: true},
	}
	if findings := CrossReference(users, "cfmakers.com", members); len(findings) != 0 {
		t.Errorf("got %d finding(s) %+v, want none", len(findings), findings)
	}
}
