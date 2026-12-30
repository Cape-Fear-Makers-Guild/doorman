// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package link

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"

	"github.com/cfmakers/doorman/internal/domain"
)

// TierFamily identifies a proposal on the Links page's family-match tier: a
// UniFi orphan sharing a last name with exactly one existing Wix-managed
// member ("sponsor"), proposed as that sponsor's dependent.
// Unlike Propose, this tier is anchored on an existing Member row rather than
// an unmatched Wix entry — confirming one creates or updates a ManagedBy=family
// row pointed at the sponsor instead of a fresh Wix-matched row (issue #57).
const TierFamily = "family"

// FamilyCandidate is one proposed dependent: a sponsor plus the UniFi orphan
// believed to be their dependent.
type FamilyCandidate struct {
	ID          string // stable across snapshots; the value a confirmation posts back
	SponsorID   string
	SponsorName string
	FirstName   string
	LastName    string
	Unifi       *domain.UnmatchedEntry
}

// Request converts a confirmed candidate into the link the engine applies.
func (c FamilyCandidate) Request() domain.FamilyLinkRequest {
	req := domain.FamilyLinkRequest{
		SponsorID: c.SponsorID,
		FirstName: c.FirstName,
		LastName:  c.LastName,
	}
	if c.Unifi != nil {
		req.UnifiUserID = c.Unifi.ExternalID
		req.PersonalEmail = c.Unifi.Email
	}
	return req
}

// ProposeFamily matches UniFi orphans against existing Wix-managed members
// ("sponsors") by shared last name, so accounts that predate doorman (or were
// created by hand) can be adopted as a sponsor's dependent instead of staying
// unlinked forever.
//
// A last name matching zero or more than one sponsor is dropped as "needs
// manual pick" rather than guessed, same philosophy as Propose's own ambiguity
// handling.
func ProposeFamily(entries []domain.UnmatchedEntry, sponsors []*domain.Member) []FamilyCandidate {
	var unifi []domain.UnmatchedEntry
	for _, e := range entries {
		if e.ExternalID == "" {
			continue
		}
		if e.Source == "unifi" {
			unifi = append(unifi, e)
		}
	}

	sponsorByLastName := make(map[string][]*domain.Member)
	for _, sp := range sponsors {
		if domain.CanSponsor(sp) != nil || sp.LastName == "" {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(sp.LastName))
		sponsorByLastName[key] = append(sponsorByLastName[key], sp)
	}

	out := make([]FamilyCandidate, 0, len(unifi))
	for _, u := range unifi {
		u := u
		if c, ok := familyCandidate(u.FirstName, u.LastName, u.Label, &u, sponsorByLastName); ok {
			out = append(out, c)
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].SponsorName != out[j].SponsorName {
			return out[i].SponsorName < out[j].SponsorName
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// familyCandidate resolves the sponsor for one dependent unit (a UniFi orphan)
// by last name and builds the full candidate. Returns ok=false when there's no
// last name to match on, or it matches zero or more than one sponsor.
func familyCandidate(first, last, label string, unifiEntry *domain.UnmatchedEntry, sponsorByLastName map[string][]*domain.Member) (FamilyCandidate, bool) {
	if last == "" {
		last = label
	}
	if last == "" {
		return FamilyCandidate{}, false
	}
	key := strings.ToLower(strings.TrimSpace(last))
	sponsors := sponsorByLastName[key]
	if len(sponsors) != 1 {
		return FamilyCandidate{}, false
	}
	sp := sponsors[0]
	c := FamilyCandidate{
		SponsorID:   sp.ID,
		SponsorName: strings.TrimSpace(sp.FirstName + " " + sp.LastName),
		FirstName:   first,
		LastName:    last,
		Unifi:       unifiEntry,
	}
	c.ID = familyCandidateID(c)
	return c, true
}

// familyCandidateID is a content hash of the sponsor and the id being linked:
// stable while the same proposal keeps being made, different as soon as either
// side changes, so a confirmation posted against a stale page can't apply a
// link the operator never saw (same rationale as Propose's candidateID).
func familyCandidateID(c FamilyCandidate) string {
	parts := []string{c.SponsorID}
	if c.Unifi != nil {
		parts = append(parts, c.Unifi.ExternalID)
	} else {
		parts = append(parts, "")
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:12])
}
