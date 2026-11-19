// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/unifi"
	"github.com/cfmakers/doorman/internal/wix"
	admin "google.golang.org/api/admin/directory/v1"
)

// TestSnapshot_CleanMemberHasNoProblems verifies a fully-provisioned, fully
// matched member produces a status row with no drift/problem flags.
func TestSnapshot_CleanMemberHasNoProblems(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	st.Upsert(ctx, &domain.Member{
		WixMemberID: "wix-1", GoogleEmail: "jsmith@cfmakers.com", GoogleUserID: "gid-1",
		UnifiUserID: "uid-1", FirstName: "Jane", LastName: "Smith",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive, WelcomeSent: true,
	})

	dir := newFakeDir()
	dir.googleUsers = []*admin.User{{PrimaryEmail: "jsmith@cfmakers.com", Suspended: false}}
	door := &fakeDoor{unifiUsers: []unifi.User{
		// Personal email: a door user carrying the org email would (correctly)
		// trip the org-domain-email check.
		{ID: "uid-1", FirstName: "Jane", LastName: "Smith", Email: "jane@personal.com", Status: unifi.StatusActive, AccessPolicyIDs: []string{"policy-base"}, PINCode: []byte(`"1234"`)},
	}}
	w := &fakeWix{
		orders: []domain.Order{{ID: "o1", SubscriptionID: "sub-1", Status: domain.StatusActive, BuyerMemberID: "wix-1", PlanName: "Maker"}},
		members: map[string]wix.Member{
			"wix-1": {ID: "wix-1", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@personal.com"},
		},
	}
	eng := newTestEngine(w, dir, &fakeMail{}, door, st)

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}

	statuses, err := st.ListMemberStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	row, _ := st.GetByWixID(ctx, "wix-1")
	got, ok := statuses[row.ID]
	if !ok {
		t.Fatal("no snapshot status for the member")
	}
	if len(got.Problems) != 0 {
		t.Errorf("problems = %v, want none", got.Problems)
	}
	if !got.WixEntitled || !got.GoogleExists || got.GoogleSuspended || !got.UnifiExists || !got.UnifiHasPIN {
		t.Errorf("unexpected status: %+v", got)
	}
	if got.WixSubscriptionID != "sub-1" {
		t.Errorf("WixSubscriptionID = %q, want the member's own subscription id sub-1 (issue #64 deep link)", got.WixSubscriptionID)
	}
}

// TestSnapshot_WixMemberWithSponsorFallbackShowsEntitledViaSponsor covers the
// dashboard side of LinkExistingDependent's Wix-member fallback: a member
// whose own Wix order has lapsed, but who carries a SponsorID, must show up
// as entitled (WixEntitled=true, no unentitled_still_active problem) once the
// sponsor is entitled — the snapshot has to apply the same own-OR-sponsor
// rule the reconcile cascade uses to set row.Status.
func TestSnapshot_WixMemberWithSponsorFallbackShowsEntitledViaSponsor(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	sponsor := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberActive)
	fallback := &domain.Member{
		WixMemberID: "wix-fallback", SponsorID: sponsor.ID, GoogleEmail: "fallback@cfmakers.com",
		UnifiUserID: "uid-fallback", FirstName: "Fallback", LastName: "Wixer",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive, WelcomeSent: true,
	}
	if err := st.Upsert(ctx, fallback); err != nil {
		t.Fatalf("upsert fallback: %v", err)
	}

	dir := newFakeDir()
	dir.googleUsers = []*admin.User{{PrimaryEmail: "fallback@cfmakers.com"}}
	door := &fakeDoor{unifiUsers: []unifi.User{
		{ID: "uid-fallback", FirstName: "Fallback", LastName: "Wixer", Email: "fallback@personal.com", Status: unifi.StatusActive, AccessPolicyIDs: []string{"policy-base"}, PINCode: []byte(`"1234"`)},
	}}
	// Only the sponsor has an entitled order; wix-fallback has none.
	w := &fakeWix{orders: []domain.Order{{Status: domain.StatusActive, BuyerMemberID: "wix-sponsor"}}}
	eng := newTestEngine(w, dir, &fakeMail{}, door, st)

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}

	statuses, err := st.ListMemberStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := statuses[fallback.ID]
	if !ok {
		t.Fatal("no snapshot status for the fallback member")
	}
	if !got.WixEntitled {
		t.Error("WixEntitled = false, want true (entitled via sponsor fallback)")
	}
	for _, p := range got.Problems {
		if p == "unentitled_still_active" {
			t.Errorf("problems = %v, should not include unentitled_still_active", got.Problems)
		}
	}
	// This row's own order stays empty (per the comment on
	// TestSnapshot_WixMemberWithSponsorFallbackKeepsOwnLapsedStatus below): the
	// entitlement rides on the sponsor's order, but WixSubscriptionID mirrors
	// WixOrderStatus in tracking only this member's own order, which doesn't
	// exist here — so the Wix deep link (issue #64) has nothing to link to.
	if got.WixSubscriptionID != "" {
		t.Errorf("WixSubscriptionID = %q, want empty — this row has no own order", got.WixSubscriptionID)
	}
}

// TestSnapshot_WixMemberWithSponsorFallbackKeepsOwnLapsedStatus covers the
// other half of the same display rule: a Wix-managed row entitled via its
// sponsor still shows its OWN (lapsed) WixOrderStatus/WixEndDate, not the
// sponsor's — only the entitled flag picks up the fallback, so the dashboard
// never claims the member "has" the sponsor's plan.
func TestSnapshot_WixMemberWithSponsorFallbackKeepsOwnLapsedStatus(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	sponsor := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberActive)
	fallback := &domain.Member{
		WixMemberID: "wix-lapsed-fallback", SponsorID: sponsor.ID, GoogleEmail: "fallback@cfmakers.com",
		UnifiUserID: "uid-fallback", FirstName: "Fallback", LastName: "Wixer",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive, WelcomeSent: true,
	}
	if err := st.Upsert(ctx, fallback); err != nil {
		t.Fatalf("upsert fallback: %v", err)
	}

	dir := newFakeDir()
	dir.googleUsers = []*admin.User{{PrimaryEmail: "fallback@cfmakers.com"}}
	door := &fakeDoor{unifiUsers: []unifi.User{
		{ID: "uid-fallback", FirstName: "Fallback", LastName: "Wixer", Email: "fallback@personal.com", Status: unifi.StatusActive, AccessPolicyIDs: []string{"policy-base"}, PINCode: []byte(`"1234"`)},
	}}
	w := &fakeWix{orders: []domain.Order{
		{Status: domain.StatusActive, BuyerMemberID: "wix-sponsor"},
		{Status: domain.StatusEnded, BuyerMemberID: "wix-lapsed-fallback"},
	}}
	eng := newTestEngine(w, dir, &fakeMail{}, door, st)

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}

	statuses, err := st.ListMemberStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := statuses[fallback.ID]
	if !ok {
		t.Fatal("no snapshot status for the fallback member")
	}
	if !got.WixEntitled {
		t.Error("WixEntitled = false, want true (entitled via sponsor fallback)")
	}
	if got.WixOrderStatus != string(domain.StatusEnded) {
		t.Errorf("WixOrderStatus = %q, want the member's own %q, not the sponsor's", got.WixOrderStatus, domain.StatusEnded)
	}
}

// TestSnapshot_FamilyDependentGetsEndingSoonFromSponsorsOrder covers the
// consolidation's intended behavior change: a family dependent's own status
// never has an order to watch, but it must still surface wix_ending_soon when
// the SPONSOR's order is about to lapse — the same warning a member watching
// their own canceled order gets.
func TestSnapshot_FamilyDependentGetsEndingSoonFromSponsorsOrder(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	sponsor := sponsorRow(t, ctx, st, "wix-sponsor", domain.StatusMemberActive)
	dep := &domain.Member{
		SponsorID: sponsor.ID, GoogleEmail: "dep@cfmakers.com", UnifiUserID: "uid-dep",
		FirstName: "Dep", LastName: "Endent", ManagedBy: domain.ManagedByFamily,
		Status: domain.StatusMemberActive, WelcomeSent: true,
	}
	if err := st.Upsert(ctx, dep); err != nil {
		t.Fatalf("upsert dependent: %v", err)
	}

	dir := newFakeDir()
	dir.googleUsers = []*admin.User{{PrimaryEmail: "dep@cfmakers.com"}}
	door := &fakeDoor{unifiUsers: []unifi.User{
		{ID: "uid-dep", FirstName: "Dep", LastName: "Endent", Email: "dep@personal.com", Status: unifi.StatusActive, AccessPolicyIDs: []string{"policy-base"}, PINCode: []byte(`"1234"`)},
	}}
	// Same fixed clock newTestEngine uses (Options.Now), so "soon" really is
	// within the 14-day default ending-soon window.
	soon := time.Date(2026, 6, 4, 0, 0, 0, 0, time.UTC).Add(3 * 24 * time.Hour)
	w := &fakeWix{orders: []domain.Order{
		{ID: "sponsor-order", SubscriptionID: "sponsor-sub", Status: domain.StatusCanceled, EndDate: &soon, BuyerMemberID: "wix-sponsor"},
	}}
	eng := newTestEngine(w, dir, &fakeMail{}, door, st)

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}

	statuses, err := st.ListMemberStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := statuses[dep.ID]
	if !ok {
		t.Fatal("no snapshot status for the dependent")
	}
	if !got.WixEntitled {
		t.Error("WixEntitled = false, want true (sponsor still inside paid-through period)")
	}
	// Issue #64's Wix deep link: a family dependent has no order of its own, so
	// it takes the sponsor's subscription id, mirroring WixOrderStatus/WixEndDate above.
	if got.WixSubscriptionID != "sponsor-sub" {
		t.Errorf("WixSubscriptionID = %q, want the sponsor's subscription id sponsor-sub", got.WixSubscriptionID)
	}
	found := false
	for _, p := range got.Problems {
		if p == "wix_ending_soon" {
			found = true
		}
	}
	if !found {
		t.Errorf("problems = %v, want wix_ending_soon (sponsor's order ends soon)", got.Problems)
	}
}

// TestSnapshot_FlagsMissingLegsAndOrphans covers the dashboard's core value: a
// member missing its UniFi leg is flagged, and an active door user plus an
// entitled-but-unprovisioned Wix member both show up as unmatched entries.
func TestSnapshot_FlagsMissingLegsAndOrphans(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	// Active manual member (no Wix id) with Google but no UniFi account — the
	// operator deliberately ran `members add-manual --no-unifi`. Not Wix-managed,
	// so ReconcileOnce's provisioning loop never looks at it or self-heals it.
	st.Upsert(ctx, &domain.Member{
		GoogleEmail: "partial@cfmakers.com", GoogleUserID: "gid-partial",
		FirstName: "Pat", LastName: "Partial", ManagedBy: domain.ManagedByManual,
		Status: domain.StatusMemberActive, WelcomeSent: true,
	})

	dir := newFakeDir()
	dir.googleUsers = []*admin.User{
		{PrimaryEmail: "partial@cfmakers.com"},
		// Suspended Google account with no correlating member row — should be
		// surfaced under a distinct problem code from an ordinary orphan account.
		{PrimaryEmail: "suspended-orphan@cfmakers.com", Suspended: true},
	}
	door := &fakeDoor{unifiUsers: []unifi.User{
		// Active door user with no correlating member row at all.
		{ID: "orphan-1", Email: "stray@personal.com", FullName: "Stray Door", Status: unifi.StatusActive, PINCode: []byte(`"1234"`)},
		// Deactivated door user, also with no correlating member row — should
		// still be surfaced (under a distinct problem code) so it can be linked.
		{ID: "orphan-2", Email: "gone@personal.com", FullName: "Gone Door", Status: unifi.StatusDeactivated},
	}}
	w := &fakeWix{
		orders: []domain.Order{
			// Entitled, but never provisioned (e.g. a still-pending signup).
			{ID: "o2", Status: domain.StatusActive, BuyerMemberID: "wix-new", PlanName: "Maker"},
		},
		members: map[string]wix.Member{
			"wix-new": {ID: "wix-new", FirstName: "New", LastName: "Comer", LoginEmail: "new@personal.com"},
		},
	}
	eng := New(w, dir, &fakeMail{}, door, st, discardLogger(), Options{
		WorkspaceDomain:    "cfmakers.com",
		BaseAccessPolicyID: "policy-base",
		Now:                func() time.Time { return time.Date(2026, 6, 4, 0, 0, 0, 0, time.UTC) },
	})

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}

	statuses, err := st.ListMemberStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	row, _ := st.GetByEmail(ctx, "partial@cfmakers.com")
	got := statuses[row.ID]
	if !containsStr(got.Problems, "missing_unifi_account") {
		t.Errorf("expected missing_unifi_account, got problems = %v", got.Problems)
	}

	unmatched, err := st.ListUnmatched(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var sawOrphanDoor, sawInactiveOrphanDoor, sawSuspendedGoogle bool
	for _, u := range unmatched {
		if u.Source == "unifi" && u.Problem == "orphan_active_door" && u.Label == "Stray Door" {
			sawOrphanDoor = true
		}
		if u.Source == "unifi" && u.Problem == "orphan_inactive_door" && u.Label == "Gone Door" {
			sawInactiveOrphanDoor = true
		}
		if u.Source == "google" && u.Problem == "orphan_account_suspended" && u.Email == "suspended-orphan@cfmakers.com" {
			sawSuspendedGoogle = true
		}
	}
	if !sawOrphanDoor {
		t.Errorf("expected an orphan_active_door unmatched entry, got %+v", unmatched)
	}
	if !sawInactiveOrphanDoor {
		t.Errorf("expected an orphan_inactive_door unmatched entry, got %+v", unmatched)
	}
	if !sawSuspendedGoogle {
		t.Errorf("expected an orphan_account_suspended unmatched entry, got %+v", unmatched)
	}
}

// TestSnapshot_StaleUnifiID covers a stored UnifiUserID the controller doesn't
// know (e.g. after moving to a new controller, which assigns new ids): it's
// flagged stale_unifi_id for every status and ManagedBy, but never when the
// UniFi listing itself failed — an outage leaves the list empty, which would
// otherwise flag everyone.
func TestSnapshot_StaleUnifiID(t *testing.T) {
	tests := []struct {
		name      string
		users     []unifi.User
		listErr   error
		wantStale map[string]bool // google email -> stale_unifi_id expected
	}{
		{
			name:  "ids not on the controller are flagged",
			users: []unifi.User{{ID: "uid-present", Email: "present@personal.com", Status: unifi.StatusActive}},
			wantStale: map[string]bool{
				"stale@cfmakers.com": true, "suspended@cfmakers.com": true,
				"present@cfmakers.com": false, "empty@cfmakers.com": false,
			},
		},
		{
			name:  "healthy controller with zero users flags every stored id",
			users: nil,
			wantStale: map[string]bool{
				"stale@cfmakers.com": true, "suspended@cfmakers.com": true,
				"present@cfmakers.com": true, "empty@cfmakers.com": false,
			},
		},
		{
			name:    "failed listing flags nothing",
			listErr: &unifi.APIError{Op: "ListUsers", Status: 403},
			wantStale: map[string]bool{
				"stale@cfmakers.com": false, "suspended@cfmakers.com": false,
				"present@cfmakers.com": false, "empty@cfmakers.com": false,
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			st := store.NewMemory()
			for _, m := range []*domain.Member{
				{WixMemberID: "wix-1", GoogleEmail: "stale@cfmakers.com", UnifiUserID: "uid-old",
					ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive, WelcomeSent: true},
				{GoogleEmail: "suspended@cfmakers.com", UnifiUserID: "uid-old-2",
					ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberSuspended, WelcomeSent: true},
				{GoogleEmail: "present@cfmakers.com", UnifiUserID: "uid-present",
					ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive, WelcomeSent: true},
				{GoogleEmail: "empty@cfmakers.com",
					ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive, WelcomeSent: true},
			} {
				st.Upsert(ctx, m)
			}
			dir := newFakeDir()
			door := &fakeDoor{unifiUsers: tc.users, listErr: tc.listErr}
			w := &fakeWix{
				orders:  []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1", PlanName: "Maker"}},
				members: map[string]wix.Member{"wix-1": {ID: "wix-1", LoginEmail: "stale@personal.com"}},
			}
			eng := newTestEngine(w, dir, &fakeMail{}, door, st)

			// Read-only: the point is the snapshot, not what a sync would do.
			if _, err := eng.ReconcileOnce(ctx, false); err != nil {
				t.Fatal(err)
			}
			statuses, err := st.ListMemberStatus(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for email, want := range tc.wantStale {
				row, err := st.GetByEmail(ctx, email)
				if err != nil {
					t.Fatal(err)
				}
				got := statuses[row.ID]
				if containsStr(got.Problems, "stale_unifi_id") != want {
					t.Errorf("%s: stale_unifi_id = %v, want %v (problems %v)", email, !want, want, got.Problems)
				}
				if email == "empty@cfmakers.com" && !containsStr(got.Problems, "missing_unifi_account") {
					t.Errorf("%s: want missing_unifi_account, got %v", email, got.Problems)
				}
			}
		})
	}
}

// TestSnapshot_FlagsCanceledUnlinkedWixMember covers the case a CF Makers
// admin needs to catch: someone whose UniFi door access is still live but
// whose Wix subscription was actually canceled (grace period elapsed) and
// was never linked to that account. Only a genuinely CANCELED, no-longer-
// entitled buyer should be flagged — a merely PAUSED (still not entitled,
// but not canceled) buyer should not.
func TestSnapshot_FlagsCanceledUnlinkedWixMember(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()

	dir := newFakeDir()
	door := &fakeDoor{unifiUsers: []unifi.User{
		{ID: "orphan-canceled", Email: "lapsed@personal.com", FullName: "Lapsed Member", Status: unifi.StatusActive, PINCode: []byte(`"1234"`)},
	}}
	past := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	w := &fakeWix{
		orders: []domain.Order{
			{ID: "o-canceled", Status: domain.StatusCanceled, BuyerMemberID: "wix-canceled", PlanName: "Maker", EndDate: &past},
			{ID: "o-paused", Status: domain.StatusPaused, BuyerMemberID: "wix-paused", PlanName: "Maker"},
		},
		members: map[string]wix.Member{
			"wix-canceled": {ID: "wix-canceled", FirstName: "Lapsed", LastName: "Member", LoginEmail: "lapsed@personal.com"},
			"wix-paused":   {ID: "wix-paused", FirstName: "Paused", LastName: "Person", LoginEmail: "paused@personal.com"},
		},
	}
	eng := New(w, dir, &fakeMail{}, door, st, discardLogger(), Options{
		WorkspaceDomain:    "cfmakers.com",
		BaseAccessPolicyID: "policy-base",
		Now:                func() time.Time { return time.Date(2026, 6, 4, 0, 0, 0, 0, time.UTC) },
	})

	if _, err := eng.ReconcileOnce(ctx, true); err != nil {
		t.Fatal(err)
	}

	unmatched, err := st.ListUnmatched(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var sawCanceled, sawPaused bool
	for _, u := range unmatched {
		if u.Source == "wix" && u.ExternalID == "wix-canceled" {
			sawCanceled = true
			if u.Problem != "wix_canceled_unlinked" {
				t.Errorf("canceled buyer problem = %q, want wix_canceled_unlinked", u.Problem)
			}
		}
		if u.Source == "wix" && u.ExternalID == "wix-paused" {
			sawPaused = true
		}
	}
	if !sawCanceled {
		t.Errorf("expected a wix_canceled_unlinked unmatched entry, got %+v", unmatched)
	}
	if sawPaused {
		t.Errorf("paused (non-canceled) buyer should not be flagged, got %+v", unmatched)
	}
}

// TestSnapshot_SyncsNameFromWix covers the case a link-only member's Wix
// contact had no name when it was linked (or was later corrected): a
// read-only pass should plan an ActionUpdateName without touching the store,
// and an applied pass should persist the new name onto the row.
func TestSnapshot_SyncsNameFromWix(t *testing.T) {
	ctx := context.Background()
	newEngine := func() (*Engine, *store.Memory) {
		st := store.NewMemory()
		st.Upsert(ctx, &domain.Member{
			WixMemberID: "wix-1", UnifiUserID: "uid-1", PersonalEmail: "unnamed@personal.com",
			ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive, WelcomeSent: true,
		})
		dir := newFakeDir()
		door := &fakeDoor{unifiUsers: []unifi.User{
			{ID: "uid-1", Status: unifi.StatusActive, Email: "unnamed@personal.com", AccessPolicyIDs: []string{"policy-base"}, PINCode: []byte(`"1234"`)},
		}}
		w := &fakeWix{
			orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1", PlanName: "Maker"}},
			members: map[string]wix.Member{
				"wix-1": {ID: "wix-1", FirstName: "Nadia", LastName: "Torres", LoginEmail: "unnamed@personal.com"},
			},
		}
		return newTestEngine(w, dir, &fakeMail{}, door, st), st
	}

	t.Run("read-only pass plans the rename but leaves the row alone", func(t *testing.T) {
		eng, st := newEngine()
		sum, err := eng.ReconcileOnce(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		row, err := st.GetByWixID(ctx, "wix-1")
		if err != nil {
			t.Fatal(err)
		}
		if row.FirstName != "" || row.LastName != "" {
			t.Errorf("read-only pass mutated the row: FirstName=%q LastName=%q", row.FirstName, row.LastName)
		}
		if sum.Errors != 0 {
			t.Errorf("sum.Errors = %d, want 0", sum.Errors)
		}
	})

	t.Run("applied pass persists the new name", func(t *testing.T) {
		eng, st := newEngine()
		if _, err := eng.ReconcileOnce(ctx, true); err != nil {
			t.Fatal(err)
		}
		row, err := st.GetByWixID(ctx, "wix-1")
		if err != nil {
			t.Fatal(err)
		}
		if row.FirstName != "Nadia" || row.LastName != "Torres" {
			t.Errorf("row name = %q %q, want Nadia Torres", row.FirstName, row.LastName)
		}
	})
}

func containsStr(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// TestSnapshot_RoleFromUnifiGroups verifies a member's role is the names of
// the UniFi user groups their door user is in — sorted and joined when there
// are several, blank when there are none — and that a failed group listing
// costs only the roles, not the pass.
func TestSnapshot_RoleFromUnifiGroups(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	for _, m := range []*domain.Member{
		{GoogleEmail: "mentor@cfmakers.com", UnifiUserID: "uid-mentor", FirstName: "Sam", LastName: "Mentor"},
		{GoogleEmail: "both@cfmakers.com", UnifiUserID: "uid-both", FirstName: "Bo", LastName: "Both"},
		{GoogleEmail: "none@cfmakers.com", UnifiUserID: "uid-none", FirstName: "No", LastName: "Role"},
	} {
		m.ManagedBy, m.Status, m.WelcomeSent = domain.ManagedByManual, domain.StatusMemberActive, true
		if err := st.Upsert(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	door := &fakeDoor{
		unifiUsers: []unifi.User{
			{ID: "uid-mentor", Status: unifi.StatusActive},
			{ID: "uid-both", Status: unifi.StatusActive},
			{ID: "uid-none", Status: unifi.StatusActive},
		},
		groups: []fakeGroup{
			{unifi.UserGroup{ID: "g-wwm", Name: "Wired Wizards Mentor"}, []string{"uid-mentor", "uid-both"}, nil},
			{unifi.UserGroup{ID: "g-int", Name: "Intern"}, []string{"uid-both"}, nil},
		},
	}
	eng := newTestEngine(&fakeWix{}, newFakeDir(), &fakeMail{}, door, st)

	roles := func() map[string]string {
		t.Helper()
		statuses, err := st.ListMemberStatus(ctx)
		if err != nil {
			t.Fatal(err)
		}
		all, _ := st.ListAll(ctx)
		out := map[string]string{}
		for _, m := range all {
			if m.UnifiUserID != "" { // skip seedBystander's row
				out[m.UnifiUserID] = statuses[m.ID].UnifiRole
			}
		}
		return out
	}

	if _, err := eng.ReconcileOnce(ctx, false); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"uid-mentor": "Wired Wizards Mentor", "uid-both": "Intern, Wired Wizards Mentor", "uid-none": ""}
	if got := roles(); !maps.Equal(got, want) {
		t.Errorf("roles = %v, want %v", got, want)
	}

	door.groupsErr = &unifi.APIError{Op: "ListUserGroups", Status: 403} // non-transient: no retry backoff
	sum, err := eng.ReconcileOnce(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Errors == 0 {
		t.Error("a failed group listing should be counted as an error")
	}
	if got := roles(); !maps.Equal(got, map[string]string{"uid-mentor": "", "uid-both": "", "uid-none": ""}) {
		t.Errorf("roles after failed group listing = %v, want all blank", got)
	}
}
