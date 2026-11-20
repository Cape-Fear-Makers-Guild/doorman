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

// DisplayName picks the best human-readable name for a door user.
func DisplayName(u unifi.User) string {
	if u.FullName != "" {
		return u.FullName
	}
	return strings.TrimSpace(u.FirstName + " " + u.LastName)
}
