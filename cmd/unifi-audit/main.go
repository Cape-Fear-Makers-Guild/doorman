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
// The classification and cross-reference logic lives in internal/audit, shared
// with the reconcile engine's dashboard snapshot step; this command is a thin
// CLI presentation layer over it.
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
	"time"

	"github.com/cfmakers/doorman/internal/audit"
	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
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
	sort.Slice(users, func(i, j int) bool { return audit.DisplayName(users[i]) < audit.DisplayName(users[j]) })
	byID := make(map[string]unifi.User, len(users))
	for _, u := range users {
		byID[u.ID] = u
	}

	// --- 1. Bad-state checks ---
	sections := badStateGroups(audit.Classify(users, *orgDomain, *policyID), *policyID)
	for _, g := range sections {
		g.print()
	}

	// --- 2. Optional Wix cross-reference ---
	if wixKey != "" {
		wixClient := wix.New(wixKey, wixSite)
		fmt.Println("\n==> fetching all Wix orders (paginated)…")
		orders, err := wixClient.ListEntitlementOrders(ctx)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		now := time.Now()
		fmt.Printf("    %d order(s); resolving members' names/emails…\n", len(orders))
		members, err := audit.ResolveWixMembers(ctx, wixClient, orders, func(o domain.Order) bool {
			return reconcile.IsEntitled(o, now)
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		fmt.Printf("    %d unique member(s)\n", len(members))

		findings := audit.CrossReference(users, *orgDomain, members)
		cross := crossRefGroups(findings, *orgDomain, byID)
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
func newLister(fromFile string) (audit.UserLister, error) {
	if fromFile != "" {
		return audit.FileLister{Path: fromFile}, nil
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
func badStateGroups(classified map[audit.Problem][]unifi.User, policyID string) []group {
	var groups []group
	for _, p := range audit.ProblemOrder {
		if p == audit.MissingPolicy && policyID == "" {
			continue
		}
		g := group{header: p.Title()}
		for _, u := range classified[p] {
			g.lines = append(g.lines, unifiLine(u))
		}
		groups = append(groups, g)
	}
	return groups
}

// crossRefGroups renders the cross-reference findings as the same four report
// sections the original tool printed. byID resolves a UniFi finding back to its
// full user record so the line can include the credential summary.
func crossRefGroups(findings []audit.Finding, orgDomain string, byID map[string]unifi.User) []group {
	noEntry := group{header: "ENTITLED WIX MEMBER WITH NO UNIFI ENTRY — can't be granted door access"}
	stillActive := group{header: "UNENTITLED WIX MEMBER WITH ACTIVE UNIFI USER — can still open doors"}
	noMember := group{header: "ACTIVE UNIFI USER WITH NO MATCHING WIX MEMBER — access without membership"}
	unmatchable := group{header: fmt.Sprintf(
		"UNMATCHABLE — excluded from cross-reference (no email, or @%s on the UniFi side)", orgDomain)}

	for _, f := range findings {
		switch f.Category {
		case audit.CategoryEntitledNoDoor:
			noEntry.lines = append(noEntry.lines, wixLine(f))
		case audit.CategoryUnentitledActiveDoor:
			stillActive.lines = append(stillActive.lines, wixLine(f))
		case audit.CategoryOrphanActiveDoor:
			noMember.lines = append(noMember.lines, unifiLine(byID[f.UnifiID]))
		case audit.CategoryUnmatchable:
			if f.Source == "wix" {
				unmatchable.lines = append(unmatchable.lines, wixLine(f)+"  [wix: no email]")
			} else {
				unmatchable.lines = append(unmatchable.lines, unifiLine(byID[f.UnifiID])+"  [unifi]")
			}
		}
	}
	return []group{noEntry, stillActive, noMember, unmatchable}
}

func wixLine(f audit.Finding) string {
	status := "unentitled"
	if f.Entitled {
		status = "entitled"
	}
	return fmt.Sprintf("  %-26s  %-32s  %s (%s)", orPlaceholder(f.Name, "(no name)"),
		orPlaceholder(f.Email, "(no email)"), status, orPlaceholder(f.PlanName, "no plan"))
}

func unifiLine(u unifi.User) string {
	return fmt.Sprintf("  %-26s  %-32s  %-11s  %s",
		orPlaceholder(audit.DisplayName(u), "(no name)"),
		orPlaceholder(u.Email, "(no email)"),
		u.Status,
		credentialSummary(u))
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
