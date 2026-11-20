// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package sandbox

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/unifi"
)

// Mirror builds a scenario whose fake world matches a database: each member
// row's Wix order, Google account, and door user as the latest snapshot saw
// them, plus the snapshot's unmatched records (orphan accounts, unlinked Wix
// members). Run against a copy of a production backup, the first sync pass
// should plan (roughly) nothing, and every control on /sandbox then plays out
// against real-shaped data.
//
// It writes nothing anywhere: the member data stays in the database copy it
// came from and in this process's memory.
func Mirror(ctx context.Context, st store.Store, set Settings) (*Scenario, error) {
	members, err := st.ListAll(ctx)
	if err != nil {
		return nil, fmt.Errorf("mirror: list members: %w", err)
	}
	if len(members) == 0 {
		return nil, fmt.Errorf("mirror: the database has no members to mirror (point STATE_DB_PATH at a copy of a real or seeded database)")
	}
	statuses, err := st.ListMemberStatus(ctx)
	if err != nil {
		return nil, fmt.Errorf("mirror: list member status: %w", err)
	}
	unmatched, err := st.ListUnmatched(ctx)
	if err != nil {
		return nil, fmt.Errorf("mirror: list unmatched: %w", err)
	}

	if set.WorkspaceDomain == "" {
		set.WorkspaceDomain = commonDomain(members)
	}
	set = set.withDefaults()
	base := set.BaseAccessPolicyID

	sc := &Scenario{
		Description: fmt.Sprintf("Mirror of this database: %d members, plus %d unmatched records from its latest snapshot. "+
			"A first pass should plan little or nothing; change the world below to see how doorman reacts.",
			len(members), len(unmatched)),
		Settings: set,
	}
	groups := map[string]bool{}
	addGroups := func(roles string) []string {
		var names []string
		for _, r := range strings.Split(roles, ",") {
			if r = strings.TrimSpace(r); r != "" {
				groups[r] = true
				names = append(names, r)
			}
		}
		return names
	}

	for _, m := range members {
		s, hasStatus := statuses[m.ID]
		active := m.Status == domain.StatusMemberActive

		if m.WixMemberID != "" {
			sc.Wix.Members = append(sc.Wix.Members, WixMember{ID: m.WixMemberID, First: m.FirstName, Last: m.LastName, Email: m.PersonalEmail})
			o := WixOrder{ID: "order-" + m.WixMemberID, Buyer: m.WixMemberID, Plan: m.PlanName}
			switch {
			case hasStatus && s.WixOrderStatus != "":
				o.Status, o.SubscriptionID, o.EndDate = s.WixOrderStatus, s.WixSubscriptionID, s.WixEndDate
				if s.WixPlanName != "" {
					o.Plan = s.WixPlanName
				}
			case active:
				o.Status = string(domain.StatusActive)
			default:
				o.Status = string(domain.StatusEnded)
			}
			sc.Wix.Orders = append(sc.Wix.Orders, o)
		}

		if m.GoogleEmail != "" && (!hasStatus || s.GoogleExists) {
			suspended := !active
			if hasStatus {
				suspended = s.GoogleSuspended
			}
			id := m.GoogleUserID
			if id == "" {
				id = "gid-" + m.GoogleEmail
			}
			sc.Google.Users = append(sc.Google.Users, GoogleUser{ID: id, Email: m.GoogleEmail, First: m.FirstName,
				Last: m.LastName, RecoveryEmail: m.PersonalEmail, Suspended: suspended})
		}

		if m.UnifiUserID != "" && (!hasStatus || s.UnifiExists) {
			u := UnifiUser{ID: m.UnifiUserID, First: m.FirstName, Last: m.LastName, Email: m.PersonalEmail,
				Status: unifi.StatusActive, Policies: []string{base}, Access: "pin"}
			if !active {
				u.Status = unifi.StatusDeactivated
			}
			if hasStatus {
				if s.UnifiStatus != "" {
					u.Status = s.UnifiStatus
				}
				if !s.UnifiHasPolicy {
					u.Policies = nil
				}
				switch {
				case s.UnifiHasPIN:
				case s.UnifiHasNFC:
					u.Access = "nfc"
				case s.UnifiHasTouchPass:
					u.Access = "touch_pass"
				default:
					u.Access = "none"
				}
				u.Groups = addGroups(s.UnifiRole)
			}
			sc.Unifi.Users = append(sc.Unifi.Users, u)
		}
	}

	for _, e := range unmatched {
		switch e.Source {
		case "wix":
			sc.Wix.Members = append(sc.Wix.Members, WixMember{ID: e.ExternalID, First: e.FirstName, Last: e.LastName, Email: e.Email})
			status := string(domain.StatusActive)
			if e.Problem == "wix_canceled_unlinked" {
				status = string(domain.StatusCanceled)
			}
			sc.Wix.Orders = append(sc.Wix.Orders, WixOrder{ID: "order-" + e.ExternalID, Buyer: e.ExternalID, Plan: "Maker Membership", Status: status})
		case "google":
			sc.Google.Users = append(sc.Google.Users, GoogleUser{ID: e.ExternalID, Email: e.Email, First: e.FirstName,
				Last: e.LastName, Suspended: e.Problem == "orphan_account_suspended"})
		case "unifi":
			status := unifi.StatusActive
			if e.Problem == "orphan_inactive_door" {
				status = unifi.StatusDeactivated
			}
			sc.Unifi.Users = append(sc.Unifi.Users, UnifiUser{ID: e.ExternalID, First: e.FirstName, Last: e.LastName,
				Email: e.Email, Status: status, Policies: []string{base}, Access: "pin"})
		}
	}

	// Every role the snapshot recorded is a group carrying the base policy:
	// that's what made it a role.
	names := make([]string, 0, len(groups))
	for g := range groups {
		names = append(names, g)
	}
	sort.Strings(names)
	for _, g := range names {
		sc.Unifi.Groups = append(sc.Unifi.Groups, Group{Name: g, Role: true})
	}
	return sc, nil
}

// commonDomain is the most common Google email domain among members, so the
// mirror's generated addresses look like the database's own.
func commonDomain(members []*domain.Member) string {
	counts := map[string]int{}
	best, bestN := "", 0
	for _, m := range members {
		_, d, ok := strings.Cut(m.GoogleEmail, "@")
		if !ok {
			continue
		}
		counts[d]++
		if counts[d] > bestN || counts[d] == bestN && d < best {
			best, bestN = d, counts[d]
		}
	}
	return best
}
