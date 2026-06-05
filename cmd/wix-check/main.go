// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Command wix-check is a one-shot E2E smoke test for the Wix integration.
// It fetches all pricing-plan orders, resolves member names, and prints a
// human-readable active/inactive summary. Requires WIX_API_KEY and WIX_SITE_ID.
//
// Usage:
//
//	WIX_API_KEY=... WIX_SITE_ID=... go run ./cmd/wix-check
package main

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
	"github.com/cfmakers/doorman/internal/wix"
)

type entry struct {
	memberID string
	name     string
	email    string
	planName string
	active   bool
	err      error
}

func main() {
	apiKey := os.Getenv("WIX_API_KEY")
	siteID := os.Getenv("WIX_SITE_ID")
	if apiKey == "" || siteID == "" {
		fmt.Fprintln(os.Stderr, "error: WIX_API_KEY and WIX_SITE_ID must be set")
		os.Exit(1)
	}

	ctx := context.Background()
	client := wix.New(apiKey, siteID)
	client.Verbose = true

	// --- 1. Fetch all orders ---
	fmt.Println("==> fetching all orders (paginated)…")
	orders, err := client.ListEntitlementOrders(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	// Print order status breakdown.
	statusCounts := make(map[domain.OrderStatus]int)
	for _, o := range orders {
		statusCounts[o.Status]++
	}
	fmt.Printf("    %d orders total", len(orders))
	for _, s := range []domain.OrderStatus{
		domain.StatusActive, domain.StatusCanceled,
		domain.StatusPaused, domain.StatusEnded, domain.StatusPending, domain.StatusDraft, domain.StatusUndefined,
	} {
		if n := statusCounts[s]; n > 0 {
			fmt.Printf("  %s=%d", s, n)
		}
	}
	fmt.Println()

	// Bucket by member: a member is entitled if ANY order passes IsEntitled.
	// Keep the representative order that best explains their status.
	type slot struct {
		order    domain.Order
		entitled bool
	}
	now := time.Now()
	byMember := make(map[string]slot)
	for _, o := range orders {
		entitled := reconcile.IsEntitled(o, now)
		prev, exists := byMember[o.BuyerMemberID]
		if !exists || (entitled && !prev.entitled) {
			byMember[o.BuyerMemberID] = slot{order: o, entitled: entitled}
		}
	}

	fmt.Printf("==> resolving %d unique member(s)…\n", len(byMember))

	// --- 2. Resolve all member names in parallel ---
	var (
		mu      sync.Mutex
		wg      sync.WaitGroup
		entries []entry
		sem     = make(chan struct{}, 5)
	)

	for memberID, s := range byMember {
		wg.Add(1)
		go func(id string, s slot) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			e := entry{
				memberID: id,
				planName: s.order.PlanName,
				active:   s.entitled,
			}
			m, merr := client.GetMember(ctx, id)
			if merr != nil {
				e.err = merr
			} else {
				e.name = strings.TrimSpace(m.FirstName + " " + m.LastName)
				e.email = m.PersonalEmail()
			}

			mu.Lock()
			entries = append(entries, e)
			mu.Unlock()
		}(memberID, s)
	}
	wg.Wait()

	// --- 3. Print summary ---
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].active != entries[j].active {
			return entries[i].active
		}
		return entries[i].name < entries[j].name
	})

	var active, inactive []entry
	for _, e := range entries {
		if e.active {
			active = append(active, e)
		} else {
			inactive = append(inactive, e)
		}
	}

	fmt.Printf("\n╔══════════════════════════════════════════════════════════╗\n")
	fmt.Printf("║  ACTIVE MEMBERS (%d)\n", len(active))
	fmt.Printf("╚══════════════════════════════════════════════════════════╝\n")
	printGroup(active)

	fmt.Printf("\n╔══════════════════════════════════════════════════════════╗\n")
	fmt.Printf("║  INACTIVE MEMBERS (%d)\n", len(inactive))
	fmt.Printf("╚══════════════════════════════════════════════════════════╝\n")
	printGroup(inactive)
}

func printGroup(entries []entry) {
	if len(entries) == 0 {
		fmt.Println("  (none)")
		return
	}
	for _, e := range entries {
		if e.err != nil {
			fmt.Printf("  %-36s  [lookup failed: %v]\n", e.memberID, e.err)
			continue
		}
		name := e.name
		if strings.TrimSpace(name) == "" {
			name = "(no name)"
		}
		fmt.Printf("  %-28s  %-36s  %s\n", name, e.email, e.planName)
	}
}
