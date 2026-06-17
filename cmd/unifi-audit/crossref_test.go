// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"strings"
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
	members := []wixMember{
		{id: "m1", name: "Good User", email: "good@example.com", emails: []string{"good@example.com"}, entitled: true},
		{id: "m2", name: "Lapsed Member", email: "lapsed@example.com", emails: []string{"lapsed@example.com"}, entitled: false},
		// Entitled but no door user at all.
		{id: "m3", name: "New Member", email: "new@example.com", emails: []string{"new@example.com"}, entitled: true},
		// Entitled with only a DEACTIVATED door user: has an entry, not flagged.
		{id: "m4", name: "Returning Member", email: "returning@example.com", emails: []string{"returning@example.com"}, entitled: true},
		// Entitled but unmatchable: no email known.
		{id: "m5", name: "Ghost Member", entitled: true},
		// Unentitled with no door user — nothing to report.
		{id: "m6", name: "Long Gone", email: "gone@example.com", emails: []string{"gone@example.com"}, entitled: false},
	}

	groups := crossReference(users, "cfmakers.com", members)
	if len(groups) != 4 {
		t.Fatalf("got %d groups, want 4", len(groups))
	}
	noEntry, stillActive, noMember, unmatchable := groups[0], groups[1], groups[2], groups[3]

	wantOnly := func(g group, wantNames ...string) {
		t.Helper()
		if len(g.lines) != len(wantNames) {
			t.Fatalf("%s: got %d line(s) %q, want %d", g.header, len(g.lines), g.lines, len(wantNames))
		}
		for i, want := range wantNames {
			if !strings.Contains(g.lines[i], want) {
				t.Errorf("%s: line %d = %q, want it to mention %q", g.header, i, g.lines[i], want)
			}
		}
	}

	wantOnly(noEntry, "New Member")
	wantOnly(stillActive, "Lapsed Member")
	wantOnly(noMember, "Orphan Door")
	wantOnly(unmatchable, "Ghost Member", "Stale Entry", "No Email")
}

func TestCrossReferenceCleanIsEmpty(t *testing.T) {
	users := []unifi.User{
		{ID: "u1", FullName: "Only Member", Email: "only@example.com", Status: unifi.StatusActive},
	}
	members := []wixMember{
		{id: "m1", name: "Only Member", email: "only@example.com", emails: []string{"only@example.com"}, entitled: true},
	}
	for _, g := range crossReference(users, "cfmakers.com", members) {
		if len(g.lines) != 0 {
			t.Errorf("%s: got %d line(s) %q, want none", g.header, len(g.lines), g.lines)
		}
	}
}
