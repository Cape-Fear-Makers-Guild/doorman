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
	"time"

	"github.com/cfmakers/doorman/internal/audit"
	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
	"github.com/cfmakers/doorman/internal/wix"
)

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

	// --- 2. Resolve all member names/emails ---
	now := time.Now()
	fmt.Println("==> resolving member(s)…")
	members, err := audit.ResolveWixMembers(ctx, client, orders, func(o domain.Order) bool {
		return reconcile.IsEntitled(o, now)
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	fmt.Printf("    %d unique member(s)\n", len(members))

	// --- 3. Print summary ---
	sort.Slice(members, func(i, j int) bool {
		if members[i].Entitled != members[j].Entitled {
			return members[i].Entitled
		}
		return members[i].Name < members[j].Name
	})

	var active, inactive []audit.WixMember
	for _, m := range members {
		if m.Entitled {
			active = append(active, m)
		} else {
			inactive = append(inactive, m)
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

func printGroup(members []audit.WixMember) {
	if len(members) == 0 {
		fmt.Println("  (none)")
		return
	}
	for _, m := range members {
		name := m.Name
		if strings.TrimSpace(name) == "" {
			name = "(no name)"
		}
		fmt.Printf("  %-28s  %-36s  %s\n", name, m.Email, m.PlanName)
	}
}
