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

func google(id, first, last, email string) domain.UnmatchedEntry {
	return domain.UnmatchedEntry{
		Source: "google", Problem: "orphan_account", ExternalID: id,
		Label: first + " " + last, FirstName: first, LastName: last, Email: email,
	}
}

func door(id, first, last, email string) domain.UnmatchedEntry {
	return domain.UnmatchedEntry{
		Source: "unifi", Problem: "orphan_active_door", ExternalID: id,
		Label: first + " " + last, FirstName: first, LastName: last, Email: email,
	}
}

func TestPropose_ExactEmailAcrossAllThree(t *testing.T) {
	got := Propose([]domain.UnmatchedEntry{
		wix("w1", "Jane", "Doe", "jane.doe@example.com", "Monthly"),
		google("g1", "Jane", "Doe", "Jane.Doe@example.com"), // case differs; still exact
		door("u1", "Jane", "Doe", "jane.doe@example.com"),
	})
	if len(got) != 1 {
		t.Fatalf("want 1 candidate, got %d", len(got))
	}
	c := got[0]
	if c.Tier != TierEmail {
		t.Errorf("tier = %q, want %q", c.Tier, TierEmail)
	}
	if c.Google == nil || c.Unifi == nil {
		t.Fatalf("want both sides linked, got google=%v unifi=%v", c.Google, c.Unifi)
	}
	if c.EmailFix != nil {
		t.Errorf("email match should need no UniFi correction, got %+v", c.EmailFix)
	}

	req := c.Request()
	want := domain.LinkRequest{
		WixMemberID: "w1", FirstName: "Jane", LastName: "Doe",
		PersonalEmail: "jane.doe@example.com", PlanName: "Monthly",
		GoogleEmail: "Jane.Doe@example.com", GoogleUserID: "g1", UnifiUserID: "u1",
	}
	if req != want {
		t.Errorf("Request() = %+v, want %+v", req, want)
	}
}

// The issue's motivating case: Google carries an org-generated address and UniFi
// the personal one, so only the name agrees.
func TestPropose_NameMatchCarriesUnifiEmailFix(t *testing.T) {
	got := Propose([]domain.UnmatchedEntry{
		wix("w1", "Jane", "Doe", "jane.doe@example.com", "Annual"),
		google("g1", "Jane", "Doe", "jdoe@cfmakers.com"),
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

// An email match on one side and a name-only match on the other makes the whole
// proposal lower-confidence.
func TestPropose_MixedSidesDowngradeToNameTier(t *testing.T) {
	got := Propose([]domain.UnmatchedEntry{
		wix("w1", "Jane", "Doe", "jane.doe@example.com", "Annual"),
		google("g1", "Jane", "Doe", "jane.doe@example.com"),
		door("u1", "Jane", "Doe", "jd@old-address.example"),
	})
	if len(got) != 1 || got[0].Tier != TierName {
		t.Fatalf("want one name-tier candidate, got %+v", got)
	}
	if got[0].EmailFix == nil {
		t.Error("the name-matched UniFi side still needs its email corrected")
	}
}

// A Google account correctly using its org-generated address (rather than the
// member's personal one) is the expected shape, not a lower-confidence signal
// — only a UniFi side that needed a name match should downgrade the tier.
func TestPropose_GoogleOrgAddressDoesNotDowngradeTier(t *testing.T) {
	got := Propose([]domain.UnmatchedEntry{
		wix("w1", "Andrew", "Harlow", "andrew@harlow.example", "Monthly"),
		google("g1", "Andrew", "Harlow", "aharlow@cfmakers.com"), // org address; expected to differ
		door("u1", "Andrew", "Harlow", "andrew@harlow.example"),     // agrees with Wix exactly
	})
	if len(got) != 1 {
		t.Fatalf("want 1 candidate, got %d", len(got))
	}
	c := got[0]
	if c.Tier != TierEmail {
		t.Errorf("tier = %q, want %q — UniFi already agrees with Wix", c.Tier, TierEmail)
	}
	if c.EmailFix != nil {
		t.Errorf("want no UniFi correction, got %+v", c.EmailFix)
	}
	if c.Google == nil || c.Google.ExternalID != "g1" {
		t.Errorf("the org-address Google account should still be proposed, got %+v", c.Google)
	}
}

func TestPropose_AmbiguousSideIsDropped(t *testing.T) {
	got := Propose([]domain.UnmatchedEntry{
		wix("w1", "Jane", "Doe", "jane.doe@example.com", "Monthly"),
		// Two door users with the same name and no email to disambiguate.
		door("u1", "Jane", "Doe", ""),
		door("u2", "Jane", "Doe", ""),
		google("g1", "Jane", "Doe", "jane.doe@example.com"),
	})
	if len(got) != 1 {
		t.Fatalf("want 1 candidate, got %d", len(got))
	}
	if got[0].Unifi != nil {
		t.Errorf("ambiguous UniFi side should be dropped, got %+v", *got[0].Unifi)
	}
	if got[0].Google == nil {
		t.Error("the unambiguous Google side should still be proposed")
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
		// Google + UniFi with no Wix entitlement behind them: out of scope.
		google("g1", "Sandbox", "Test", "sandbox@cfmakers.com"),
		door("u1", "Sandbox", "Test", "sandbox@cfmakers.com"),
		// Entry from a snapshot taken before external ids were recorded.
		wix("", "Old", "Snapshot", "old@example.com", "Monthly"),
		google("g2", "Old", "Snapshot", "old@example.com"),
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
		google("g1", "Zoe", "Zimmer", "zoe@example.com"),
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
		google("g1", "Jane", "Doe", "jane.doe@example.com"),
	}
	first, second := Propose(entries), Propose(entries)
	if first[0].ID != second[0].ID {
		t.Errorf("id changed across identical snapshots: %q vs %q", first[0].ID, second[0].ID)
	}

	changed := Propose([]domain.UnmatchedEntry{
		wix("w1", "Jane", "Doe", "jane.doe@example.com", "Monthly"),
		google("g2", "Jane", "Doe", "jane.doe@example.com"), // different Google account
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

// An entitled Wix member adopting a deactivated door user should get their
// access restored as part of linking.
func TestPropose_EntitledMatchToDeactivatedDoorUserSetsReactivate(t *testing.T) {
	inactive := door("u1", "Jane", "Doe", "jane.doe@example.com")
	inactive.Problem = "orphan_inactive_door"

	got := Propose([]domain.UnmatchedEntry{
		wix("w1", "Jane", "Doe", "jane.doe@example.com", "Monthly"),
		inactive,
	})
	if len(got) != 1 {
		t.Fatalf("want 1 candidate, got %d", len(got))
	}
	c := got[0]
	if !c.Reactivate {
		t.Error("want Reactivate set for an entitled member matched to a deactivated door user")
	}
	if !c.NeedsApply() {
		t.Error("a reactivating link needs apply mode")
	}
	if req := c.Request(); !req.UnifiReactivate {
		t.Error("Request().UnifiReactivate should carry the reactivation through")
	}
}

// A canceled buyer matched to a deactivated door user has nothing to
// reactivate — the point of that link is to let deprovision clean it up.
func TestPropose_CanceledMatchToDeactivatedDoorUserDoesNotReactivate(t *testing.T) {
	canceled := wix("w1", "Jane", "Doe", "jane.doe@example.com", "Monthly")
	canceled.Problem = "wix_canceled_unlinked"
	inactive := door("u1", "Jane", "Doe", "jane.doe@example.com")
	inactive.Problem = "orphan_inactive_door"

	got := Propose([]domain.UnmatchedEntry{canceled, inactive})
	if len(got) != 1 {
		t.Fatalf("want 1 candidate, got %d", len(got))
	}
	if got[0].Reactivate {
		t.Error("a canceled buyer's link should not reactivate the door user")
	}
	if got[0].NeedsApply() {
		t.Error("this link should be local-only, not requiring apply mode")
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
