// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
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
		orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1", PlanName: "Maker"}},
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

func containsStr(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
