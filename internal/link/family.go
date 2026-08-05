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
// Google and/or UniFi orphan sharing a last name with exactly one existing
// Wix-managed member ("sponsor"), proposed as that sponsor's dependent.
// Unlike Propose, this tier is anchored on an existing Member row rather than
// an unmatched Wix entry — confirming one creates or updates a ManagedBy=family
// row pointed at the sponsor instead of a fresh Wix-matched row (issue #57).
const TierFamily = "family"

// FamilyCandidate is one proposed dependent: a sponsor plus the Google and/or
// UniFi orphan believed to be their dependent.
type FamilyCandidate struct {
	ID          string // stable across snapshots; the value a confirmation posts back
	SponsorID   string
	SponsorName string
	FirstName   string
	LastName    string
	Google      *domain.UnmatchedEntry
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
	if c.Google != nil {
		req.GoogleEmail = c.Google.Email
		req.GoogleUserID = c.Google.ExternalID
		if req.PersonalEmail == "" {
			req.PersonalEmail = c.Google.Email
		}
	}
	return req
}

// ProposeFamily matches Google/UniFi orphans against existing Wix-managed
// members ("sponsors") by shared last name, so accounts that predate doorman
// (or were created by hand) can be adopted as a sponsor's dependent instead of
// staying unlinked forever.
//
// A Google and UniFi orphan are first paired into one candidate dependent when
// they agree on email or name — same logic Propose uses for the email/name
// tiers, just without a Wix anchor. The resulting person (paired or solo) is
// then matched to a sponsor by last name; a last name matching zero or more
// than one sponsor is dropped as "needs manual pick" rather than guessed, same
// philosophy as Propose's own ambiguity handling.
func ProposeFamily(entries []domain.UnmatchedEntry, sponsors []*domain.Member) []FamilyCandidate {
	var google, unifi []domain.UnmatchedEntry
	for _, e := range entries {
		if e.ExternalID == "" {
			continue
		}
		switch e.Source {
		case "google":
			google = append(google, e)
		case "unifi":
			unifi = append(unifi, e)
		}
	}

	googleByEmail, googleByName := index(google)
	unifiByEmail, unifiByName := index(unifi)

	sponsorByLastName := make(map[string][]*domain.Member)
	for _, sp := range sponsors {
		if sp.ManagedBy != domain.ManagedByWix || sp.LastName == "" {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(sp.LastName))
		sponsorByLastName[key] = append(sponsorByLastName[key], sp)
	}

	// Tracks which Google orphans were already claimed as the paired side of a
	// UniFi entry, so they aren't also proposed a second time on their own.
	pairedGoogle := make(map[string]bool)

	out := make([]FamilyCandidate, 0, len(unifi)+len(google))
	for _, u := range unifi {
		u := u
		g, _ := match(u, googleByEmail, googleByName, unifiByEmail, unifiByName)
		if g != nil {
			pairedGoogle[g.ExternalID] = true
		}
		if c, ok := familyCandidate(u.FirstName, u.LastName, u.Label, &u, g, sponsorByLastName); ok {
			out = append(out, c)
		}
	}
	for _, g := range google {
		g := g
		if pairedGoogle[g.ExternalID] {
			continue
		}
		if c, ok := familyCandidate(g.FirstName, g.LastName, g.Label, nil, &g, sponsorByLastName); ok {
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

// familyCandidate resolves the sponsor for one dependent unit (a UniFi and/or
// Google orphan believed to be the same person) by last name and builds the
// full candidate. Returns ok=false when there's no last name to match on, or
// it matches zero or more than one sponsor.
func familyCandidate(first, last, label string, unifiEntry, googleEntry *domain.UnmatchedEntry, sponsorByLastName map[string][]*domain.Member) (FamilyCandidate, bool) {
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
		Google:      googleEntry,
	}
	c.ID = familyCandidateID(c)
	return c, true
}

// familyCandidateID is a content hash of the sponsor and the ids being linked:
// stable while the same proposal keeps being made, different as soon as either
// side changes, so a confirmation posted against a stale page can't apply a
// link the operator never saw (same rationale as Propose's candidateID).
func familyCandidateID(c FamilyCandidate) string {
	parts := []string{c.SponsorID}
	for _, e := range []*domain.UnmatchedEntry{c.Google, c.Unifi} {
		if e == nil {
			parts = append(parts, "")
			continue
		}
		parts = append(parts, e.ExternalID)
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:12])
}
