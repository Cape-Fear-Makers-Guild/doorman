// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package link

import (
	"testing"

	"github.com/cfmakers/doorman/internal/domain"
)

func wix(id, first, last, email, plan string) domain.UnmatchedEntry {
	return domain.UnmatchedEntry{
		Source: "wix", Problem: "entitled_not_provisioned", ExternalID: id,
		Label: first + " " + last, FirstName: first, LastName: last, Email: email, Detail: plan,
	}
}

func door(id, first, last, email string) domain.UnmatchedEntry {
	return domain.UnmatchedEntry{
		Source: "unifi", Problem: "orphan_active_door", ExternalID: id,
		Label: first + " " + last, FirstName: first, LastName: last, Email: email,
	}
}

func TestPropose_ExactEmail(t *testing.T) {
	got := Propose([]domain.UnmatchedEntry{
		wix("w1", "Jane", "Doe", "jane.doe@example.com", "Monthly"),
		door("u1", "Jane", "Doe", "Jane.Doe@example.com"), // case differs; still exact
	})
	if len(got) != 1 {
		t.Fatalf("want 1 candidate, got %d", len(got))
	}
	c := got[0]
	if c.Tier != TierEmail {
		t.Errorf("tier = %q, want %q", c.Tier, TierEmail)
	}
	if c.Unifi == nil {
		t.Fatal("want UniFi side linked")
	}
	if c.EmailFix != nil {
		t.Errorf("email match should need no UniFi correction, got %+v", c.EmailFix)
	}

	req := c.Request()
	want := domain.LinkRequest{
		WixMemberID: "w1", FirstName: "Jane", LastName: "Doe",
		PersonalEmail: "jane.doe@example.com", PlanName: "Monthly",
		UnifiUserID: "u1",
	}
	if req != want {
		t.Errorf("Request() = %+v, want %+v", req, want)
	}
}

func TestPropose_NameMatchCarriesUnifiEmailFix(t *testing.T) {
	got := Propose([]domain.UnmatchedEntry{
		wix("w1", "Jane", "Doe", "jane.doe@example.com", "Annual"),
		door("u1", "Jane", "Doe", "jd@old-address.example"),
	})
	if len(got) != 1 {
		t.Fatalf("want 1 candidate, got %d", len(got))
	}
	c := got[0]
	if c.Tier != TierName {
		t.Errorf("tier = %q, want %q", c.Tier, TierName)
	}
	if c.EmailFix == nil {
		t.Fatal("want a UniFi email fix")
	}
	if c.EmailFix.Wanted != "jane.doe@example.com" || c.EmailFix.Current != "jd@old-address.example" {
		t.Errorf("email fix = %+v, want jd@old-address.example → jane.doe@example.com", *c.EmailFix)
	}
	if c.EmailFix.UnifiUserID != "u1" {
		t.Errorf("email fix user = %q, want u1", c.EmailFix.UnifiUserID)
	}
	if req := c.Request(); req.UnifiEmailFix != "jane.doe@example.com" {
		t.Errorf("Request().UnifiEmailFix = %q, want the personal email", req.UnifiEmailFix)
	}
}

func TestPropose_AmbiguousSideIsDropped(t *testing.T) {
	got := Propose([]domain.UnmatchedEntry{
		wix("w1", "Jane", "Doe", "jane.doe@example.com", "Monthly"),
		// Two door users with the same name and no email to disambiguate.
		door("u1", "Jane", "Doe", ""),
		door("u2", "Jane", "Doe", ""),
	})
	if len(got) != 0 {
		t.Fatalf("want 0 candidates for ambiguous UniFi side, got %+v", got)
	}
}

// Two entitled members sharing a name must not both claim the same orphan.
func TestPropose_AmbiguousAnchorIsDropped(t *testing.T) {
	got := Propose([]domain.UnmatchedEntry{
		wix("w1", "Jane", "Doe", "", "Monthly"),
		wix("w2", "Jane", "Doe", "", "Annual"),
		door("u1", "Jane", "Doe", "jane@example.com"),
	})
	if len(got) != 0 {
		t.Fatalf("want no candidates, got %+v", got)
	}
}

func TestPropose_IgnoresUnanchoredAndUnlinkableEntries(t *testing.T) {
	got := Propose([]domain.UnmatchedEntry{
		// UniFi with no Wix entitlement behind it: out of scope.
		door("u1", "Sandbox", "Test", "sandbox@example.com"),
		// Entry from a snapshot taken before external ids were recorded.
		wix("", "Old", "Snapshot", "old@example.com", "Monthly"),
		door("u2", "Old", "Snapshot", "old@example.com"),
	})
	if len(got) != 0 {
		t.Fatalf("want no candidates, got %+v", got)
	}
}

func TestPropose_LonelyWixEntryIsNotProposed(t *testing.T) {
	got := Propose([]domain.UnmatchedEntry{
		wix("w1", "Owen", "Brooks", "owen@example.com", "Monthly"),
	})
	if len(got) != 0 {
		t.Fatalf("nothing to link, want no candidates, got %+v", got)
	}
}

func TestPropose_OrdersEmailMatchesFirstThenByName(t *testing.T) {
	got := Propose([]domain.UnmatchedEntry{
		wix("w1", "Zoe", "Zimmer", "zoe@example.com", "Monthly"),
		door("u1", "Zoe", "Zimmer", "zoe@example.com"),
		wix("w2", "Adam", "Ant", "adam@example.com", "Monthly"),
		door("u2", "Adam", "Ant", "a.ant@old.example"),
		wix("w3", "Mia", "Moss", "mia@example.com", "Monthly"),
		door("u3", "Mia", "Moss", "m.moss@old.example"),
	})
	var order []string
	for _, c := range got {
		order = append(order, c.Wix.Label)
	}
	want := []string{"Zoe Zimmer", "Adam Ant", "Mia Moss"}
	if len(order) != len(want) {
		t.Fatalf("got %v, want %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("got %v, want %v", order, want)
		}
	}
}

// The id has to change when the proposal does, so confirming a stale page can't
// apply a link the operator never saw.
func TestCandidateID_StableAndContentAddressed(t *testing.T) {
	entries := []domain.UnmatchedEntry{
		wix("w1", "Jane", "Doe", "jane.doe@example.com", "Monthly"),
		door("u1", "Jane", "Doe", "jane.doe@example.com"),
	}
	first, second := Propose(entries), Propose(entries)
	if first[0].ID != second[0].ID {
		t.Errorf("id changed across identical snapshots: %q vs %q", first[0].ID, second[0].ID)
	}

	changed := Propose([]domain.UnmatchedEntry{
		wix("w1", "Jane", "Doe", "jane.doe@example.com", "Monthly"),
		door("u2", "Jane", "Doe", "jane.doe@example.com"), // different UniFi account
	})
	if changed[0].ID == first[0].ID {
		t.Error("id should change when the linked account changes")
	}
}

// Propose only branches on Source, never Problem — a canceled-and-unlinked
// Wix entry must match exactly like an entitled-and-unprovisioned one, so a
// deactivation link works through the same UI path as a provisioning link.
func TestPropose_CanceledWixEntryMatchesLikeEntitledOne(t *testing.T) {
	canceled := wix("w1", "Jane", "Doe", "jane.doe@example.com", "Monthly")
	canceled.Problem = "wix_canceled_unlinked"

	got := Propose([]domain.UnmatchedEntry{
		canceled,
		door("u1", "Jane", "Doe", "jane.doe@example.com"),
	})
	if len(got) != 1 {
		t.Fatalf("want 1 candidate, got %d", len(got))
	}
	c := got[0]
	if c.Tier != TierEmail {
		t.Errorf("tier = %q, want %q", c.Tier, TierEmail)
	}
	if c.Wix.Problem != "wix_canceled_unlinked" {
		t.Errorf("candidate lost the wix Problem code: got %q", c.Wix.Problem)
	}
	if c.Unifi == nil || c.Unifi.ExternalID != "u1" {
		t.Errorf("want the door user linked, got %+v", c.Unifi)
	}
}

// An entitled Wix member adopting a deactivated door user is still a
// local-only link: doorman doesn't reactivate UniFi as part of linking
// anymore, it leaves the drift for the reconcile loop to fix once the member
// row is entitled and active.
func TestPropose_EntitledMatchToDeactivatedDoorUserDoesNotReactivate(t *testing.T) {
	inactive := door("u1", "Jane", "Doe", "jane.doe@example.com")
	inactive.Problem = "orphan_inactive_door"

	got := Propose([]domain.UnmatchedEntry{
		wix("w1", "Jane", "Doe", "jane.doe@example.com", "Monthly"),
		inactive,
	})
	if len(got) != 1 {
		t.Fatalf("want 1 candidate, got %d", len(got))
	}
	if got[0].NeedsApply() {
		t.Error("linking an entitled member to a deactivated door user should be local-only")
	}
}

func TestNameKey_FoldsCaseAndWhitespace(t *testing.T) {
	a := nameKey(domain.UnmatchedEntry{FirstName: "Jane", LastName: "Doe"})
	b := nameKey(domain.UnmatchedEntry{Label: "  jane   DOE "})
	if a != b {
		t.Errorf("nameKey mismatch: %q vs %q", a, b)
	}
	if got := nameKey(domain.UnmatchedEntry{}); got != "" {
		t.Errorf("nameless entry should have no key, got %q", got)
	}
}
