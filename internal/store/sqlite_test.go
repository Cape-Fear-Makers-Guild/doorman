// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
)

func newTestStore(t *testing.T) *SQLite {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	s, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestSQLite_UpsertAndGet(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	m := &domain.Member{
		WixMemberID: "wix-1", GoogleEmail: "jsmith@cfmakers.com", GoogleUserID: "gid-1",
		FirstName: "Jane", LastName: "Smith", PersonalEmail: "jane@personal.com",
		PlanName: "Maker", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive,
	}
	if err := s.Upsert(ctx, m); err != nil {
		t.Fatal(err)
	}
	if m.ID == "" {
		t.Fatal("Upsert should assign an ID")
	}

	got, err := s.GetByWixID(ctx, "wix-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.GoogleEmail != "jsmith@cfmakers.com" || got.PlanName != "Maker" {
		t.Errorf("round-trip mismatch: %+v", got)
	}

	byEmail, err := s.GetByEmail(ctx, "jsmith@cfmakers.com")
	if err != nil || byEmail.ID != m.ID {
		t.Errorf("GetByEmail mismatch: %+v err=%v", byEmail, err)
	}

	// update path: set unifi id via Upsert with same ID
	got.UnifiUserID = "uid-1"
	if err := s.Upsert(ctx, got); err != nil {
		t.Fatal(err)
	}
	again, _ := s.GetByWixID(ctx, "wix-1")
	if again.UnifiUserID != "uid-1" {
		t.Errorf("update did not persist unifi id: %+v", again)
	}
}

func TestSQLite_NotFound(t *testing.T) {
	s := newTestStore(t)
	_, err := s.GetByWixID(context.Background(), "nope")
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("got %v, want ErrNotFound", err)
	}
}

func TestSQLite_ListManagedActiveExcludesManualAndSuspended(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	s.Upsert(ctx, &domain.Member{WixMemberID: "w1", GoogleEmail: "a@x", FirstName: "A", LastName: "A",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive})
	s.Upsert(ctx, &domain.Member{WixMemberID: "w2", GoogleEmail: "b@x", FirstName: "B", LastName: "B",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberSuspended})
	s.Upsert(ctx, &domain.Member{GoogleEmail: "c@x", FirstName: "C", LastName: "C",
		ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive})

	active, err := s.ListManagedActive(ctx, domain.ManagedByWix)
	if err != nil {
		t.Fatal(err)
	}
	if len(active) != 1 || active[0].GoogleEmail != "a@x" {
		t.Errorf("ListManagedActive(wix) = %+v, want only the active wix member", active)
	}
}

func TestSQLite_WelcomePendingAndMark(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	m := &domain.Member{WixMemberID: "w1", GoogleEmail: "a@x", GoogleUserID: "gid-1",
		FirstName: "A", LastName: "A", PersonalEmail: "a@personal",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive, WelcomeSent: false}
	s.Upsert(ctx, m)

	pending, _ := s.ListWelcomePending(ctx)
	if len(pending) != 1 {
		t.Fatalf("pending = %d, want 1", len(pending))
	}
	if err := s.MarkWelcomeSent(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	pending, _ = s.ListWelcomePending(ctx)
	if len(pending) != 0 {
		t.Errorf("pending after mark = %d, want 0", len(pending))
	}
}

// A manual member provisioned with --no-google (no google_user_id) or with no
// personal email on file can never complete a welcome retry, so it must not be
// returned as pending — otherwise reconcile retries it forever (issue #24).
func TestSQLite_WelcomePendingExcludesUnwelcomeable(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	// no google account: SetPassword would 404 forever
	s.Upsert(ctx, &domain.Member{GoogleEmail: "nog@x", FirstName: "N", LastName: "G",
		PersonalEmail: "ng@personal", ManagedBy: domain.ManagedByManual,
		Status: domain.StatusMemberActive})
	// no personal email: SendWelcome would error forever
	s.Upsert(ctx, &domain.Member{GoogleEmail: "nop@x", GoogleUserID: "gid-2",
		FirstName: "N", LastName: "P", ManagedBy: domain.ManagedByManual,
		Status: domain.StatusMemberActive})
	// fully provisioned: the one row that should be pending
	s.Upsert(ctx, &domain.Member{GoogleEmail: "ok@x", GoogleUserID: "gid-3",
		FirstName: "O", LastName: "K", PersonalEmail: "ok@personal",
		ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive})

	pending, err := s.ListWelcomePending(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].GoogleEmail != "ok@x" {
		t.Errorf("pending = %+v, want only the fully-provisioned member", pending)
	}
}

func TestSQLite_MigrationsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	s1, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	s1.Close()
	// re-open: migrations must not re-run / error
	s2, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	s2.Close()
}

func TestSQLite_ReconcileRunWithActionsRoundTrip(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	actions := []domain.PlannedAction{
		{Type: domain.ActionProvision, WixMemberID: "wix-1", Label: "New Person", Email: "new@personal.com", Reason: "entitled"},
		{Type: domain.ActionDeprovision, MemberID: "m-2", Label: "Old Person", Email: "old@cfmakers.com", Reason: "unentitled"},
	}
	if err := s.SaveReconcileRun(ctx, domain.ReconcileRun{
		StartedAt: time.Now(), Duration: time.Second, Entitled: 3, DryRun: true,
	}, actions); err != nil {
		t.Fatalf("save: %v", err)
	}

	runs, err := s.ListReconcileRuns(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 {
		t.Fatalf("runs = %d, want 1", len(runs))
	}
	if runs[0].ID == 0 {
		t.Errorf("run ID not populated")
	}
	if !runs[0].DryRun {
		t.Errorf("DryRun not round-tripped")
	}

	got, err := s.ListPlanActions(ctx, runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("actions = %d, want 2", len(got))
	}
	if got[0].Type != domain.ActionProvision || got[0].WixMemberID != "wix-1" || got[0].Label != "New Person" {
		t.Errorf("first action round-trip wrong: %+v", got[0])
	}
	if got[1].Type != domain.ActionDeprovision || got[1].MemberID != "m-2" {
		t.Errorf("second action round-trip wrong: %+v", got[1])
	}

	// A run with no actions returns an empty list, not an error.
	if err := s.SaveReconcileRun(ctx, domain.ReconcileRun{StartedAt: time.Now()}, nil); err != nil {
		t.Fatal(err)
	}
	runs, _ = s.ListReconcileRuns(ctx, 1)
	empty, err := s.ListPlanActions(ctx, runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(empty) != 0 {
		t.Errorf("actions for empty run = %d, want 0", len(empty))
	}
}

// Planned actions are pruned for runs older than the retention window, while the
// run history rows themselves are retained.
func TestSQLite_PlanActionRetention(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	total := planActionRetentionRuns + 5
	var firstID int64
	for i := 0; i < total; i++ {
		if err := s.SaveReconcileRun(ctx, domain.ReconcileRun{StartedAt: time.Now(), DryRun: true},
			[]domain.PlannedAction{{Type: domain.ActionProvision, WixMemberID: "w", Label: "x"}}); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			runs, _ := s.ListReconcileRuns(ctx, 1)
			firstID = runs[0].ID
		}
	}

	// Oldest run's actions have been pruned...
	old, err := s.ListPlanActions(ctx, firstID)
	if err != nil {
		t.Fatal(err)
	}
	if len(old) != 0 {
		t.Errorf("oldest run's actions = %d, want 0 (pruned)", len(old))
	}
	// ...but the newest run's actions survive...
	runs, _ := s.ListReconcileRuns(ctx, 1)
	newest, _ := s.ListPlanActions(ctx, runs[0].ID)
	if len(newest) != 1 {
		t.Errorf("newest run's actions = %d, want 1", len(newest))
	}
	// ...and the run history itself is not pruned.
	all, _ := s.ListReconcileRuns(ctx, total+10)
	if len(all) != total {
		t.Errorf("reconcile_runs = %d, want %d (history retained)", len(all), total)
	}
}

func TestSQLite_UnmatchedEntriesRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Second)

	want := domain.UnmatchedEntry{
		Source: "unifi", Problem: "orphan_active_door", Label: "Jane Doe",
		Email: "jane.doe@example.com", ExternalID: "unifi-uuid-1",
		FirstName: "Jane", LastName: "Doe", SnapshotAt: now,
	}
	if err := s.SaveSnapshot(ctx, nil, []domain.UnmatchedEntry{want}); err != nil {
		t.Fatalf("SaveSnapshot: %v", err)
	}

	got, err := s.ListUnmatched(ctx)
	if err != nil {
		t.Fatalf("ListUnmatched: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d entries, want 1", len(got))
	}
	if got[0] != want {
		t.Errorf("round trip = %+v, want %+v", got[0], want)
	}

	// Each pass replaces the table wholesale.
	if err := s.SaveSnapshot(ctx, nil, nil); err != nil {
		t.Fatalf("SaveSnapshot: %v", err)
	}
	if got, err := s.ListUnmatched(ctx); err != nil || len(got) != 0 {
		t.Errorf("ListUnmatched after empty snapshot = %+v, %v; want empty", got, err)
	}
}
