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
// Wix order ending soon), a few unmatched/orphan entries, family-plan
// dependents for the /families page (issue #57/#129 — a three-member family on
// an entitled sponsor whose plan is ending soon, including a sponsor-fallback
// member; a two-dependent family on an unentitled sponsor; a dependent whose
// "sponsor" is a manual member and so can't sponsor; and an orphan whose
// sponsor row no longer exists), a family-match Links-page candidate, and a handful of reconcile_runs history rows —
// including read-only passes carrying a plan of pending actions (across every
// action type) so the /plan page and its per-pass detail view render
// meaningfully.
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
	"sort"
	"strings"
	"time"

	"github.com/cfmakers/doorman/internal/audit"
	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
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

	// Captured while seeding the 13 fixture members, for the active family-plan
	// dependent below (Frank Mbeki, the other sponsor used, is matched by last
	// name alone — the family-match tier doesn't need his id up front). Alice
	// Nguyen's last name doesn't collide with any of the unmatched-entry
	// fixtures below (several of which already use "Okafor").
	var aliceNguyenID, ivyID string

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
		if u.ID == "00000000-0000-0000-0000-000000000001" {
			aliceNguyenID = m.ID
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
			WixSubscriptionID: "sub-" + u.ID[len(u.ID)-4:],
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

	// Role members: door users in a UniFi user group carrying the base policy,
	// added by the sync pass. Theo's Intern role gets a Google account; Sammy's
	// mentor role is door-only. Nora left her group, so the next pass will
	// suspend her (the "no role" Wix badge + unentitled_still_active).
	for _, r := range []struct {
		first, last, user, role string
		google                  bool
	}{
		{"Theo", "Baker", "tbaker", "Intern", true},
		{"Sammy", "Lin", "slin", "Wired Wizards Mentor", false},
		{"Nora", "Quist", "nquist", "", false},
	} {
		m := &domain.Member{
			UnifiUserID:    "uid-" + r.user,
			FirstName:      r.first,
			LastName:       r.last,
			PersonalEmail:  strings.ToLower(r.first+"."+r.last) + "@gmail.com",
			ManagedBy:      domain.ManagedByUnifi,
			Status:         domain.StatusMemberActive,
			WelcomeSent:    true,
			GoogleFromRole: r.google,
		}
		if r.google {
			m.GoogleEmail, m.GoogleUserID = r.user+"@"+orgDomain, "gid-"+r.user
		}
		if err := st.Upsert(ctx, m); err != nil {
			return fmt.Errorf("upsert role member %s: %w", r.user, err)
		}
		ms := domain.MemberStatus{
			MemberID: m.ID, GoogleExists: r.google, UnifiExists: true, UnifiStatus: "ACTIVE",
			UnifiRole: r.role, WixEntitled: r.role != "", UnifiHasNFC: true, UnifiHasPolicy: r.role != "", SnapshotAt: now,
		}
		if r.role == "" {
			ms.Problems = []string{"unentitled_still_active"}
		}
		statuses = append(statuses, ms)
	}

	// A member whose stored UniFi id isn't on the controller (e.g. after the move
	// to a new controller, which assigns new ids) — shows stale_unifi_id.
	stale := &domain.Member{
		WixMemberID:   "wix-stale",
		GoogleEmail:   "obrandt@" + orgDomain,
		GoogleUserID:  "gid-owen",
		UnifiUserID:   "uid-old-controller-owen",
		FirstName:     "Owen",
		LastName:      "Brandt",
		PersonalEmail: "owen.brandt@gmail.com",
		PlanName:      "Maker Membership",
		ManagedBy:     domain.ManagedByWix,
		Status:        domain.StatusMemberActive,
		WelcomeSent:   true,
	}
	if err := st.Upsert(ctx, stale); err != nil {
		return fmt.Errorf("upsert stale-unifi member: %w", err)
	}
	statuses = append(statuses, domain.MemberStatus{
		MemberID:       stale.ID,
		WixOrderStatus: "ACTIVE",
		WixPlanName:    stale.PlanName,
		WixEntitled:    true,
		GoogleExists:   true,
		Problems:       []string{"stale_unifi_id"},
		SnapshotAt:     now,
	})

	// A former member with a stale UniFi id: suspended, so clearing it (singly
	// or with the Problems page's Clear all) just unflags them.
	staleFormer := &domain.Member{
		WixMemberID:   "wix-stale-former",
		GoogleEmail:   "pquill@" + orgDomain,
		GoogleUserID:  "gid-petra",
		UnifiUserID:   "uid-old-controller-petra",
		FirstName:     "Petra",
		LastName:      "Quill",
		PersonalEmail: "petra.quill@gmail.com",
		PlanName:      "Maker Membership",
		ManagedBy:     domain.ManagedByWix,
		Status:        domain.StatusMemberSuspended,
		WelcomeSent:   true,
	}
	if err := st.Upsert(ctx, staleFormer); err != nil {
		return fmt.Errorf("upsert suspended stale-unifi member: %w", err)
	}
	statuses = append(statuses, domain.MemberStatus{
		MemberID:        staleFormer.ID,
		WixOrderStatus:  "ENDED",
		WixPlanName:     staleFormer.PlanName,
		GoogleExists:    true,
		GoogleSuspended: true,
		Problems:        []string{"stale_unifi_id"},
		SnapshotAt:      now,
	})

	// A family-plan dependent (issue #57) whose access rides on Alice Nguyen's
	// entitled plan: active because the sponsor is active, no Wix order of its
	// own. Alice's own order is the "ending soon" demo above (CANCELED, 5 days
	// out) — a family dependent's entitlement cascades from the sponsor's
	// order, so Wanda's wix_ending_soon here demonstrates that cascade, not a
	// separate scenario.
	familyActive := &domain.Member{
		SponsorID:     aliceNguyenID,
		GoogleEmail:   "wanda.nguyen@" + orgDomain,
		GoogleUserID:  "gid-wanda",
		UnifiUserID:   "uid-wanda",
		FirstName:     "Wanda",
		LastName:      "Nguyen",
		PersonalEmail: "wanda.nguyen@gmail.com",
		ManagedBy:     domain.ManagedByFamily,
		Status:        domain.StatusMemberActive,
		WelcomeSent:   true,
	}
	if err := st.Upsert(ctx, familyActive); err != nil {
		return fmt.Errorf("upsert family dependent: %w", err)
	}
	sponsorEndDate := now.Add(5 * 24 * time.Hour)
	statuses = append(statuses, domain.MemberStatus{
		MemberID:       familyActive.ID,
		WixOrderStatus: "CANCELED",
		WixPlanName:    "Maker Membership",
		WixEndDate:     &sponsorEndDate,
		WixEntitled:    true,
		GoogleExists:   true,
		UnifiExists:    true,
		UnifiStatus:    "ACTIVE",
		UnifiHasPolicy: true,
		Problems:       []string{"wix_ending_soon"},
		SnapshotAt:     now,
	})

	// A family-plan dependent whose sponsor row no longer exists — demonstrates
	// the sponsor_missing fallback (suspended) and problem flag.
	familyOrphaned := &domain.Member{
		SponsorID:    "sponsor-does-not-exist",
		GoogleEmail:  "leo.ghost@" + orgDomain,
		GoogleUserID: "gid-leo",
		FirstName:    "Leo",
		LastName:     "Ghost",
		ManagedBy:    domain.ManagedByFamily,
		Status:       domain.StatusMemberSuspended,
		WelcomeSent:  true,
	}
	if err := st.Upsert(ctx, familyOrphaned); err != nil {
		return fmt.Errorf("upsert orphaned family dependent: %w", err)
	}
	statuses = append(statuses, domain.MemberStatus{
		MemberID:     familyOrphaned.ID,
		GoogleExists: true,
		Problems:     []string{"sponsor_missing"},
		SnapshotAt:   now,
	})

	// A link-only member (created via /links, not full Wix contact/order sync)
	// whose Wix contact has no first/last name on file — demonstrates the
	// problems page's "no name on file" section.
	noName := &domain.Member{
		WixMemberID:   "wix-noname",
		UnifiUserID:   "uid-noname",
		PersonalEmail: "unnamed.member@gmail.com",
		ManagedBy:     domain.ManagedByWix,
		Status:        domain.StatusMemberActive,
		WelcomeSent:   true,
	}
	if err := st.Upsert(ctx, noName); err != nil {
		return fmt.Errorf("upsert no-name member: %w", err)
	}
	statuses = append(statuses, domain.MemberStatus{
		MemberID:       noName.ID,
		WixOrderStatus: "ACTIVE",
		WixPlanName:    "Maker Membership",
		WixEntitled:    true,
		UnifiExists:    true,
		UnifiStatus:    "ACTIVE",
		UnifiHasPolicy: true,
		Problems:       []string{"missing_google_account"},
		SnapshotAt:     now,
	})

	// Two "no longer entitled" members for the /plan page's deprovision group,
	// demonstrating the Google/UniFi badges: Sofia is still fully active in
	// both systems, so suspending her is a real external change; Felix was
	// already suspended/deactivated in both long ago, so his "suspend" only
	// catches up doorman's own record. Both are still Status=active locally —
	// that's the state the plan is proposing to fix.
	sofia := &domain.Member{
		ID:            "seed-sofia",
		GoogleEmail:   "smarino@" + orgDomain,
		GoogleUserID:  "gid-sofia",
		UnifiUserID:   "uid-sofia",
		FirstName:     "Sofia",
		LastName:      "Marino",
		PersonalEmail: "sofia.marino@gmail.com",
		PlanName:      "Maker Membership",
		ManagedBy:     domain.ManagedByWix,
		Status:        domain.StatusMemberActive,
		WelcomeSent:   true,
	}
	if err := st.Upsert(ctx, sofia); err != nil {
		return fmt.Errorf("upsert sofia: %w", err)
	}
	statuses = append(statuses, domain.MemberStatus{
		MemberID:       sofia.ID,
		WixOrderStatus: "CANCELED",
		WixPlanName:    sofia.PlanName,
		GoogleExists:   true,
		UnifiExists:    true,
		UnifiStatus:    "ACTIVE",
		UnifiHasPolicy: true,
		SnapshotAt:     now,
	})

	felix := &domain.Member{
		ID:            "seed-felix",
		GoogleEmail:   "fito@" + orgDomain,
		GoogleUserID:  "gid-felix",
		UnifiUserID:   "uid-felix",
		FirstName:     "Felix",
		LastName:      "Ito",
		PersonalEmail: "felix.ito@gmail.com",
		PlanName:      "Maker Membership",
		ManagedBy:     domain.ManagedByWix,
		Status:        domain.StatusMemberActive,
		WelcomeSent:   true,
	}
	if err := st.Upsert(ctx, felix); err != nil {
		return fmt.Errorf("upsert felix: %w", err)
	}
	statuses = append(statuses, domain.MemberStatus{
		MemberID:        felix.ID,
		WixOrderStatus:  "CANCELED",
		WixPlanName:     felix.PlanName,
		GoogleExists:    true,
		GoogleSuspended: true,
		UnifiExists:     true,
		UnifiStatus:     "INACTIVE",
		SnapshotAt:      now,
	})

	// More families for the /families page (issue #129). Each helper call
	// adds one dependent row plus its cached snapshot.
	addDependent := func(m *domain.Member, ms domain.MemberStatus) error {
		m.WelcomeSent = true
		if err := st.Upsert(ctx, m); err != nil {
			return fmt.Errorf("upsert %s %s: %w", m.FirstName, m.LastName, err)
		}
		ms.MemberID, ms.SnapshotAt = m.ID, now
		statuses = append(statuses, ms)
		return nil
	}
	// Alice Nguyen's family grows to three: a second family dependent, and
	// Hana, who joined on her own Wix plan (now ended) and is linked to Alice
	// as a sponsor fallback — still entitled via Alice for now.
	if err := addDependent(&domain.Member{
		SponsorID: aliceNguyenID, GoogleEmail: "mnguyen@" + orgDomain, GoogleUserID: "gid-milo",
		UnifiUserID: "uid-milo", FirstName: "Milo", LastName: "Nguyen", PersonalEmail: "milo.nguyen@gmail.com",
		ManagedBy: domain.ManagedByFamily, Status: domain.StatusMemberActive,
	}, domain.MemberStatus{
		WixOrderStatus: "CANCELED", WixPlanName: "Maker Membership", WixEndDate: &sponsorEndDate, WixEntitled: true,
		GoogleExists: true, UnifiExists: true, UnifiStatus: "ACTIVE", UnifiHasPIN: true, UnifiHasPolicy: true,
		Problems: []string{"wix_ending_soon"},
	}); err != nil {
		return err
	}
	// A dependent added from the dashboard with no door user, whose UniFi
	// user already exists unlinked: the next sync pass adopts it by email.
	ivy := &domain.Member{
		SponsorID: aliceNguyenID, GoogleEmail: "inguyen@" + orgDomain, GoogleUserID: "gid-ivy",
		FirstName: "Ivy", LastName: "Nguyen", PersonalEmail: "ivy.nguyen@gmail.com",
		ManagedBy: domain.ManagedByFamily, Status: domain.StatusMemberActive,
	}
	if err := addDependent(ivy, domain.MemberStatus{
		WixOrderStatus: "CANCELED", WixPlanName: "Maker Membership", WixEndDate: &sponsorEndDate, WixEntitled: true,
		GoogleExists: true, Problems: []string{"missing_unifi_account"},
	}); err != nil {
		return err
	}
	ivyID = ivy.ID
	if err := addDependent(&domain.Member{
		SponsorID: aliceNguyenID, WixMemberID: "wix-hana", GoogleEmail: "hnguyen@" + orgDomain,
		GoogleUserID: "gid-hana", UnifiUserID: "uid-hana", FirstName: "Hana", LastName: "Nguyen",
		PersonalEmail: "hana.nguyen@example.com", PlanName: "Student Membership",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive,
	}, domain.MemberStatus{
		WixOrderStatus: "CANCELED", WixPlanName: "Maker Membership", WixEndDate: &sponsorEndDate, WixEntitled: true,
		GoogleExists: true, UnifiExists: true, UnifiStatus: "ACTIVE", UnifiHasNFC: true, UnifiHasPolicy: true,
		Problems: []string{"wix_ending_soon"},
	}); err != nil {
		return err
	}
	// Sofia Marino (canceled, see above) sponsors two dependents who are
	// therefore not entitled and already suspended.
	for _, first := range []string{"Luca", "Rosa"} {
		if err := addDependent(&domain.Member{
			SponsorID: sofia.ID, GoogleEmail: strings.ToLower(first[:1]) + "marino@" + orgDomain,
			GoogleUserID: "gid-" + strings.ToLower(first), FirstName: first, LastName: "Marino",
			PersonalEmail: strings.ToLower(first) + ".marino@gmail.com",
			ManagedBy:     domain.ManagedByFamily, Status: domain.StatusMemberSuspended,
		}, domain.MemberStatus{
			WixOrderStatus: "CANCELED", WixPlanName: sofia.PlanName,
			GoogleExists: true, GoogleSuspended: true,
		}); err != nil {
			return err
		}
	}
	// A dependent whose sponsor is Priya Shah, a manual member — she can't
	// sponsor (domain.CanSponsor), so Ravi resolves to sponsor_missing.
	if err := addDependent(&domain.Member{
		SponsorID: manual.ID, GoogleEmail: "rshah@" + orgDomain, GoogleUserID: "gid-ravi",
		FirstName: "Ravi", LastName: "Shah", PersonalEmail: "ravi.shah@gmail.com",
		ManagedBy: domain.ManagedByFamily, Status: domain.StatusMemberSuspended,
	}, domain.MemberStatus{
		GoogleExists: true, GoogleSuspended: true, Problems: []string{"sponsor_missing"},
	}); err != nil {
		return err
	}

	unmatched := []domain.UnmatchedEntry{
		// A Google + UniFi orphan sharing Frank Mbeki's last name — the /links
		// family-match tier proposes linking them as his dependent.
		{Source: "unifi", Problem: "orphan_active_door", Label: "Zola Mbeki", Email: "zola.mbeki@personal.com",
			ExternalID: "cccccccc-0000-0000-0000-000000000013", FirstName: "Zola", LastName: "Mbeki", SnapshotAt: now},
		{Source: "google", Problem: "orphan_account", Label: "Zola Mbeki", Email: "zola.mbeki@personal.com",
			ExternalID: "gid-zola", FirstName: "Zola", LastName: "Mbeki", SnapshotAt: now},
		{Source: "unifi", Problem: "orphan_active_door", Label: "Nora Fields", Email: "nora.fields@personal.com",
			ExternalID: "cccccccc-0000-0000-0000-00000000000a", FirstName: "Nora", LastName: "Fields", SnapshotAt: now},
		{Source: "google", Problem: "orphan_account", Label: "Sandbox Test", Email: "sandbox-test@" + orgDomain,
			ExternalID: "gid-sandbox", FirstName: "Sandbox", LastName: "Test", SnapshotAt: now},
		// The two entitled-but-unprovisioned members below are the same people the
		// newest read-only pass plans to provision (see `pending`).
		{Source: "wix", Problem: "entitled_not_provisioned", Label: "Owen Brooks", Email: "owen.brooks@example.com",
			Detail: "Maker Membership", ExternalID: "wix-owen", FirstName: "Owen", LastName: "Brooks", SnapshotAt: now},
		{Source: "wix", Problem: "entitled_not_provisioned", Label: "Tara Lindqvist", Email: "tara.lindqvist@example.com",
			Detail: "Founding Member", ExternalID: "wix-tara", FirstName: "Tara", LastName: "Lindqvist", SnapshotAt: now},

		// Two people whose accounts predate doorman, so the /links page has one
		// proposal of each tier. Ivy's addresses agree everywhere (an exact email
		// match — linking her is local-only); Dmitri's door user carries an old
		// address, so his is a name match that first corrects the UniFi email.
		{Source: "wix", Problem: "entitled_not_provisioned", Label: "Ivy Calderon", Email: "ivy.calderon@example.com",
			Detail: "Maker Membership", ExternalID: "wix-ivy", FirstName: "Ivy", LastName: "Calderon", SnapshotAt: now},
		{Source: "google", Problem: "orphan_account", Label: "Ivy Calderon", Email: "ivy.calderon@example.com",
			ExternalID: "gid-ivy", FirstName: "Ivy", LastName: "Calderon", SnapshotAt: now},
		{Source: "unifi", Problem: "orphan_active_door", Label: "Ivy Calderon", Email: "ivy.calderon@example.com",
			ExternalID: "cccccccc-0000-0000-0000-00000000000b", FirstName: "Ivy", LastName: "Calderon", SnapshotAt: now},

		{Source: "wix", Problem: "entitled_not_provisioned", Label: "Dmitri Volkov", Email: "dmitri.volkov@example.com",
			Detail: "Founding Member", ExternalID: "wix-dmitri", FirstName: "Dmitri", LastName: "Volkov", SnapshotAt: now},
		{Source: "unifi", Problem: "orphan_active_door", Label: "Dmitri Volkov", Email: "dvolkov@" + orgDomain,
			ExternalID: "cccccccc-0000-0000-0000-00000000000c", FirstName: "Dmitri", LastName: "Volkov", SnapshotAt: now},

		// A few more of each tier, so the /links page's "select all" and bulk-link
		// controls have enough rows to be worth demonstrating.
		{Source: "wix", Problem: "entitled_not_provisioned", Label: "Wesley Chen", Email: "wesley.chen@example.com",
			Detail: "Maker Membership", ExternalID: "wix-wesley", FirstName: "Wesley", LastName: "Chen", SnapshotAt: now},
		{Source: "google", Problem: "orphan_account", Label: "Wesley Chen", Email: "wesley.chen@example.com",
			ExternalID: "gid-wesley", FirstName: "Wesley", LastName: "Chen", SnapshotAt: now},

		{Source: "wix", Problem: "entitled_not_provisioned", Label: "Naomi Ortiz", Email: "naomi.ortiz@example.com",
			Detail: "Founding Member", ExternalID: "wix-naomi", FirstName: "Naomi", LastName: "Ortiz", SnapshotAt: now},
		{Source: "unifi", Problem: "orphan_active_door", Label: "Naomi Ortiz", Email: "naomi.ortiz@example.com",
			ExternalID: "cccccccc-0000-0000-0000-00000000000d", FirstName: "Naomi", LastName: "Ortiz", SnapshotAt: now},

		{Source: "wix", Problem: "entitled_not_provisioned", Label: "Felix Huang", Email: "felix.huang@example.com",
			Detail: "Maker Membership", ExternalID: "wix-felix", FirstName: "Felix", LastName: "Huang", SnapshotAt: now},
		{Source: "unifi", Problem: "orphan_active_door", Label: "Felix Huang", Email: "fhuang@" + orgDomain,
			ExternalID: "cccccccc-0000-0000-0000-00000000000e", FirstName: "Felix", LastName: "Huang", SnapshotAt: now},

		{Source: "wix", Problem: "entitled_not_provisioned", Label: "Grace Okafor", Email: "grace.okafor@example.com",
			Detail: "Founding Member", ExternalID: "wix-grace", FirstName: "Grace", LastName: "Okafor", SnapshotAt: now},
		{Source: "unifi", Problem: "orphan_active_door", Label: "Grace Okafor", Email: "gokafor@" + orgDomain,
			ExternalID: "cccccccc-0000-0000-0000-00000000000f", FirstName: "Grace", LastName: "Okafor", SnapshotAt: now},

		// A canceled Wix subscriber whose UniFi door access is still live and was
		// never linked to a member row — linking this pair is how an operator
		// hands the next reconcile pass the deactivation, instead of building a
		// bespoke "revoke this PIN" flow.
		{Source: "wix", Problem: "wix_canceled_unlinked", Label: "Priya Kapoor", Email: "priya.kapoor@example.com",
			Detail: "Maker Membership", ExternalID: "wix-priya", FirstName: "Priya", LastName: "Kapoor", SnapshotAt: now},
		{Source: "unifi", Problem: "orphan_active_door", Label: "Priya Kapoor", Email: "priya.kapoor@example.com",
			ExternalID: "cccccccc-0000-0000-0000-000000000010", FirstName: "Priya", LastName: "Kapoor", SnapshotAt: now},

		// A resubscribed Wix member whose old door user was left deactivated (never
		// provisioned under doorman) — linking this pair restores their door access
		// as part of the link, instead of leaving it broken indefinitely.
		{Source: "wix", Problem: "entitled_not_provisioned", Label: "Marcus Webb", Email: "marcus.webb@example.com",
			Detail: "Maker Membership", ExternalID: "wix-marcus", FirstName: "Marcus", LastName: "Webb", SnapshotAt: now},
		{Source: "unifi", Problem: "orphan_inactive_door", Label: "Marcus Webb", Email: "marcus.webb@example.com",
			ExternalID: "cccccccc-0000-0000-0000-000000000011", FirstName: "Marcus", LastName: "Webb", SnapshotAt: now},

		// A canceled Wix subscriber whose door user is already deactivated (unlike
		// Priya above) — linking is pure record-keeping here, nothing pending.
		{Source: "wix", Problem: "wix_canceled_unlinked", Label: "Derek Holt", Email: "derek.holt@example.com",
			Detail: "Maker Membership", ExternalID: "wix-derek", FirstName: "Derek", LastName: "Holt", SnapshotAt: now},
		{Source: "unifi", Problem: "orphan_inactive_door", Label: "Derek Holt", Email: "derek.holt@example.com",
			ExternalID: "cccccccc-0000-0000-0000-000000000012", FirstName: "Derek", LastName: "Holt", SnapshotAt: now},

		// An entitled member whose pre-existing Google account is suspended — the
		// per-side badge flags it even though linking itself is a plain, local-only
		// operation (nothing here needs apply mode).
		{Source: "wix", Problem: "entitled_not_provisioned", Label: "Nadia Torres", Email: "nadia.torres@example.com",
			Detail: "Founding Member", ExternalID: "wix-nadia", FirstName: "Nadia", LastName: "Torres", SnapshotAt: now},
		{Source: "google", Problem: "orphan_account_suspended", Label: "Nadia Torres", Email: "nadia.torres@example.com",
			ExternalID: "gid-nadia", FirstName: "Nadia", LastName: "Torres", SnapshotAt: now},
	}
	// Canceled subscribers from before the current door controller, with no
	// Google/UniFi account left to link. The operator dismissed two of them,
	// so the Problems page shows its Dismissed section.
	for _, p := range []struct{ id, first, last string }{
		{"wix-hal", "Hal", "Brennan"}, {"wix-june", "June", "Akers"}, {"wix-rosa", "Rosa", "Delgado"},
	} {
		unmatched = append(unmatched, domain.UnmatchedEntry{Source: "wix", Problem: "wix_canceled_unlinked",
			Label: p.first + " " + p.last, Email: strings.ToLower(p.first+"."+p.last) + "@example.com",
			Detail: "Maker Membership", ExternalID: p.id, FirstName: p.first, LastName: p.last, SnapshotAt: now})
	}
	if err := st.SaveSnapshot(ctx, statuses, unmatched); err != nil {
		return fmt.Errorf("save snapshot: %w", err)
	}
	for _, id := range []string{"wix-june", "wix-rosa"} {
		if err := st.DismissUnmatched(ctx, "wix", id, "wix_canceled_unlinked"); err != nil {
			return fmt.Errorf("dismiss %s: %w", id, err)
		}
	}

	// Recent passes. DryRun=true marks a read-only pass (plan recorded, nothing
	// mutated); false marks an applied one. The newest pass is read-only and
	// carries a plan covering every action type, so the /plan page and its
	// per-pass detail view both render a full, grouped plan.
	//
	// Its provisions trip the mass-creation guard (issue #114): eight are
	// planned against a limit of five, so all eight are withheld and the Plan
	// page offers to apply them anyway.
	const guardReason = "8 creations planned exceeds the safety limit of 5 (of 12 entitled members)"
	var pending []domain.PlannedAction
	for _, p := range []struct{ id, name string }{
		{"wix-owen", "Owen Brooks"}, {"wix-tara", "Tara Lindqvist"}, {"wix-amir", "Amir Haddad"},
		{"wix-bea", "Bea Lorenz"}, {"wix-colm", "Colm Byrne"}, {"wix-dara", "Dara Singh"},
		{"wix-eli", "Eli Novak"}, {"wix-fern", "Fern Akiyama"},
	} {
		pending = append(pending, domain.PlannedAction{
			Type: domain.ActionProvision, WixMemberID: p.id, Label: p.name,
			Email:  strings.ToLower(strings.ReplaceAll(p.name, " ", ".")) + "@example.com",
			Reason: "entitled Wix member with no account yet (WITHHELD: " + guardReason + ")",
		})
	}
	pending = append(pending, []domain.PlannedAction{
		{Type: domain.ActionReactivate, MemberID: "seed-marcus", Label: "Marcus Bell", Email: "mbell@" + orgDomain, Reason: "entitled again; reactivate"},
		{Type: domain.ActionCompleteUnifi, MemberID: manual.ID, Label: "Priya Shah", Email: manual.GoogleEmail, Reason: "active but missing UniFi door user"},
		{Type: domain.ActionAdoptUnifi, MemberID: ivyID, Label: "Ivy Nguyen", Email: "inguyen@" + orgDomain, Reason: "active but missing UniFi door user; will adopt existing UniFi user Ivy Nguyen (ivy.nguyen@gmail.com)"},
		{Type: domain.ActionFixUnifiPolicy, MemberID: "seed-marcus", Label: "Marcus Bell", Email: "mbell@" + orgDomain, Reason: "active but UniFi door user lacks the base access policy"},
		{Type: domain.ActionUpdateName, MemberID: noName.ID, Label: "Nadia Torres", Email: noName.PersonalEmail, Reason: `name changed in Wix: "(no name)" → "Nadia Torres"`},
		{Type: domain.ActionDeprovision, MemberID: "seed-sofia", Label: "Sofia Marino", Email: "smarino@" + orgDomain, Reason: "no longer entitled; suspend"},
		{Type: domain.ActionDeprovision, MemberID: "seed-felix", Label: "Felix Ito", Email: "fito@" + orgDomain, Reason: "no longer entitled; suspend"},
		{Type: domain.ActionResendWelcome, MemberID: "seed-hana", Label: "Hana Berg", Email: "hberg@" + orgDomain, Reason: "welcome email not yet delivered"},
	}...)
	// An earlier applied pass with its own actions, so opening a non-newest pass in
	// the history isn't empty either.
	appliedActions := []domain.PlannedAction{
		{Type: domain.ActionProvision, WixMemberID: "wix-erin", Label: "Erin Johanssen", Email: "erin.johanssen@example.com", Reason: "entitled Wix member with no account yet"},
		{Type: domain.ActionResendWelcome, MemberID: "seed-jae", Label: "Jae Park", Email: "jpark@" + orgDomain, Reason: "welcome email not yet delivered"},
	}
	runs := []struct {
		run     domain.ReconcileRun
		actions []domain.PlannedAction
	}{
		{run: domain.ReconcileRun{StartedAt: now.Add(-6 * time.Hour), Duration: 2050 * time.Millisecond, Entitled: 12, DryRun: true}},
		{run: domain.ReconcileRun{StartedAt: now.Add(-5 * time.Hour), Duration: 3100 * time.Millisecond, Entitled: 12, Provisioned: 1, WelcomeSent: 1}, actions: appliedActions},
		{run: domain.ReconcileRun{StartedAt: now.Add(-4 * time.Hour), Duration: 1980 * time.Millisecond, Entitled: 12, DryRun: true}},
		{run: domain.ReconcileRun{StartedAt: now.Add(-3 * time.Hour), Duration: 2600 * time.Millisecond, Entitled: 12, Reactivated: 1}},
		// A pass that couldn't run at all (issue #118): no counts or plan, just why.
		{run: domain.ReconcileRun{
			StartedAt: now.Add(-2 * time.Hour), Duration: 1200 * time.Millisecond, Errors: 1, Failed: true,
			ErrorMessages: []string{"wix read failed: wix list orders: HTTP 503: upstream unavailable"},
		}},
		{run: domain.ReconcileRun{
			StartedAt: now.Add(-1 * time.Hour), Duration: 4200 * time.Millisecond, Entitled: 11, Suspended: 1, Errors: 1,
			ErrorMessages: []string{"snapshot: list google users failed: oauth2: cannot fetch token: 400 Bad Request, invalid_grant: Invalid email or User ID"},
		}},
		{run: domain.ReconcileRun{
			StartedAt: now, Duration: 2300 * time.Millisecond, Entitled: 12, Provisioned: 8, Reactivated: 1, Suspended: 2,
			WelcomeSent: 1, DryRun: true, Errors: 1, WithheldCreations: 8,
			ErrorMessages: []string{reconcile.CreateGuardError + ": " + guardReason},
		}, actions: pending},
	}
	for _, r := range runs {
		if err := st.SaveReconcileRun(ctx, r.run, r.actions); err != nil {
			return fmt.Errorf("save reconcile run: %w", err)
		}
	}

	// A handful of audit entries (issue #71): dashboard mutations covering most
	// of the action codes recordAudit emits, plus changes a sync pass applied
	// on its own (issue #116), so the /audit page renders meaningfully for
	// screenshots.
	//
	// Felix Ito gets a longer history (issue #12), keyed on his member id and
	// on his UniFi id, so his detail page's Activity section has something to
	// show: cmd/screenshot captures the first member /audit links to.
	auditEntries := []domain.AuditEntry{
		{At: now.Add(-30 * 24 * time.Hour), Actor: "admin", Action: "unmatched.restore", TargetID: felix.UnifiUserID,
			Detail: "restored UniFi door user Felix Ito <fito@" + orgDomain + ">"},
		{At: now.Add(-20 * 24 * time.Hour), Actor: "admin", Action: "waiver.link", TargetID: felix.ID,
			Detail: "linked Felix Ito <felix.ito@gmail.com> to the waiver Felix Ito signed"},
		{At: now.Add(-6 * 24 * time.Hour), Actor: reconcile.AuditActor, Action: reconcile.AuditAction(domain.ActionFixUnifiPolicy),
			TargetID: felix.ID, Detail: "Felix Ito <fito@" + orgDomain + ">: active but UniFi door user lacks the base access policy"},
		{At: now.Add(-2 * 24 * time.Hour), Actor: reconcile.AuditActor,
			Action:   reconcile.AuditAction(domain.ActionDeprovision) + reconcile.AuditFailedSuffix,
			TargetID: felix.ID, Detail: "Felix Ito <fito@" + orgDomain + ">: no longer entitled; suspend — failed: unifi: 503 Service Unavailable"},
		{At: now.Add(-50 * time.Hour), Actor: reconcile.AuditActor, Action: reconcile.AuditAction(domain.ActionDeprovision),
			TargetID: "seed-sofia", Detail: "Sofia Marino <smarino@" + orgDomain + ">: no longer entitled; suspend"},
		{At: now.Add(-49 * time.Hour), Actor: reconcile.AuditActor, Action: reconcile.AuditAction(domain.ActionFixUnifiPolicy),
			TargetID: "seed-marcus", Detail: "Marcus Bell <mbell@" + orgDomain + ">: active but UniFi door user lacks the base access policy"},
		{At: now.Add(-26 * time.Hour), Actor: "admin", Action: "member.create", TargetID: manual.ID,
			Detail: "created manual member Priya Shah <" + manual.PersonalEmail + ">"},
		{At: now.Add(-5 * time.Hour), Actor: "admin", Action: "link.apply", TargetID: "wix-erin",
			Detail: "linked Wix member Erin Johanssen (email tier)"},
		{At: now.Add(-3 * time.Hour), Actor: "admin", Action: "member.resend_welcome", TargetID: "seed-jae",
			Detail: "resent welcome email to Jae Park <jpark@" + orgDomain + ">"},
		{At: now.Add(-90 * time.Minute), Actor: "admin", Action: "member.deprovision", TargetID: "seed-felix",
			Detail: "deprovisioned manual member Felix Ito <fito@" + orgDomain + ">"},
		{At: now.Add(-20 * time.Minute), Actor: "admin", Action: "plan.reconcile", Detail: "triggered a full reconcile pass"},
	}
	// audit_log lists newest first by insertion order, so insert oldest first,
	// as a live dashboard would have.
	sort.SliceStable(auditEntries, func(i, j int) bool { return auditEntries[i].At.Before(auditEntries[j].At) })
	for _, e := range auditEntries {
		if err := st.RecordAuditEntry(ctx, e); err != nil {
			return fmt.Errorf("record audit entry: %w", err)
		}
	}

	fmt.Printf("seeded %s: %d members, %d unmatched entries, %d reconcile runs, %d pending actions, %d audit entries\n",
		dbPath, len(statuses), len(unmatched), len(runs), len(pending), len(auditEntries))
	return nil
}
