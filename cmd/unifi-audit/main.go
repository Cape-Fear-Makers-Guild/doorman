// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Command unifi-audit is a one-shot, read-only health check for UniFi Access
// door users. It lists users in a "bad" state and prints a human-readable report
// grouped by problem:
//
//   - no access method (no PIN, NFC card, or Touch Pass — holds a policy but
//     cannot open any door)
//   - missing the expected base access policy (when -policy-id is set)
//   - an org-domain email address (door users should carry a personal email; the
//     reconciler matches on it, so a cfmakers.com address is stale/hand-created)
//   - no email address
//   - no first or last name
//
// A user may appear in several groups; a per-group summary count is printed at
// the end. All calls are read-only — the token needs only People & Groups View
// and Access Policy View. The process exits non-zero on any API/IO error, and
// (with -fail-on-findings) when any user is flagged, so it can run in CI/cron.
//
// By default it reads the live UniFi API. With -from-file it instead reads a JSON
// array of users from a file (e.g. internal/unifi/testdata/users.json), acting as
// a built-in mock that needs no credentials.
//
// Usage:
//
//	# live API
//	UNIFI_BASE_URL=https://<console-ip>:12445 UNIFI_BEARER_TOKEN=... \
//	  [UNIFI_TLS_INSECURE=true] [UNIFI_BASE_ACCESS_POLICY_ID=...] \
//	  go run ./cmd/unifi-audit [-fail-on-findings]
//
//	# offline, against the committed fixture
//	go run ./cmd/unifi-audit -from-file internal/unifi/testdata/users.json \
//	  -org-domain testmakers.org -policy-id aaaaaaaa-0000-0000-0000-000000000001
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/cfmakers/doorman/internal/unifi"
)

func main() {
	fromFile := flag.String("from-file", "",
		"read users from this JSON file (a bare array, like internal/unifi/testdata/users.json) instead of the live API")
	orgDomain := flag.String("org-domain", "cfmakers.com",
		"email domain treated as org-owned/stale (door users should use a personal address)")
	policyID := flag.String("policy-id", os.Getenv("UNIFI_BASE_ACCESS_POLICY_ID"),
		"expected base access policy ID; active users missing it are flagged (defaults to $UNIFI_BASE_ACCESS_POLICY_ID; empty disables the check)")
	failOnFindings := flag.Bool("fail-on-findings", false,
		"exit non-zero (2) if any user is flagged, for use as a CI/cron health check")
	flag.Parse()

	lister, err := newLister(*fromFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}

	ctx := context.Background()
	if *fromFile != "" {
		fmt.Printf("==> auditing door users from %s…\n", *fromFile)
	} else {
		fmt.Println("==> auditing door users from the UniFi API…")
	}
	users, err := lister.ListUsers(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	fmt.Printf("    %d user(s) found\n", len(users))

	groups := audit(users, *orgDomain, *policyID)
	flagged := report(groups, *policyID)

	if *failOnFindings && flagged > 0 {
		os.Exit(2)
	}
}

// newLister picks the user source: a JSON file when fromFile is set, otherwise
// the live UniFi API (configured exactly like unifi-check).
func newLister(fromFile string) (userLister, error) {
	if fromFile != "" {
		return fileLister{path: fromFile}, nil
	}

	baseURL := os.Getenv("UNIFI_BASE_URL")
	token := os.Getenv("UNIFI_BEARER_TOKEN")
	if baseURL == "" || token == "" {
		return nil, fmt.Errorf("UNIFI_BASE_URL and UNIFI_BEARER_TOKEN must be set (or use -from-file)")
	}
	tlsInsecure := false
	if v := os.Getenv("UNIFI_TLS_INSECURE"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("invalid UNIFI_TLS_INSECURE %q: want true/false", v)
		}
		tlsInsecure = b
	}
	return unifi.New(baseURL, token, tlsInsecure), nil
}

// report prints one section per non-empty problem group plus a summary, and
// returns the number of distinct users flagged.
func report(groups map[problem][]unifi.User, policyID string) int {
	flaggedIDs := make(map[string]struct{})

	for _, p := range problemOrder {
		users := groups[p]
		if len(users) == 0 {
			continue
		}
		sort.Slice(users, func(i, j int) bool { return displayName(users[i]) < displayName(users[j]) })

		fmt.Printf("\n╔══════════════════════════════════════════════════════════╗\n")
		fmt.Printf("║  %s (%d)\n", p.title(), len(users))
		fmt.Printf("╚══════════════════════════════════════════════════════════╝\n")
		for _, u := range users {
			fmt.Printf("  %-28s  %-34s  %s\n", nameOrPlaceholder(u), emailOrPlaceholder(u), credentialSummary(u))
			flaggedIDs[u.ID] = struct{}{}
		}
	}

	fmt.Printf("\n╔══════════════════════════════════════════════════════════╗\n")
	fmt.Printf("║  SUMMARY\n")
	fmt.Printf("╚══════════════════════════════════════════════════════════╝\n")
	for _, p := range problemOrder {
		if p == missingPolicy && policyID == "" {
			fmt.Printf("  %-46s  (skipped: no -policy-id)\n", p.title())
			continue
		}
		fmt.Printf("  %-46s  %d\n", p.title(), len(groups[p]))
	}
	fmt.Printf("\n  %d distinct user(s) flagged\n", len(flaggedIDs))
	return len(flaggedIDs)
}

func displayName(u unifi.User) string {
	if u.FullName != "" {
		return u.FullName
	}
	return strings.TrimSpace(u.FirstName + " " + u.LastName)
}

func nameOrPlaceholder(u unifi.User) string {
	if name := displayName(u); name != "" {
		return name
	}
	return "(no name)"
}

func emailOrPlaceholder(u unifi.User) string {
	if e := strings.TrimSpace(u.Email); e != "" {
		return e
	}
	return "(no email)"
}

// credentialSummary renders which access methods the user holds, e.g.
// "PIN+NFC" or "(none)".
func credentialSummary(u unifi.User) string {
	var methods []string
	if u.HasPIN() {
		methods = append(methods, "PIN")
	}
	if u.HasNFC() {
		methods = append(methods, "NFC")
	}
	if u.HasTouchPass() {
		methods = append(methods, "TouchPass")
	}
	if len(methods) == 0 {
		return "(no access method)"
	}
	return strings.Join(methods, "+")
}
