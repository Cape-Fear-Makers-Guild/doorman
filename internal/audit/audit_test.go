// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package audit

import (
	"context"
	"sort"
	"testing"

	"github.com/cfmakers/doorman/internal/unifi"
)

const fixturePath = "../unifi/testdata/users.json"

// fixturePolicyID is the access policy every user in the fixture holds.
const fixturePolicyID = "aaaaaaaa-0000-0000-0000-000000000001"

// loadFixture reads the committed anonymized user fixture via the same FileLister
// the CLI uses.
func loadFixture(t *testing.T) []unifi.User {
	t.Helper()
	users, err := FileLister{Path: fixturePath}.ListUsers(context.Background())
	if err != nil {
		t.Fatalf("load fixture: %v", err)
	}
	if len(users) == 0 {
		t.Fatal("fixture has no users")
	}
	return users
}

// flaggedIDs returns the sorted user IDs in a problem group.
func flaggedIDs(groups map[Problem][]unifi.User, p Problem) []string {
	var ids []string
	for _, u := range groups[p] {
		ids = append(ids, u.ID)
	}
	sort.Strings(ids)
	return ids
}

func equalIDs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func id(n string) string { return "00000000-0000-0000-0000-0000000000" + n }

func TestClassifyFixtureGroups(t *testing.T) {
	users := loadFixture(t)
	groups := Classify(users, "testmakers.org", fixturePolicyID)

	cases := []struct {
		name string
		p    Problem
		want []string
	}{
		// Bob, Dave, Frank: active with no PIN/NFC/TouchPass.
		{"no access method", NoAccessMethod, []string{id("02"), id("04"), id("06")}},
		// Carol, Dave (active) + Keiko (deactivated) carry the org domain.
		{"org-domain email", OrgDomainEmail, []string{id("03"), id("04"), id("11")}},
		// Erin, Frank active with empty email (Lena is deactivated, excluded).
		{"no email", NoEmail, []string{id("05"), id("06")}},
		// User 7 has empty first and last name.
		{"no name", NoName, []string{id("07")}},
		// User 13 is active but holds no access policy at all.
		{"missing policy", MissingPolicy, []string{id("13")}},
	}
	for _, c := range cases {
		got := flaggedIDs(groups, c.p)
		if !equalIDs(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}

	// Clean users must not appear in any group.
	clean := map[string]bool{id("01"): true, id("08"): true, id("09"): true, id("10"): true}
	for _, p := range ProblemOrder {
		for _, u := range groups[p] {
			if clean[u.ID] {
				t.Errorf("clean user %s wrongly flagged under %s", u.ID, p.Title())
			}
		}
	}
}

func TestClassifyMissingPolicyWithBogusID(t *testing.T) {
	users := loadFixture(t)
	groups := Classify(users, "testmakers.org", "deadbeef-no-such-policy")

	// Active users only (1–9, 13): all lack the bogus policy.
	want := []string{id("01"), id("02"), id("03"), id("04"), id("05"), id("06"), id("07"), id("08"), id("09"), id("13")}
	if got := flaggedIDs(groups, MissingPolicy); !equalIDs(got, want) {
		t.Errorf("missing policy: got %v, want %v", got, want)
	}
}

func TestClassifyPolicyCheckSkippedWhenEmpty(t *testing.T) {
	users := loadFixture(t)
	groups := Classify(users, "testmakers.org", "")
	if got := groups[MissingPolicy]; len(got) != 0 {
		t.Errorf("missing-policy check should be skipped when policyID empty, got %d", len(got))
	}
}

func TestFileListerParsesBareArray(t *testing.T) {
	users := loadFixture(t)
	if len(users) != 13 {
		t.Fatalf("expected 13 fixture users, got %d", len(users))
	}
	// Spot-check that the new credential fields decoded.
	byID := make(map[string]unifi.User, len(users))
	for _, u := range users {
		byID[u.ID] = u
	}
	if u := byID[id("08")]; !u.HasNFC() || u.HasTouchPass() {
		t.Errorf("user 08 should have NFC and no TouchPass; HasNFC=%v HasTouchPass=%v", u.HasNFC(), u.HasTouchPass())
	}
	if u := byID[id("09")]; !u.HasTouchPass() || u.HasNFC() {
		t.Errorf("user 09 should have TouchPass and no NFC; HasTouchPass=%v HasNFC=%v", u.HasTouchPass(), u.HasNFC())
	}
}

func TestFileListerMissingFile(t *testing.T) {
	if _, err := (FileLister{Path: "does-not-exist.json"}).ListUsers(context.Background()); err == nil {
		t.Fatal("expected error for missing file")
	}
}
