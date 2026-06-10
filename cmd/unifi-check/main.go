// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Command unifi-check is a one-shot E2E smoke test for the UniFi Access integration.
// By default it is read-only: it lists every door user and prints a human-readable
// active/deactivated summary with each user's PIN state and access policies (PIN
// assignment itself is intentionally manual per PLAN §8, so the check reports PIN
// presence rather than writing PINs).
//
// With -roundtrip it additionally creates a disposable test user on the real
// controller, assigns the base access policy, deactivates and reactivates it, and
// verifies each step by reading the user back. The developer API has no delete, so
// the test user is left DEACTIVATED; remove it in the UniFi console if desired.
//
// All calls go to the real UniFi API — no mocks. Exits non-zero on any API error.
//
// Usage:
//
//	UNIFI_BASE_URL=https://<console-ip>:12445 UNIFI_BEARER_TOKEN=... \
//	  [UNIFI_TLS_INSECURE=true] [UNIFI_BASE_ACCESS_POLICY_ID=...] \
//	  go run ./cmd/unifi-check [-roundtrip]
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cfmakers/doorman/internal/unifi"
)

func main() {
	roundtrip := flag.Bool("roundtrip", false,
		"also create/assign-policy/deactivate/reactivate a disposable test user (writes to the controller)")
	flag.Parse()

	baseURL := os.Getenv("UNIFI_BASE_URL")
	token := os.Getenv("UNIFI_BEARER_TOKEN")
	policyID := os.Getenv("UNIFI_BASE_ACCESS_POLICY_ID")
	if baseURL == "" || token == "" {
		fmt.Fprintln(os.Stderr, "error: UNIFI_BASE_URL and UNIFI_BEARER_TOKEN must be set")
		os.Exit(1)
	}
	tlsInsecure := false
	if v := os.Getenv("UNIFI_TLS_INSECURE"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: invalid UNIFI_TLS_INSECURE %q: want true/false\n", v)
			os.Exit(1)
		}
		tlsInsecure = b
	}
	if *roundtrip && policyID == "" {
		fmt.Fprintln(os.Stderr, "error: -roundtrip requires UNIFI_BASE_ACCESS_POLICY_ID")
		os.Exit(1)
	}

	ctx := context.Background()
	client := unifi.New(baseURL, token, tlsInsecure)

	// --- 1. List all door users ---
	fmt.Println("==> listing all door users (paginated, policies expanded)…")
	users, err := client.ListUsers(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	fmt.Printf("    %d user(s) found\n", len(users))

	var active, deactivated []unifi.User
	for _, u := range users {
		if u.Status == unifi.StatusActive {
			active = append(active, u)
		} else {
			deactivated = append(deactivated, u)
		}
	}
	sortUsers := func(list []unifi.User) {
		sort.Slice(list, func(i, j int) bool { return displayName(list[i]) < displayName(list[j]) })
	}
	sortUsers(active)
	sortUsers(deactivated)

	fmt.Printf("\n╔══════════════════════════════════════════════════════════╗\n")
	fmt.Printf("║  ACTIVE DOOR USERS (%d)\n", len(active))
	fmt.Printf("╚══════════════════════════════════════════════════════════╝\n")
	printGroup(active, policyID)

	fmt.Printf("\n╔══════════════════════════════════════════════════════════╗\n")
	fmt.Printf("║  DEACTIVATED DOOR USERS (%d)\n", len(deactivated))
	fmt.Printf("╚══════════════════════════════════════════════════════════╝\n")
	printGroup(deactivated, policyID)

	if policyID != "" {
		withBase := 0
		for _, u := range active {
			if u.HasPolicy(policyID) {
				withBase++
			}
		}
		fmt.Printf("\n%d/%d active user(s) have the base access policy (%s)\n",
			withBase, len(active), policyID)
	}

	// --- 2. Optional write round-trip ---
	if *roundtrip {
		if err := runRoundtrip(ctx, client, policyID); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
	}
}

func displayName(u unifi.User) string {
	if u.FullName != "" {
		return u.FullName
	}
	return strings.TrimSpace(u.FirstName + " " + u.LastName)
}

func printGroup(users []unifi.User, policyID string) {
	if len(users) == 0 {
		fmt.Println("  (none)")
		return
	}
	for _, u := range users {
		name := displayName(u)
		if name == "" {
			name = "(no name)"
		}
		pin := "PIN:no "
		if u.HasPIN() {
			pin = "PIN:yes"
		}
		var policies []string
		for _, p := range u.AccessPolicies {
			n := p.Name
			if n == "" {
				n = p.ID
			}
			if policyID != "" && p.ID == policyID {
				n += " ✓base"
			}
			policies = append(policies, n)
		}
		policyCol := strings.Join(policies, ", ")
		if policyCol == "" {
			policyCol = "(no policies)"
		}
		fmt.Printf("  %-28s  %-32s  %s  %s\n", name, u.Email, pin, policyCol)
	}
}

// runRoundtrip exercises the full mutation surface the reconciler uses: create,
// assign the base policy, deactivate, reactivate — verifying each step by reading
// the user back. The test user is left DEACTIVATED (the API has no delete).
func runRoundtrip(ctx context.Context, client *unifi.HTTPClient, policyID string) error {
	ts := time.Now().Format("20060102-150405")
	first, last := "Doorman", "Smoketest-"+ts
	email := fmt.Sprintf("doorman-smoketest+%s@example.com", ts)

	fmt.Printf("\n==> round-trip: creating test user %s %s <%s>…\n", first, last, email)
	id, err := client.CreateUser(ctx, first, last, email)
	if err != nil {
		return err
	}
	fmt.Printf("    ✓ created (id=%s)\n", id)

	verify := func(step string, want func(unifi.User) error) error {
		u, err := client.GetUser(ctx, id)
		if err != nil {
			return fmt.Errorf("%s: read-back failed: %w", step, err)
		}
		if err := want(u); err != nil {
			return fmt.Errorf("%s: %w", step, err)
		}
		fmt.Printf("    ✓ %s verified\n", step)
		return nil
	}
	wantStatus := func(want string) func(unifi.User) error {
		return func(u unifi.User) error {
			if u.Status != want {
				return fmt.Errorf("status = %q, want %q", u.Status, want)
			}
			return nil
		}
	}

	if err := verify("create", wantStatus(unifi.StatusActive)); err != nil {
		return err
	}

	fmt.Println("==> assigning base access policy…")
	if err := client.AssignPolicy(ctx, id, policyID); err != nil {
		return err
	}
	if err := verify("assign policy", func(u unifi.User) error {
		if !u.HasPolicy(policyID) {
			return fmt.Errorf("policy %s not present on user", policyID)
		}
		return nil
	}); err != nil {
		return err
	}

	fmt.Println("==> deactivating…")
	if err := client.Deactivate(ctx, id); err != nil {
		return err
	}
	if err := verify("deactivate", wantStatus(unifi.StatusDeactivated)); err != nil {
		return err
	}

	fmt.Println("==> reactivating…")
	if err := client.Reactivate(ctx, id); err != nil {
		return err
	}
	if err := verify("reactivate", wantStatus(unifi.StatusActive)); err != nil {
		return err
	}

	fmt.Println("==> deactivating again (final state)…")
	if err := client.Deactivate(ctx, id); err != nil {
		return err
	}
	if err := verify("final deactivate", wantStatus(unifi.StatusDeactivated)); err != nil {
		return err
	}

	fmt.Printf("\nround-trip passed; test user %s left DEACTIVATED — delete it in the UniFi console if desired\n", id)
	return nil
}
