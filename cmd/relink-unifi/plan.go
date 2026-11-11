// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"fmt"
	"sort"
	"strings"

	"github.com/cfmakers/doorman/internal/audit"
	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/unifi"
)

// Match tiers, strongest first.
const (
	tierEmail = "email"
	tierName  = "name"
)

// Options tunes planRelink.
type Options struct {
	// IncludeNameMatches applies name-tier matches; otherwise they are only
	// listed (NameOnly) so the default run relinks by email alone.
	IncludeNameMatches bool
}

// Change remaps one member's stale UniFi id to a user on the controller.
type Change struct {
	Member *domain.Member // UnifiUserID still holds the old id
	User   unifi.User     // the controller user it now points at
	Tier   string         // tierEmail or tierName
}

// Skip is a stale member left alone, and why.
type Skip struct {
	Member *domain.Member
	Reason string
}

// Plan is everything relink-unifi would do against one controller listing.
type Plan struct {
	Relink   []Change         // applied by -apply
	NameOnly []Change         // name matches held back (no -include-name-matches)
	Skipped  []Skip           // a match exists but can't be used safely
	NoMatch  []*domain.Member // stale, and nothing on the controller matches
	Orphans  []unifi.User     // controller users no member points at, after Relink
	Empty    int              // members with no UniFi id (left alone)
	Valid    int              // members whose id is already on the controller
}

// planRelink matches each member whose UnifiUserID is set but not on the
// controller to a controller user: by personal email (the email doorman
// registers door users with), else by full name when exactly one user has it.
// It never guesses: an ambiguous key, or a user another member already points
// at (including earlier in this plan), is skipped. It does no I/O.
func planRelink(members []*domain.Member, users []unifi.User, opts Options) Plan {
	byID := make(map[string]unifi.User, len(users))
	byEmail := map[string][]unifi.User{}
	byName := map[string][]unifi.User{}
	for _, u := range users {
		byID[u.ID] = u
		if k := normEmail(u.Email); k != "" {
			byEmail[k] = append(byEmail[k], u)
		}
		name := u.FirstName + " " + u.LastName
		if strings.TrimSpace(name) == "" {
			name = u.FullName
		}
		if k := normName(name); k != "" {
			byName[k] = append(byName[k], u)
		}
	}

	var p Plan
	claimedBy := map[string]*domain.Member{} // controller user id -> member
	var stale []*domain.Member
	for _, m := range members {
		switch {
		case m.UnifiUserID == "":
			p.Empty++
		case hasUser(byID, m.UnifiUserID):
			p.Valid++
			claimedBy[m.UnifiUserID] = m
		default:
			stale = append(stale, m)
		}
	}
	sort.Slice(stale, func(i, j int) bool {
		if a, b := memberName(stale[i]), memberName(stale[j]); a != b {
			return a < b
		}
		return stale[i].ID < stale[j].ID
	})

	// claim records m -> u, or reports who already holds u.
	claim := func(m *domain.Member, u unifi.User) (string, bool) {
		if other, ok := claimedBy[u.ID]; ok {
			return fmt.Sprintf("controller user %s is already linked to %s", u.ID, memberName(other)), false
		}
		claimedBy[u.ID] = m
		return "", true
	}

	// Email pass for everyone first, so a weaker name match can't take a user
	// that a later member matches by email.
	var byNameNext []*domain.Member
	for _, m := range stale {
		matches := byEmail[normEmail(m.PersonalEmail)]
		switch {
		case normEmail(m.PersonalEmail) == "" || len(matches) == 0:
			byNameNext = append(byNameNext, m)
		case len(matches) > 1:
			p.Skipped = append(p.Skipped, Skip{m, fmt.Sprintf("email matches %d controller users", len(matches))})
		default:
			if reason, ok := claim(m, matches[0]); !ok {
				p.Skipped = append(p.Skipped, Skip{m, reason})
			} else {
				p.Relink = append(p.Relink, Change{m, matches[0], tierEmail})
			}
		}
	}
	for _, m := range byNameNext {
		key := normName(m.FirstName + " " + m.LastName)
		matches := byName[key]
		switch {
		case key == "" || len(matches) == 0:
			p.NoMatch = append(p.NoMatch, m)
		case len(matches) > 1:
			p.Skipped = append(p.Skipped, Skip{m, fmt.Sprintf("name matches %d controller users", len(matches))})
		case !opts.IncludeNameMatches:
			p.NameOnly = append(p.NameOnly, Change{m, matches[0], tierName})
		default:
			if reason, ok := claim(m, matches[0]); !ok {
				p.Skipped = append(p.Skipped, Skip{m, reason})
			} else {
				p.Relink = append(p.Relink, Change{m, matches[0], tierName})
			}
		}
	}

	for _, u := range users {
		if _, ok := claimedBy[u.ID]; !ok {
			p.Orphans = append(p.Orphans, u)
		}
	}
	sort.SliceStable(p.Orphans, func(i, j int) bool {
		return strings.ToLower(audit.DisplayName(p.Orphans[i])) < strings.ToLower(audit.DisplayName(p.Orphans[j]))
	})
	return p
}

func hasUser(byID map[string]unifi.User, id string) bool { _, ok := byID[id]; return ok }

func normEmail(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func normName(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// memberName is how a member is shown in the report: their name, else their
// Google email.
func memberName(m *domain.Member) string {
	if n := strings.TrimSpace(m.FirstName + " " + m.LastName); n != "" {
		return n
	}
	if m.GoogleEmail != "" {
		return m.GoogleEmail
	}
	return "(no name)"
}
