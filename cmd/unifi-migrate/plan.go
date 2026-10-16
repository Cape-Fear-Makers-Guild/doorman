// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"strings"

	"github.com/cfmakers/doorman/internal/unifi"
)

// Action is what import will do for one CSV row against the new controller.
type Action struct {
	Row Row
	// UserID is the matched user on the new controller; empty when Register is set.
	UserID   string
	Register bool
	Policy   bool // assign the base access policy
	PIN      bool // assign Row.PIN
	// PINKept is set when the row has a PIN but the new user already has one;
	// import never overwrites a PIN, so re-runs are safe.
	PINKept bool
	// Skip, if non-empty, is why the row is left alone (e.g. an ambiguous match).
	Skip string
}

// Noop reports whether the row needs no writes.
func (a Action) Noop() bool { return a.Skip == "" && !a.Register && !a.Policy && !a.PIN }

// buildPlan matches each row to a user on the new controller — by email, or by
// full name when the row has no email — and decides what to write. It does no
// I/O, so the whole plan can be printed before anything is applied.
func buildPlan(rows []Row, existing []unifi.User, basePolicyID string) []Action {
	byEmail := map[string][]unifi.User{}
	byName := map[string][]unifi.User{}
	for _, u := range existing {
		if u.Email != "" {
			k := strings.ToLower(u.Email)
			byEmail[k] = append(byEmail[k], u)
		}
		k := normName(u.FirstName + " " + u.LastName)
		byName[k] = append(byName[k], u)
	}

	plan := make([]Action, 0, len(rows))
	for _, r := range rows {
		var matches []unifi.User
		if r.Email != "" {
			matches = byEmail[strings.ToLower(r.Email)]
		} else {
			matches = byName[normName(r.name())]
		}

		a := Action{Row: r}
		switch len(matches) {
		case 0:
			a.Register, a.Policy, a.PIN = true, true, r.PIN != ""
		case 1:
			u := matches[0]
			a.UserID = u.ID
			a.Policy = !u.HasPolicy(basePolicyID)
			if r.PIN != "" {
				a.PIN, a.PINKept = !u.HasPIN(), u.HasPIN()
			}
		default:
			a.Skip = "matches more than one user on the new controller; resolve by hand"
		}
		plan = append(plan, a)
	}
	return plan
}

func normName(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }
