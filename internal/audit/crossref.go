// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package audit

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/unifi"
	"github.com/cfmakers/doorman/internal/wix"
)

// WixMember is a resolved Wix member with at least one pricing-plan order.
type WixMember struct {
	ID        string
	Name      string
	FirstName string
	LastName  string
	Email     string   // best display email (login email, else first contact)
	Emails    []string // all known emails, normalized, for matching
	PlanName  string
	Entitled  bool
}

// MemberClient resolves a Wix member id to their name and contact emails.
type MemberClient interface {
	GetMember(ctx context.Context, memberID string) (wix.Member, error)
}

// ResolveWixMembers buckets orders by buyer (a member is entitled if isEntitled
// returns true for ANY of their orders, keeping that order's plan name), then
// resolves each member's name and emails. Any member-lookup API error fails the
// whole resolution.
//
// isEntitled is injected rather than calling internal/reconcile directly, so this
// package never depends on the reconcile package (which itself depends on this one
// for the snapshot step — a direct dependency would cycle).
func ResolveWixMembers(ctx context.Context, client MemberClient, orders []domain.Order, isEntitled func(domain.Order) bool) ([]WixMember, error) {
	type slot struct {
		planName string
		entitled bool
	}
	byMember := make(map[string]slot)
	for _, o := range orders {
		if o.BuyerMemberID == "" {
			continue
		}
		entitled := isEntitled(o)
		prev, exists := byMember[o.BuyerMemberID]
		if !exists || (entitled && !prev.entitled) {
			byMember[o.BuyerMemberID] = slot{planName: o.PlanName, entitled: entitled}
		}
	}

	var (
		mu      sync.Mutex
		wg      sync.WaitGroup
		members []WixMember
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
			wm := WixMember{
				ID:        id,
				Name:      strings.TrimSpace(m.FirstName + " " + m.LastName),
				FirstName: m.FirstName,
				LastName:  m.LastName,
				Email:     m.PersonalEmail(),
				PlanName:  s.planName,
				Entitled:  s.entitled,
			}
			for _, e := range append([]string{m.LoginEmail}, m.Contacts...) {
				if n := NormEmail(e); n != "" {
					wm.Emails = append(wm.Emails, n)
				}
			}
			members = append(members, wm)
		}(memberID, s)
	}
	wg.Wait()
	if len(errs) > 0 {
		return nil, fmt.Errorf("resolving wix members: %d lookup(s) failed, first: %w", len(errs), errs[0])
	}
	sort.Slice(members, func(i, j int) bool { return members[i].Name < members[j].Name })
	return members, nil
}

// NormEmail lowercases and trims an email for use as a match key.
func NormEmail(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

// Cross-reference finding categories.
const (
	CategoryEntitledNoDoor       = "entitled_no_door"       // entitled Wix member, no UniFi entry at all
	CategoryUnentitledActiveDoor = "unentitled_active_door" // unentitled Wix member, still has an active door user
	CategoryOrphanActiveDoor     = "orphan_active_door"     // active UniFi user with no matching Wix member
	CategoryUnmatchable          = "unmatchable"            // excluded from matching (no email, or org-domain on the UniFi side)
)

// Finding is one structured cross-reference result, from either the Wix or the
// UniFi side.
type Finding struct {
	Category    string
	Source      string // "wix" | "unifi"
	Name        string
	Email       string
	PlanName    string // wix side only
	Entitled    bool   // wix side only
	UnifiID     string // unifi side only
	UnifiStatus string // unifi side only
	Detail      string // e.g. "no email"
}

// CrossReference matches Wix members to UniFi door users by email and returns the
// mismatch findings. A UniFi email is matchable only if non-empty and not on the
// org domain (the reconciler matches on the member's personal email); a Wix member
// is matchable if any email is known. Unmatchable entries get their own category so
// they are reported rather than silently miscounted.
func CrossReference(users []unifi.User, orgDomain string, members []WixMember) []Finding {
	domain := strings.ToLower(strings.TrimSpace(orgDomain))
	matchableEmail := func(e string) bool {
		return e != "" && !(domain != "" && EmailHasDomain(e, domain))
	}

	activeByEmail := make(map[string]bool) // matchable emails of ACTIVE door users
	anyByEmail := make(map[string]bool)    // matchable emails of all door users
	var matchableActive, unmatchableActive []unifi.User
	for _, u := range users {
		e := NormEmail(u.Email)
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
		for _, e := range m.Emails {
			wixEmails[e] = true
		}
	}

	matchesAny := func(m WixMember, set map[string]bool) bool {
		for _, e := range m.Emails {
			if set[e] {
				return true
			}
		}
		return false
	}

	var findings []Finding

	for _, m := range members {
		switch {
		case len(m.Emails) == 0:
			if m.Entitled {
				findings = append(findings, Finding{
					Category: CategoryUnmatchable, Source: "wix", Name: m.Name,
					PlanName: m.PlanName, Entitled: true, Detail: "no email",
				})
			}
		case m.Entitled && !matchesAny(m, anyByEmail):
			findings = append(findings, Finding{
				Category: CategoryEntitledNoDoor, Source: "wix", Name: m.Name,
				Email: m.Email, PlanName: m.PlanName, Entitled: true,
			})
		case !m.Entitled && matchesAny(m, activeByEmail):
			findings = append(findings, Finding{
				Category: CategoryUnentitledActiveDoor, Source: "wix", Name: m.Name,
				Email: m.Email, PlanName: m.PlanName, Entitled: false,
			})
		}
	}
	for _, u := range matchableActive {
		if !wixEmails[NormEmail(u.Email)] {
			findings = append(findings, Finding{
				Category: CategoryOrphanActiveDoor, Source: "unifi", Name: DisplayName(u),
				Email: u.Email, UnifiID: u.ID, UnifiStatus: u.Status,
			})
		}
	}
	for _, u := range unmatchableActive {
		findings = append(findings, Finding{
			Category: CategoryUnmatchable, Source: "unifi", Name: DisplayName(u),
			Email: u.Email, UnifiID: u.ID, UnifiStatus: u.Status, Detail: "unifi",
		})
	}

	return findings
}

// DisplayName picks the best human-readable name for a door user.
func DisplayName(u unifi.User) string {
	if u.FullName != "" {
		return u.FullName
	}
	return strings.TrimSpace(u.FirstName + " " + u.LastName)
}
