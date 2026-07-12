// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"testing"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/store"
	"github.com/cfmakers/doorman/internal/wix"
)

func newRunnerTestEngine(st store.Store) *Engine {
	w := &fakeWix{
		orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1", PlanName: "Maker"}},
		members: map[string]wix.Member{
			"wix-1": {ID: "wix-1", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@personal.com"},
		},
	}
	return newTestEngine(w, newFakeDir(), &fakeMail{}, &fakeDoor{}, st)
}

func TestRunner_RunSyncRuns(t *testing.T) {
	r := NewRunner(newRunnerTestEngine(store.NewMemory()), discardLogger())
	if r.Running() {
		t.Fatal("runner should be idle before any run")
	}
	if _, err := r.RunSync(context.Background(), true); err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if r.Running() {
		t.Error("runner should be idle after RunSync returns")
	}
}

// Trigger while a pass is already in flight is a no-op (the lock is held), so
// passes never stack. We simulate an in-flight pass by taking the runner's lock.
func TestRunner_TriggerNoOpWhenBusy(t *testing.T) {
	r := NewRunner(newRunnerTestEngine(store.NewMemory()), discardLogger())

	r.mu.Lock() // stand in for a pass in progress
	if r.Trigger(false) {
		t.Error("Trigger while busy should return false (no stacking)")
	}
	r.mu.Unlock()

	// Once free, Trigger starts a pass.
	if !r.Trigger(true) {
		t.Error("Trigger while idle should return true")
	}
	// Let the async pass finish so the store write completes before the test ends.
	waitIdle(t, r)
}

func waitIdle(t *testing.T, r *Runner) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !r.Running() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("runner still running after 2s")
}
