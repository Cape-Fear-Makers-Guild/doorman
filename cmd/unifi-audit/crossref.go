// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cfmakers/doorman/internal/reconcile"
	"github.com/cfmakers/doorman/internal/unifi"
	"github.com/cfmakers/doorman/internal/wix"
)

// wixMember is a resolved Wix member with at least one pricing-plan order.
type wixMember struct {
	id       string
	name     string
	email    string   // best display email (login email, else first contact)
	emails   []string // all known emails, normalized, for matching
	planName string
	entitled bool
}

// resolveWixMembers fetches all pricing-plan orders, buckets them by buyer (a
// member is entitled if ANY order passes IsEntitled), and resolves each member's
// name and emails. Any order or member-lookup API error fails the whole audit.
func resolveWixMembers(ctx context.Context, client *wix.HTTPClient) ([]wixMember, error) {
	fmt.Println("\n==> fetching all Wix orders (paginated)…")
	orders, err := client.ListEntitlementOrders(ctx)
	if err != nil {
		return nil, err
	}
	// Bucket by member: a member is entitled if ANY order passes IsEntitled. Keep
	// the plan name of an entitled order when there is one (same as wix-check).
	now := time.Now()
	type slot struct {
		planName string
		entitled bool
	}
	byMember := make(map[string]slot)
	for _, o := range orders {
		if o.BuyerMemberID == "" {
			continue
		}
		entitled := reconcile.IsEntitled(o, now)
		prev, exists := byMember[o.BuyerMemberID]
		if !exists || (entitled && !prev.entitled) {
			byMember[o.BuyerMemberID] = slot{planName: o.PlanName, entitled: entitled}
		}
	}
	fmt.Printf("    %d order(s), %d unique member(s); resolving names/emails…\n",
		len(orders), len(byMember))

	var (
		mu      sync.Mutex
		wg      sync.WaitGroup
		members []wixMember
		errs    []error
		sem     = make(chan struct{}, 5)
	)
	for memberID, s := range byMember {
		wg.Add(1)
		go func(id string, s slot) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			m, merr := client.GetMember(ctx, id)
			mu.Lock()
			defer mu.Unlock()
			if merr != nil {
				errs = append(errs, merr)
				return
			}
			wm := wixMember{
				id:       id,
				name:     strings.TrimSpace(m.FirstName + " " + m.LastName),
				email:    m.PersonalEmail(),
				planName: s.planName,
				entitled: s.entitled,
			}
			for _, e := range append([]string{m.LoginEmail}, m.Contacts...) {
				if n := normEmail(e); n != "" {
					wm.emails = append(wm.emails, n)
				}
			}
			members = append(members, wm)
		}(memberID, s)
	}
	wg.Wait()
	if len(errs) > 0 {
		return nil, fmt.Errorf("resolving wix members: %d lookup(s) failed, first: %w", len(errs), errs[0])
	}
	sort.Slice(members, func(i, j int) bool { return members[i].name < members[j].name })
	return members, nil
}

// crossReference matches Wix members to UniFi door users by email and returns the
// mismatch groups. A UniFi email is matchable only if non-empty and not on the org
// domain (the reconciler matches on the member's personal email); a Wix member is
// matchable if any email is known. Unmatchable entries get their own group so they
// are reported rather than silently miscounted.
func crossReference(users []unifi.User, orgDomain string, members []wixMember) []group {
	domain := strings.ToLower(strings.TrimSpace(orgDomain))
	matchableEmail := func(e string) bool {
		return e != "" && !(domain != "" && emailHasDomain(e, domain))
	}

	activeByEmail := make(map[string]bool) // matchable emails of ACTIVE door users
	anyByEmail := make(map[string]bool)    // matchable emails of all door users
	var matchableActive, unmatchableActive []unifi.User
	for _, u := range users {
		e := normEmail(u.Email)
		matchable := matchableEmail(e)
		if matchable {
			anyByEmail[e] = true
		}
		if !u.IsActive() {
			continue
		}
		if matchable {
			activeByEmail[e] = true
			matchableActive = append(matchableActive, u)
		} else {
			unmatchableActive = append(unmatchableActive, u)
		}
	}
	wixEmails := make(map[string]bool)
	for _, m := range members {
		for _, e := range m.emails {
			wixEmails[e] = true
		}
	}

	matchesAny := func(m wixMember, set map[string]bool) bool {
		for _, e := range m.emails {
			if set[e] {
				return true
			}
		}
		return false
	}

	noEntry := group{header: "ENTITLED WIX MEMBER WITH NO UNIFI ENTRY — can't be granted door access"}
	stillActive := group{header: "UNENTITLED WIX MEMBER WITH ACTIVE UNIFI USER — can still open doors"}
	noMember := group{header: "ACTIVE UNIFI USER WITH NO MATCHING WIX MEMBER — access without membership"}
	unmatchable := group{header: fmt.Sprintf(
		"UNMATCHABLE — excluded from cross-reference (no email, or @%s on the UniFi side)", domain)}

	for _, m := range members {
		switch {
		case len(m.emails) == 0:
			if m.entitled {
				unmatchable.lines = append(unmatchable.lines, wixLine(m)+"  [wix: no email]")
			}
		case m.entitled && !matchesAny(m, anyByEmail):
			noEntry.lines = append(noEntry.lines, wixLine(m))
		case !m.entitled && matchesAny(m, activeByEmail):
			stillActive.lines = append(stillActive.lines, wixLine(m))
		}
	}
	for _, u := range matchableActive {
		if !wixEmails[normEmail(u.Email)] {
			noMember.lines = append(noMember.lines, unifiLine(u))
		}
	}
	for _, u := range unmatchableActive {
		unmatchable.lines = append(unmatchable.lines, unifiLine(u)+"  [unifi]")
	}

	return []group{noEntry, stillActive, noMember, unmatchable}
}

func wixLine(m wixMember) string {
	status := "unentitled"
	if m.entitled {
		status = "entitled"
	}
	return fmt.Sprintf("  %-26s  %-32s  %s (%s)", orPlaceholder(m.name, "(no name)"),
		orPlaceholder(m.email, "(no email)"), status, orPlaceholder(m.planName, "no plan"))
}

func normEmail(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}
