// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package link

import (
	"testing"

	"github.com/cfmakers/doorman/internal/domain"
)

func sponsor(id, first, last string) *domain.Member {
	return &domain.Member{ID: id, FirstName: first, LastName: last, ManagedBy: domain.ManagedByWix}
}

func TestProposeFamily_MatchesByLastName(t *testing.T) {
	sponsors := []*domain.Member{sponsor("sp1", "Alice", "Nguyen")}
	entries := []domain.UnmatchedEntry{
		google("g1", "Bao", "Nguyen", "bao.nguyen@personal.com"),
		door("u1", "Bao", "Nguyen", "bao.nguyen@personal.com"),
	}
	got := ProposeFamily(entries, sponsors)
	if len(got) != 1 {
		t.Fatalf("want 1 candidate, got %d: %+v", len(got), got)
	}
	c := got[0]
	if c.SponsorID != "sp1" {
		t.Errorf("sponsor id = %q, want sp1", c.SponsorID)
	}
	if c.Google == nil || c.Unifi == nil {
		t.Fatalf("want both sides paired into one dependent, got google=%v unifi=%v", c.Google, c.Unifi)
	}
}

func TestProposeFamily_SoloGoogleOrUnifiStillProposed(t *testing.T) {
	sponsors := []*domain.Member{sponsor("sp1", "Alice", "Nguyen")}
	entries := []domain.UnmatchedEntry{
		door("u1", "Bao", "Nguyen", "bao.nguyen@personal.com"), // no matching Google orphan
	}
	got := ProposeFamily(entries, sponsors)
	if len(got) != 1 {
		t.Fatalf("want 1 candidate, got %d", len(got))
	}
	if got[0].Unifi == nil || got[0].Google != nil {
		t.Errorf("want unifi-only candidate, got google=%v unifi=%v", got[0].Google, got[0].Unifi)
	}
}

func TestProposeFamily_AmbiguousLastNameIsDropped(t *testing.T) {
	sponsors := []*domain.Member{
		sponsor("sp1", "Alice", "Nguyen"),
		sponsor("sp2", "Carl", "Nguyen"),
	}
	entries := []domain.UnmatchedEntry{
		door("u1", "Bao", "Nguyen", "bao.nguyen@personal.com"),
	}
	got := ProposeFamily(entries, sponsors)
	if len(got) != 0 {
		t.Errorf("want 0 candidates (ambiguous sponsor), got %d: %+v", len(got), got)
	}
}

func TestProposeFamily_NoMatchingSponsorIsDropped(t *testing.T) {
	sponsors := []*domain.Member{sponsor("sp1", "Alice", "Chen")}
	entries := []domain.UnmatchedEntry{
		door("u1", "Bao", "Nguyen", "bao.nguyen@personal.com"),
	}
	got := ProposeFamily(entries, sponsors)
	if len(got) != 0 {
		t.Errorf("want 0 candidates (no sponsor shares this last name), got %d", len(got))
	}
}

func TestProposeFamily_IgnoresNonWixManagedMembers(t *testing.T) {
	manual := sponsor("m1", "Alice", "Nguyen")
	manual.ManagedBy = domain.ManagedByManual
	entries := []domain.UnmatchedEntry{
		door("u1", "Bao", "Nguyen", "bao.nguyen@personal.com"),
	}
	got := ProposeFamily(entries, []*domain.Member{manual})
	if len(got) != 0 {
		t.Errorf("a manual member must not be treated as a sponsor, got %d candidates", len(got))
	}
}

func TestProposeFamily_UnlinkableEntriesIgnored(t *testing.T) {
	sponsors := []*domain.Member{sponsor("sp1", "Alice", "Nguyen")}
	entries := []domain.UnmatchedEntry{
		{Source: "unifi", FirstName: "Bao", LastName: "Nguyen"}, // no ExternalID
	}
	got := ProposeFamily(entries, sponsors)
	if len(got) != 0 {
		t.Errorf("an entry with no ExternalID can't be linked, got %d candidates", len(got))
	}
}

func TestFamilyCandidateID_StableAndContentAddressed(t *testing.T) {
	sponsors := []*domain.Member{sponsor("sp1", "Alice", "Nguyen")}
	entries := []domain.UnmatchedEntry{door("u1", "Bao", "Nguyen", "bao.nguyen@personal.com")}

	got1 := ProposeFamily(entries, sponsors)
	got2 := ProposeFamily(entries, sponsors)
	if len(got1) != 1 || len(got2) != 1 {
		t.Fatalf("expected exactly one candidate in each run")
	}
	if got1[0].ID != got2[0].ID {
		t.Errorf("candidate id should be stable across identical inputs: %q != %q", got1[0].ID, got2[0].ID)
	}

	// A different UniFi identity for the same name/sponsor should mint a
	// different id — otherwise a stale confirmation could apply to the wrong
	// account.
	entries2 := []domain.UnmatchedEntry{door("u2", "Bao", "Nguyen", "bao.nguyen@personal.com")}
	got3 := ProposeFamily(entries2, sponsors)
	if len(got3) != 1 {
		t.Fatalf("expected exactly one candidate")
	}
	if got1[0].ID == got3[0].ID {
		t.Error("candidate id should change when the linked UniFi identity changes")
	}
}
