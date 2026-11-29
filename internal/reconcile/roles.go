// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/cfmakers/doorman/internal/unifi"
)

// Roles is one sync pass's view of UniFi Access user groups. A role is a user
// group that carries the base access policy (Options.BaseAccessPolicyID):
// putting the policy on a group in the UniFi console is what grants that
// group door access, so being in one entitles a member just as an active Wix
// subscription does (see Resolve). Groups without the base policy aren't
// roles; they're still shown on the dashboard, but grant nothing.
//
// LoadRoles builds it once per pass, and a pass that can't read the groups
// doesn't run (see Reconcile). The zero value (OK false) is for callers that
// have no groups in hand: they must treat every member's role status as
// unknown rather than as "in no role".
type Roles struct {
	OK bool
	// Users are the door users in at least one role, each once, as the group
	// listing returned them (id, name, email, status — no credentials).
	Users []unifi.User

	roles   map[string][]string // UniFi user id → role names, sorted
	groups  map[string][]string // UniFi user id → every group name, sorted (display)
	googles map[string]bool     // lowercased role names listed in GoogleRoles
}

// Has reports whether UniFi user id is in at least one role.
func (r Roles) Has(id string) bool { return id != "" && len(r.roles[id]) > 0 }

// Names returns the roles UniFi user id is in, sorted.
func (r Roles) Names(id string) []string { return r.roles[id] }

// Display is the member's role as the dashboard shows it: every group the
// UniFi user is in, comma-joined — roles and plain groups alike.
func (r Roles) Display(id string) string { return strings.Join(r.groups[id], ", ") }

// WantsGoogle reports whether any of UniFi user id's roles is listed in
// UNIFI_GOOGLE_ROLES, i.e. whether a role member should have a Google account.
func (r Roles) WantsGoogle(id string) bool {
	for _, n := range r.roles[id] {
		if r.googles[strings.ToLower(n)] {
			return true
		}
	}
	return false
}

// LoadRoles reads every UniFi user group, its access policies, and its
// members: one call for the list and two per group. Any failure returns
// Roles{OK: false} and the error — a partial read would make the members of an
// unread group look like they'd left it.
func (e *Engine) LoadRoles(ctx context.Context) (Roles, error) {
	groups, err := retry(ctx, e.log, "unifi.ListUserGroups", func() ([]unifi.UserGroup, error) {
		return e.door.ListUserGroups(ctx)
	})
	if err != nil {
		return Roles{}, fmt.Errorf("list unifi user groups failed: %w", err)
	}
	r := Roles{
		OK:      true,
		roles:   map[string][]string{},
		groups:  map[string][]string{},
		googles: map[string]bool{},
	}
	for _, n := range e.opt.GoogleRoles {
		r.googles[strings.ToLower(strings.TrimSpace(n))] = true
	}
	seen := map[string]bool{}
	for _, g := range groups {
		isRole := false
		if e.opt.BaseAccessPolicyID != "" {
			policies, err := retry(ctx, e.log, "unifi.ListUserGroupPolicies", func() ([]unifi.AccessPolicy, error) {
				return e.door.ListUserGroupPolicies(ctx, g.ID)
			})
			if err != nil {
				return Roles{}, fmt.Errorf("list unifi user group policies failed group=%s: %w", g.Name, err)
			}
			for _, p := range policies {
				if p.ID == e.opt.BaseAccessPolicyID {
					isRole = true
				}
			}
		}
		users, err := retry(ctx, e.log, "unifi.ListUserGroupUsers", func() ([]unifi.User, error) {
			return e.door.ListUserGroupUsers(ctx, g.ID)
		})
		if err != nil {
			return Roles{}, fmt.Errorf("list unifi user group members failed group=%s: %w", g.Name, err)
		}
		for _, u := range users {
			r.groups[u.ID] = append(r.groups[u.ID], g.Name)
			if !isRole {
				continue
			}
			r.roles[u.ID] = append(r.roles[u.ID], g.Name)
			if !seen[u.ID] {
				seen[u.ID] = true
				r.Users = append(r.Users, u)
			}
		}
		e.log.Debug("unifi user group read", "group", g.Name, "role", isRole, "users", len(users))
	}
	for _, m := range []map[string][]string{r.roles, r.groups} {
		for _, n := range m {
			sort.Strings(n)
		}
	}
	return r, nil
}
