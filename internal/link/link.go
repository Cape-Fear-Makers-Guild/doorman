// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package link proposes links between unmatched Wix/Google/UniFi entries so an
// operator can adopt accounts that were created out-of-band (before doorman, or
// by hand) instead of letting the next reconcile pass create duplicates.
//
// It is pure: Propose is a function of the cached snapshot alone, with no I/O and
// no side effects. Applying a confirmed proposal is the reconcile engine's job.
package link

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"

	"github.com/cfmakers/doorman/internal/audit"
	"github.com/cfmakers/doorman/internal/domain"
)

// Confidence tiers for a proposal. Tiering is driven entirely by the UniFi
// side: Google's address is expected to differ from Wix's (it's the org
// address; audit.Classify flags that same shape as a problem on a UniFi
// door user, see EmailFix), so a Google-only name match is the normal case
// and doesn't affect the tier — only whether UniFi needed one does.
const (
	// TierEmail means UniFi's email (if present at all) already agrees with
	// Wix's, so linking is a local-only operation: nothing gets corrected.
	TierEmail = "email"
	// TierName means UniFi matched by name, its email differing from Wix's.
	// Adopting it corrects the door user's email as part of the link (see
	// EmailFix).
	TierName = "name"
)

// EmailFix is the UniFi email correction a TierName proposal carries: the door
// user's address is rewritten to the member's personal (Wix) email before
// linking. Personal, not the org address — audit.Classify flags org-domain
// emails on door users, and matching the Wix email is what lets a later pass
// find the account by email.
type EmailFix struct {
	UnifiUserID string
	Current     string
	Wanted      string
}

// Candidate is one proposed link: an unmatched, entitled Wix member plus the
// Google and/or UniFi orphan believed to be the same person.
type Candidate struct {
	ID         string // stable across snapshots; the value a confirmation posts back
	Tier       string // TierEmail | TierName
	Wix        domain.UnmatchedEntry
	Google     *domain.UnmatchedEntry
	Unifi      *domain.UnmatchedEntry
	EmailFix   *EmailFix // set only when the UniFi side matched by name
	Reactivate bool      // set when the UniFi side is deactivated and the Wix side is entitled
}

// NeedsApply reports whether confirming this candidate makes a mutating UniFi
// call (an email correction or a reactivation), which requires apply mode —
// as opposed to a plain link, which only writes doorman's own records.
func (c Candidate) NeedsApply() bool {
	return c.EmailFix != nil || c.Reactivate
}

// Request converts a confirmed candidate into the link the engine applies.
func (c Candidate) Request() domain.LinkRequest {
	req := domain.LinkRequest{
		WixMemberID:   c.Wix.ExternalID,
		FirstName:     c.Wix.FirstName,
		LastName:      c.Wix.LastName,
		PersonalEmail: c.Wix.Email,
		PlanName:      c.Wix.Detail,
	}
	if c.Google != nil {
		req.GoogleEmail = c.Google.Email
		req.GoogleUserID = c.Google.ExternalID
	}
	if c.Unifi != nil {
		req.UnifiUserID = c.Unifi.ExternalID
	}
	if c.EmailFix != nil {
		req.UnifiEmailFix = c.EmailFix.Wanted
	}
	req.UnifiReactivate = c.Reactivate
	return req
}

// Propose pairs each unmatched, entitled Wix entry with the Google and/or UniFi
// orphan that is the same person, preferring an exact email match and falling
// back to a name match when the addresses differ.
//
// Every proposal is anchored on a Wix entry: linking Google to UniFi with no
// entitlement behind it would mint a manual member row, which is structurally
// exempt from auto-deprovisioning, so that is deliberately out of scope.
//
// Ambiguity is dropped rather than guessed: if a key matches more than one entry
// on either side, that side is left out (and a proposal with neither side left is
// discarded). Entries lacking an ExternalID can't be linked and are ignored.
func Propose(entries []domain.UnmatchedEntry) []Candidate {
	var wixEntries []domain.UnmatchedEntry
	var google, unifi []domain.UnmatchedEntry
	for _, e := range entries {
		if e.ExternalID == "" {
			continue
		}
		switch e.Source {
		case "wix":
			wixEntries = append(wixEntries, e)
		case "google":
			google = append(google, e)
		case "unifi":
			unifi = append(unifi, e)
		}
	}

	googleByEmail, googleByName := index(google)
	unifiByEmail, unifiByName := index(unifi)
	// The anchor side has to be unambiguous too: two entitled Wix members sharing
	// an email or a name must not both claim the same orphan.
	wixByEmail, wixByName := index(wixEntries)

	out := make([]Candidate, 0, len(wixEntries))
	for _, w := range wixEntries {
		g, _ := match(w, googleByEmail, googleByName, wixByEmail, wixByName)
		u, uTier := match(w, unifiByEmail, unifiByName, wixByEmail, wixByName)
		if g == nil && u == nil {
			continue
		}

		c := Candidate{Tier: TierEmail, Wix: w, Google: g, Unifi: u}
		if uTier == TierName {
			c.Tier = TierName
			c.EmailFix = &EmailFix{UnifiUserID: u.ExternalID, Current: u.Email, Wanted: w.Email}
		}
		// An entitled member adopting a door user that was left deactivated should
		// get their access back as part of linking, same as the email correction
		// above — otherwise it silently stays broken (nothing else in reconcile
		// revisits an already-linked UnifiUserID).
		if w.Problem == "entitled_not_provisioned" && u != nil && u.Problem == "orphan_inactive_door" {
			c.Reactivate = true
		}
		c.ID = candidateID(c)
		out = append(out, c)
	}

	// Email matches first, then by display name, so the page and its screenshots
	// are stable across snapshots.
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Tier != out[j].Tier {
			return out[i].Tier == TierEmail
		}
		if out[i].Wix.Label != out[j].Wix.Label {
			return out[i].Wix.Label < out[j].Wix.Label
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// match finds the one entry on a side that belongs to w, preferring email over
// name. A key that is ambiguous on either side (several candidates, or several
// Wix anchors competing for it) yields no match.
func match(w domain.UnmatchedEntry, byEmail, byName, anchorByEmail, anchorByName map[string][]domain.UnmatchedEntry) (*domain.UnmatchedEntry, string) {
	if k := emailKey(w); k != "" {
		if hit, ok := unique(byEmail[k]); ok && len(anchorByEmail[k]) == 1 {
			return hit, TierEmail
		}
	}
	if k := nameKey(w); k != "" {
		if hit, ok := unique(byName[k]); ok && len(anchorByName[k]) == 1 {
			// An email match on this same entry would already have been returned
			// above, so reaching here means the addresses differ or one is blank.
			return hit, TierName
		}
	}
	return nil, ""
}

func unique(entries []domain.UnmatchedEntry) (*domain.UnmatchedEntry, bool) {
	if len(entries) != 1 {
		return nil, false
	}
	hit := entries[0]
	return &hit, true
}

func index(entries []domain.UnmatchedEntry) (byEmail, byName map[string][]domain.UnmatchedEntry) {
	byEmail = make(map[string][]domain.UnmatchedEntry)
	byName = make(map[string][]domain.UnmatchedEntry)
	for _, e := range entries {
		if k := emailKey(e); k != "" {
			byEmail[k] = append(byEmail[k], e)
		}
		if k := nameKey(e); k != "" {
			byName[k] = append(byName[k], e)
		}
	}
	return byEmail, byName
}

func emailKey(e domain.UnmatchedEntry) string { return audit.NormEmail(e.Email) }

// nameKey folds case and collapses internal whitespace, so "Jane  Doe" and
// "jane doe" are the same person. It prefers the split name and falls back to
// the display label.
func nameKey(e domain.UnmatchedEntry) string {
	name := strings.TrimSpace(e.FirstName + " " + e.LastName)
	if name == "" {
		name = e.Label
	}
	return strings.ToLower(strings.Join(strings.Fields(name), " "))
}

// candidateID is a content hash of the tier and the ids being linked: stable
// while the same proposal keeps being made, and different as soon as any side
// changes, so a confirmation posted against a stale page can't apply a link the
// operator never saw.
func candidateID(c Candidate) string {
	parts := []string{c.Tier, c.Wix.ExternalID}
	for _, e := range []*domain.UnmatchedEntry{c.Google, c.Unifi} {
		if e == nil {
			parts = append(parts, "")
			continue
		}
		parts = append(parts, e.ExternalID)
	}
	if c.EmailFix != nil {
		parts = append(parts, c.EmailFix.Current, c.EmailFix.Wanted)
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:12])
}
