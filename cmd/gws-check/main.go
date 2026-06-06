// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Command gws-check is a one-shot E2E smoke test for the Google Workspace integration.
// It lists all users in the domain via the Admin Directory API and prints a
// human-readable active/suspended summary. All calls go to the real API — no mocks.
//
// Usage:
//
//	GOOGLE_SA_JSON=/path/to/sa.json GOOGLE_ADMIN_EMAIL=admin@example.com go run ./cmd/gws-check
package main

import (
	"context"
	"fmt"
	"os"
	"sort"

	"github.com/cfmakers/doorman/internal/google"
	admin "google.golang.org/api/admin/directory/v1"
)

func main() {
	saJSON := os.Getenv("GOOGLE_SA_JSON")
	adminEmail := os.Getenv("GOOGLE_ADMIN_EMAIL")
	if saJSON == "" || adminEmail == "" {
		fmt.Fprintln(os.Stderr, "error: GOOGLE_SA_JSON and GOOGLE_ADMIN_EMAIL must be set")
		os.Exit(1)
	}

	ctx := context.Background()

	fmt.Println("==> authenticating with service account (read-only)…")
	svc, err := google.NewReadOnlyDirectory(ctx, saJSON, adminEmail)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}

	fmt.Println("==> listing all workspace users (paginated)…")
	users, err := svc.ListUsers(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	fmt.Printf("    %d user(s) found\n", len(users))

	var active, suspended []*admin.User
	for _, u := range users {
		if u.Suspended {
			suspended = append(suspended, u)
		} else {
			active = append(active, u)
		}
	}

	sortUsers := func(list []*admin.User) {
		sort.Slice(list, func(i, j int) bool {
			return list[i].PrimaryEmail < list[j].PrimaryEmail
		})
	}
	sortUsers(active)
	sortUsers(suspended)

	fmt.Printf("\n╔══════════════════════════════════════════════════════════╗\n")
	fmt.Printf("║  ACTIVE USERS (%d)\n", len(active))
	fmt.Printf("╚══════════════════════════════════════════════════════════╝\n")
	printGroup(active)

	fmt.Printf("\n╔══════════════════════════════════════════════════════════╗\n")
	fmt.Printf("║  SUSPENDED USERS (%d)\n", len(suspended))
	fmt.Printf("╚══════════════════════════════════════════════════════════╝\n")
	printGroup(suspended)
}

func printGroup(users []*admin.User) {
	if len(users) == 0 {
		fmt.Println("  (none)")
		return
	}
	for _, u := range users {
		name := u.Name.FullName
		if name == "" {
			name = "(no name)"
		}
		fmt.Printf("  %-30s  %s\n", name, u.PrimaryEmail)
	}
}
