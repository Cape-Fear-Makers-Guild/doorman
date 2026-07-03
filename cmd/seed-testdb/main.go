// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

// Command seed-testdb populates a local SQLite database with realistic dashboard
// data derived from the committed UniFi fixture
// (internal/unifi/testdata/users.json), for exercising `doorman serve` without
// any Wix/Google/UniFi credentials.
//
// It runs the real internal/audit classification logic against the fixture, so
// the flagged problems are actually correct rather than hand-typed guesses. On
// top of the 13 fixture users (one member each) it adds a manual member with a
// missing UniFi account, a few deliberate cross-system drift scenarios (Google
// suspended while UniFi is still active, Wix unentitled while still active, a
// Wix order ending soon), three unmatched/orphan entries, and a handful of
// reconcile_runs history rows.
//
// Usage:
//
//	go run ./cmd/seed-testdb                       # writes ./doorman.db
//	go run ./cmd/seed-testdb -db-path /tmp/test.db
//	go run ./cmd/seed-testdb -force                # overwrite an existing file
//
// Then serve it read-only (no integration credentials needed):
//
//	WEB_ADDR=:8080 WEB_PASSWORD=devpass STATE_DB_PATH=./doorman.db doorman serve
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/cfmakers/doorman/internal/audit"
	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
)

// orgDomain matches the fixture's built-in "bad" org-domain email cases.
const orgDomain = "testmakers.org"

// policyID is the base access policy every fixture user except #13 holds.
const policyID = "aaaaaaaa-0000-0000-0000-000000000001"

func main() {
	dbPath := flag.String("db-path", "./doorman.db", "path to write the seeded SQLite database")
	fixturePath := flag.String("fixture", "internal/unifi/testdata/users.json",
		"path to the UniFi user fixture (a bare JSON array, run from the repo root)")
	force := flag.Bool("force", false, "overwrite db-path if it already exists")
	flag.Parse()

	if _, err := os.Stat(*dbPath); err == nil && !*force {
		fmt.Fprintf(os.Stderr, "error: %s already exists (pass -force to overwrite)\n", *dbPath)
		os.Exit(1)
	}
	if err := os.Remove(*dbPath); err != nil && !os.IsNotExist(err) {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}

	if err := seed(*dbPath, *fixturePath); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func seed(dbPath, fixturePath string) error {
	ctx := context.Background()

	fixtureUsers, err := audit.FileLister{Path: fixturePath}.ListUsers(ctx)
	if err != nil {
		return fmt.Errorf("load fixture: %w", err)
	}
	classified := audit.Classify(fixtureUsers, orgDomain, policyID)
	problemsByID := map[string][]string{}
	for _, p := range audit.ProblemOrder {
		for _, u := range classified[p] {
			problemsByID[u.ID] = append(problemsByID[u.ID], p.Code())
		}
	}

	st, err := store.OpenSQLite(dbPath)
	if err != nil {
		return fmt.Errorf("open %s: %w", dbPath, err)
	}
	defer st.Close()

	now := time.Now()
	var statuses []domain.MemberStatus

	// personalEmail is what Wix actually has on file for each fixture user — for
	// the fixture's "bad" cases (org-domain or missing email on the UniFi side)
	// this deliberately differs from the UniFi record, to demonstrate drift.
	personalEmail := map[string]string{
		"00000000-0000-0000-0000-000000000001": "alice.nguyen@example.com",
		"00000000-0000-0000-0000-000000000002": "bob.okafor@example.com",
		"00000000-0000-0000-0000-000000000003": "carol.petrov@gmail.com",
		"00000000-0000-0000-0000-000000000004": "dave.santos@gmail.com",
		"00000000-0000-0000-0000-000000000005": "erin.johanssen@gmail.com",
		"00000000-0000-0000-0000-000000000006": "frank.mbeki@gmail.com",
		"00000000-0000-0000-0000-000000000007": "grayson.wills@example.com",
		"00000000-0000-0000-0000-000000000008": "haruto.kim@example.com",
		"00000000-0000-0000-0000-000000000009": "iris.yamamoto@example.com",
		"00000000-0000-0000-0000-000000000010": "jae.park@example.com",
		"00000000-0000-0000-0000-000000000011": "keiko.rossi@gmail.com",
		"00000000-0000-0000-0000-000000000012": "lena.kovac@gmail.com",
		"00000000-0000-0000-0000-000000000013": "mateo.alvarez@example.com",
	}
	// realName fixes the "no name" fixture case (#7) for the member record
	// itself — Wix has the real name even though it's missing on the UniFi side.
	realName := map[string][2]string{
		"00000000-0000-0000-0000-000000000007": {"Grayson", "Wills"},
	}
	plans := []string{"Maker Membership", "Founding Member", "Maker Membership", "Student Membership"}

	for i, u := range fixtureUsers {
		first, last := u.FirstName, u.LastName
		if rn, ok := realName[u.ID]; ok {
			first, last = rn[0], rn[1]
		}
		googleEmail := fmt.Sprintf("user%02d@%s", i+1, orgDomain)
		if first != "" || last != "" {
			googleEmail = fmt.Sprintf("%c%s@%s", first[0], last, orgDomain)
		}

		entitled := u.IsActive()
		wixStatus := "ACTIVE"
		memberStatus := domain.StatusMemberActive
		googleSuspended := false
		if !u.IsActive() {
			wixStatus = "CANCELED"
			memberStatus = domain.StatusMemberSuspended
			googleSuspended = true
		}

		var endDate *time.Time
		switch u.ID {
		case "00000000-0000-0000-0000-000000000001":
			// Demo the "ending soon" flag on an otherwise-clean member.
			wixStatus = "CANCELED"
			t := now.Add(5 * 24 * time.Hour)
			endDate = &t
		case "00000000-0000-0000-0000-000000000008":
			// Demo Google/UniFi drift: suspended in Google, still active in UniFi.
			googleSuspended = true
		case "00000000-0000-0000-0000-000000000009":
			// Demo "unentitled but still active": Wix says no, the others say yes.
			entitled = false
			wixStatus = "ENDED"
		}

		m := &domain.Member{
			WixMemberID:   "wix-" + u.ID[len(u.ID)-4:],
			GoogleEmail:   googleEmail,
			GoogleUserID:  "gid-" + u.ID,
			UnifiUserID:   u.ID,
			FirstName:     first,
			LastName:      last,
			PersonalEmail: personalEmail[u.ID],
			PlanName:      plans[i%len(plans)],
			ManagedBy:     domain.ManagedByWix,
			Status:        memberStatus,
			WelcomeSent:   true,
		}
		if err := st.Upsert(ctx, m); err != nil {
			return fmt.Errorf("upsert %s: %w", googleEmail, err)
		}

		problems := append([]string{}, problemsByID[u.ID]...)
		switch u.ID {
		case "00000000-0000-0000-0000-000000000008":
			problems = append(problems, "google_suspended_drift")
		case "00000000-0000-0000-0000-000000000009":
			problems = append(problems, "unentitled_still_active")
		}
		if endDate != nil {
			problems = append(problems, "wix_ending_soon")
		}

		statuses = append(statuses, domain.MemberStatus{
			MemberID:          m.ID,
			WixOrderStatus:    wixStatus,
			WixPlanName:       m.PlanName,
			WixEndDate:        endDate,
			WixEntitled:       entitled,
			GoogleExists:      true,
			GoogleSuspended:   googleSuspended,
			UnifiExists:       true,
			UnifiStatus:       u.Status,
			UnifiHasPIN:       u.HasPIN(),
			UnifiHasNFC:       u.HasNFC(),
			UnifiHasTouchPass: u.HasTouchPass(),
			UnifiHasPolicy:    u.HasPolicy(policyID),
			Problems:          problems,
			SnapshotAt:        now,
		})
	}

	// One manual member with a gap, to show the "manual" badge + missing_unifi_account.
	manual := &domain.Member{
		GoogleEmail:   "priya.shah@" + orgDomain,
		GoogleUserID:  "gid-priya",
		FirstName:     "Priya",
		LastName:      "Shah",
		PersonalEmail: "priya.shah@gmail.com",
		ManagedBy:     domain.ManagedByManual,
		Status:        domain.StatusMemberActive,
		WelcomeSent:   true,
	}
	if err := st.Upsert(ctx, manual); err != nil {
		return fmt.Errorf("upsert manual member: %w", err)
	}
	statuses = append(statuses, domain.MemberStatus{
		MemberID:     manual.ID,
		GoogleExists: true,
		Problems:     []string{"missing_unifi_account"},
		SnapshotAt:   now,
	})

	unmatched := []domain.UnmatchedEntry{
		{Source: "unifi", Problem: "orphan_active_door", Label: "Nora Fields", Email: "nora.fields@personal.com", SnapshotAt: now},
		{Source: "google", Problem: "orphan_account", Label: "Sandbox Test", Email: "sandbox-test@" + orgDomain, SnapshotAt: now},
		{Source: "wix", Problem: "entitled_not_provisioned", Label: "Owen Brooks", Email: "owen.brooks@example.com", Detail: "Maker Membership", SnapshotAt: now},
	}
	if err := st.SaveSnapshot(ctx, statuses, unmatched); err != nil {
		return fmt.Errorf("save snapshot: %w", err)
	}

	runs := []domain.ReconcileRun{
		{StartedAt: now.Add(-3 * time.Hour), Duration: 2100 * time.Millisecond, Entitled: 11, WelcomeSent: 0},
		{StartedAt: now.Add(-2 * time.Hour), Duration: 1950 * time.Millisecond, Entitled: 11, Provisioned: 1, WelcomeSent: 1},
		{StartedAt: now.Add(-1 * time.Hour), Duration: 4200 * time.Millisecond, Entitled: 10, Suspended: 1, Errors: 1},
		{StartedAt: now, Duration: 2300 * time.Millisecond, Entitled: 11},
	}
	for _, r := range runs {
		if err := st.SaveReconcileRun(ctx, r); err != nil {
			return fmt.Errorf("save reconcile run: %w", err)
		}
	}

	fmt.Printf("seeded %s: %d members, %d unmatched entries, %d reconcile runs\n",
		dbPath, len(statuses), len(unmatched), len(runs))
	return nil
}
