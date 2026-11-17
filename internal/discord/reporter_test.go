// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package discord

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
)

func TestStoreReporterSnapshot(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	now := time.Date(2026, 8, 20, 12, 0, 0, 0, time.UTC)

	for _, m := range []*domain.Member{
		{ID: "m1", Status: domain.StatusMemberActive, ManagedBy: domain.ManagedByWix},
		{ID: "m2", Status: domain.StatusMemberSuspended, ManagedBy: domain.ManagedByWix},
	} {
		if err := st.Upsert(ctx, m); err != nil {
			t.Fatalf("upsert: %v", err)
		}
	}
	err := st.SaveSnapshot(ctx,
		[]domain.MemberStatus{
			{MemberID: "m1", Problems: []string{"no_access_method"}},
			{MemberID: "m2", Problems: []string{"missing_email", "google_unifi_drift"}},
		},
		[]domain.UnmatchedEntry{
			{Source: "google", Problem: "orphan_google_account"},
			// Dismissed on the Problems page, so it's left out of the count.
			{Source: "wix", Problem: "wix_canceled_unlinked", ExternalID: "wix-old"},
		},
	)
	if err != nil {
		t.Fatalf("save snapshot: %v", err)
	}
	if err := st.DismissUnmatched(ctx, "wix", "wix-old", "wix_canceled_unlinked"); err != nil {
		t.Fatalf("dismiss: %v", err)
	}

	// Two passes, with different action counts: /status must report the newest
	// pass, paired with that same pass's pending actions. Reporting a fresh
	// action count against a stale run would quietly misstate what's pending.
	older := domain.ReconcileRun{StartedAt: now.Add(-3 * time.Hour), Entitled: 1, DryRun: true}
	newer := domain.ReconcileRun{StartedAt: now.Add(-10 * time.Minute), Entitled: 2, DryRun: true}
	if err := st.SaveReconcileRun(ctx, older, []domain.PlannedAction{{Type: domain.ActionProvision}}); err != nil {
		t.Fatalf("save older run: %v", err)
	}
	err = st.SaveReconcileRun(ctx, newer, []domain.PlannedAction{
		{Type: domain.ActionProvision}, {Type: domain.ActionDeprovision}, {Type: domain.ActionResendWelcome},
	})
	if err != nil {
		t.Fatalf("save newer run: %v", err)
	}

	r := NewReporter(st, ReporterConfig{
		Mode:      "check",
		StartedAt: now.Add(-3 * time.Hour),
		Running:   func() bool { return true },
	})
	r.now = func() time.Time { return now }

	s, err := r.Snapshot(ctx)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}

	if s.Mode != "check" || !s.Reconciling {
		t.Errorf("mode/reconciling = %q/%v, want check/true", s.Mode, s.Reconciling)
	}
	if s.Uptime != 3*time.Hour {
		t.Errorf("uptime = %s, want 3h", s.Uptime)
	}
	if s.Members != 2 || s.ActiveMembers != 1 {
		t.Errorf("members/active = %d/%d, want 2/1", s.Members, s.ActiveMembers)
	}
	if s.Problems != 3 {
		t.Errorf("problems = %d, want 3", s.Problems)
	}
	if s.Unmatched != 1 {
		t.Errorf("unmatched = %d, want 1", s.Unmatched)
	}
	if s.LastRun == nil || s.LastRun.Entitled != newer.Entitled {
		t.Fatalf("last run = %+v, want the newer pass", s.LastRun)
	}
	if s.LastRunAge != 10*time.Minute {
		t.Errorf("last run age = %s, want 10m", s.LastRunAge)
	}
	if s.PendingActions != 3 {
		t.Errorf("pending actions = %d, want the newer run's 3", s.PendingActions)
	}
}

// A viewer-mode process has no runner, so the reporter must report "not
// reconciling" rather than dereferencing a nil callback.
func TestStoreReporterNilRunning(t *testing.T) {
	r := NewReporter(store.NewMemory(), ReporterConfig{Mode: "viewer", StartedAt: time.Now()})
	s, err := r.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if s.Reconciling {
		t.Error("Reconciling = true with no runner")
	}
	if s.LastRun != nil {
		t.Errorf("LastRun = %+v on an empty store, want nil", s.LastRun)
	}
}

// A pass that failed outright recorded no counts or plan, so /status reports
// the latest completed pass and calls the failure out separately.
func TestStoreReporterSkipsFailedPass(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	now := time.Date(2026, 8, 20, 12, 0, 0, 0, time.UTC)
	ok := domain.ReconcileRun{StartedAt: now.Add(-time.Hour), Entitled: 7, DryRun: true}
	if err := st.SaveReconcileRun(ctx, ok, []domain.PlannedAction{{Type: domain.ActionProvision}}); err != nil {
		t.Fatal(err)
	}
	failed := domain.ReconcileRun{StartedAt: now.Add(-5 * time.Minute), Errors: 1,
		ErrorMessages: []string{"wix read failed"}, DryRun: true, Failed: true}
	if err := st.SaveReconcileRun(ctx, failed, nil); err != nil {
		t.Fatal(err)
	}

	r := NewReporter(st, ReporterConfig{Mode: "check", StartedAt: now})
	r.now = func() time.Time { return now }
	s, err := r.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s.LastRun == nil || s.LastRun.Entitled != 7 || s.PendingActions != 1 {
		t.Errorf("LastRun = %+v (pending %d), want the completed pass", s.LastRun, s.PendingActions)
	}
	if s.LatestFailure == nil || s.LatestFailureAge != 5*time.Minute {
		t.Errorf("LatestFailure = %+v age %s, want the failed pass 5m ago", s.LatestFailure, s.LatestFailureAge)
	}
	if line := lastRunLine(s); !strings.HasPrefix(line, "latest pass failed 5m ago") || strings.Contains(line, "wix read failed") {
		t.Errorf("lastRunLine = %q", line)
	}
}
