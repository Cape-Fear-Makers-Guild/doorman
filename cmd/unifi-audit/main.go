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
// When WIX_API_KEY and WIX_SITE_ID are also set, it additionally pulls membership
// data from Wix and cross-references it against the door users by email, reporting
// entitled members with no door access, unentitled members who can still open
// doors, active door users with no membership, and entries that cannot be matched.
//
// A user can appear in several groups; a per-group summary count is printed at the
// end. All calls are read-only — the UniFi token needs only People & Groups View
// and Access Policy View, and the Wix key only read access. The process exits
// non-zero on any API/IO error, and (with -fail-on-findings) when any user is
// flagged, so it can run in CI/cron.
//
// By default it reads the live UniFi API. With -from-file it instead reads a JSON
// array of users from a file (e.g. internal/unifi/testdata/users.json), acting as
// a built-in mock that needs no UniFi credentials (the Wix cross-reference, if
// enabled, still calls the live Wix API).
//
// Usage:
//
//	# live API, optionally with the Wix cross-reference
//	UNIFI_BASE_URL=https://<console-ip>:12445 UNIFI_BEARER_TOKEN=... \
//	  [UNIFI_TLS_INSECURE=true] [UNIFI_BASE_ACCESS_POLICY_ID=...] \
//	  [WIX_API_KEY=... WIX_SITE_ID=...] \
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
	"github.com/cfmakers/doorman/internal/wix"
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

	wixKey, wixSite := os.Getenv("WIX_API_KEY"), os.Getenv("WIX_SITE_ID")
	if (wixKey == "") != (wixSite == "") {
		fmt.Fprintln(os.Stderr, "error: WIX_API_KEY and WIX_SITE_ID must be set together")
		os.Exit(1)
	}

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
	sort.Slice(users, func(i, j int) bool { return displayName(users[i]) < displayName(users[j]) })

	// --- 1. Bad-state checks ---
	sections := badStateGroups(audit(users, *orgDomain, *policyID), *policyID)
	for _, g := range sections {
		g.print()
	}

	// --- 2. Optional Wix cross-reference ---
	if wixKey != "" {
		members, err := resolveWixMembers(ctx, wix.New(wixKey, wixSite))
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		cross := crossReference(users, *orgDomain, members)
		for _, g := range cross {
			g.print()
		}
		sections = append(sections, cross...)
	} else {
		fmt.Println("\n(skipping Wix cross-reference: WIX_API_KEY/WIX_SITE_ID not set)")
	}

	// --- 3. Summary ---
	fmt.Println("\nSummary:")
	total := 0
	for _, g := range sections {
		fmt.Printf("  %3d  %s\n", len(g.lines), g.header)
		total += len(g.lines)
	}
	fmt.Printf("%d finding(s); %d door user(s) audited\n", total, len(users))

	if *failOnFindings && total > 0 {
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

// group is one report section: a header and the already-formatted lines under it.
type group struct {
	header string
	lines  []string
}

func (g group) print() {
	fmt.Printf("\n╔══════════════════════════════════════════════════════════╗\n")
	fmt.Printf("║  %s (%d)\n", g.header, len(g.lines))
	fmt.Printf("╚══════════════════════════════════════════════════════════╝\n")
	if len(g.lines) == 0 {
		fmt.Println("  (none)")
		return
	}
	for _, l := range g.lines {
		fmt.Println(l)
	}
}

// badStateGroups renders the classified bad-state users as report sections. The
// missing-policy section is omitted entirely when the check is disabled.
func badStateGroups(classified map[problem][]unifi.User, policyID string) []group {
	var groups []group
	for _, p := range problemOrder {
		if p == missingPolicy && policyID == "" {
			continue
		}
		g := group{header: p.title()}
		for _, u := range classified[p] {
			g.lines = append(g.lines, unifiLine(u))
		}
		groups = append(groups, g)
	}
	return groups
}

func unifiLine(u unifi.User) string {
	return fmt.Sprintf("  %-26s  %-32s  %-11s  %s",
		orPlaceholder(displayName(u), "(no name)"),
		orPlaceholder(u.Email, "(no email)"),
		u.Status,
		credentialSummary(u))
}

func displayName(u unifi.User) string {
	if u.FullName != "" {
		return u.FullName
	}
	return strings.TrimSpace(u.FirstName + " " + u.LastName)
}

// credentialSummary renders which access methods the user holds, e.g.
// "PIN+NFC" or "(no access method)".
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

func orPlaceholder(s, placeholder string) string {
	if strings.TrimSpace(s) == "" {
		return placeholder
	}
	return s
}
