// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"errors"
	"sync"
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
	r := NewRunner(newRunnerTestEngine(store.NewMemory()), discardLogger(), context.Background(), true, true)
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
	r := NewRunner(newRunnerTestEngine(store.NewMemory()), discardLogger(), context.Background(), true, true)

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

// ctxRecordingWix records the context of the first ListEntitlementOrders call so a
// test can assert which context a pass ran on.
type ctxRecordingWix struct {
	fakeWix
	mu  sync.Mutex
	got context.Context
}

func (w *ctxRecordingWix) ListEntitlementOrders(ctx context.Context) ([]domain.Order, error) {
	w.mu.Lock()
	if w.got == nil {
		w.got = ctx
	}
	w.mu.Unlock()
	return w.fakeWix.ListEntitlementOrders(ctx)
}

// Trigger runs the pass on the runner's base context, not context.Background(), so
// cancelling the base context (as shutdown does) reaches the in-flight pass.
func TestRunner_TriggerUsesBaseContext(t *testing.T) {
	w := &ctxRecordingWix{fakeWix: fakeWix{
		orders: []domain.Order{{ID: "o1", Status: domain.StatusActive, BuyerMemberID: "wix-1", PlanName: "Maker"}},
		members: map[string]wix.Member{
			"wix-1": {ID: "wix-1", FirstName: "Jane", LastName: "Smith", LoginEmail: "jane@personal.com"},
		},
	}}
	eng := newTestEngine(w, newFakeDir(), &fakeMail{}, &fakeDoor{}, store.NewMemory())

	baseCtx, cancel := context.WithCancel(context.Background())
	cancel() // already cancelled: stands in for a shutdown in progress
	r := NewRunner(eng, discardLogger(), baseCtx, true, true)

	if !r.Trigger(false) {
		t.Fatal("Trigger while idle should return true")
	}
	waitIdle(t, r)

	w.mu.Lock()
	got := w.got
	w.mu.Unlock()
	if got == nil {
		t.Fatal("pass never ran")
	}
	if got.Err() == nil {
		t.Error("triggered pass ran on a non-cancelled context; expected the runner's cancelled base context")
	}
}

// Wait blocks while a pass is in flight and returns once it finishes.
func TestRunner_WaitBlocksUntilIdle(t *testing.T) {
	r := NewRunner(newRunnerTestEngine(store.NewMemory()), discardLogger(), context.Background(), true, true)

	r.mu.Lock() // stand in for a pass in progress

	returned := make(chan struct{})
	go func() {
		r.Wait(context.Background())
		close(returned)
	}()

	select {
	case <-returned:
		t.Fatal("Wait returned while a pass was in flight")
	case <-time.After(50 * time.Millisecond):
	}

	r.mu.Unlock() // pass finished
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal("Wait did not return after the pass finished")
	}
}

// Wait is bounded: it returns when waitCtx is done even if a pass never finishes.
func TestRunner_WaitRespectsDeadline(t *testing.T) {
	r := NewRunner(newRunnerTestEngine(store.NewMemory()), discardLogger(), context.Background(), true, true)

	r.mu.Lock()         // pass "in flight"...
	defer r.mu.Unlock() // ...and never released during the test

	waitCtx, cancel := context.WithCancel(context.Background())
	cancel() // already done

	returned := make(chan struct{})
	go func() {
		r.Wait(waitCtx)
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal("Wait did not return when waitCtx was already done")
	}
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

func TestRunnerLinkFailsFastDuringAPass(t *testing.T) {
	st := store.NewMemory()
	r := NewRunner(newRunnerTestEngine(st), discardLogger(), context.Background(), true, true)

	r.mu.Lock() // stand in for a pass holding the lock
	err := r.Link(context.Background(), domain.LinkRequest{WixMemberID: "wix-1", UnifiUserID: "u-1"})
	r.mu.Unlock()
	if !errors.Is(err, ErrLinkBusy) {
		t.Fatalf("err = %v, want ErrLinkBusy", err)
	}

	// Once the pass is done the same link goes through.
	if err := r.Link(context.Background(), domain.LinkRequest{WixMemberID: "wix-1", UnifiUserID: "u-1"}); err != nil {
		t.Fatalf("Link after the pass: %v", err)
	}
	if _, err := st.GetByWixID(context.Background(), "wix-1"); err != nil {
		t.Errorf("member row not written: %v", err)
	}
}

func TestRunnerCreateFamilyDependentFailsFastDuringAPass(t *testing.T) {
	st := store.NewMemory()
	sp := sponsorRow(t, context.Background(), st, "wix-1", domain.StatusMemberActive)
	r := NewRunner(newRunnerTestEngine(st), discardLogger(), context.Background(), true, true)

	r.mu.Lock() // stand in for a pass holding the lock
	_, err := r.CreateFamilyDependent(context.Background(), DependentOptions{
		SponsorID: sp.ID, First: "Kid", Last: "Doe",
	})
	r.mu.Unlock()
	if !errors.Is(err, ErrLinkBusy) {
		t.Fatalf("err = %v, want ErrLinkBusy", err)
	}

	// Once the pass is done the same request goes through.
	dep, err := r.CreateFamilyDependent(context.Background(), DependentOptions{
		SponsorID: sp.ID, First: "Kid", Last: "Doe",
	})
	if err != nil {
		t.Fatalf("CreateFamilyDependent after the pass: %v", err)
	}
	if _, err := st.GetByID(context.Background(), dep.ID); err != nil {
		t.Errorf("dependent row not written: %v", err)
	}
}

func TestRunnerLinkExistingDependentFailsFastDuringAPass(t *testing.T) {
	st := store.NewMemory()
	ctx := context.Background()
	sp := sponsorRow(t, ctx, st, "wix-1", domain.StatusMemberActive)
	manual := &domain.Member{
		GoogleEmail: "manual@cfmakers.com", FirstName: "Manual", LastName: "Member",
		ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive,
	}
	if err := st.Upsert(ctx, manual); err != nil {
		t.Fatalf("upsert manual: %v", err)
	}
	r := NewRunner(newRunnerTestEngine(st), discardLogger(), ctx, true, true)

	r.mu.Lock() // stand in for a pass holding the lock
	_, err := r.LinkExistingDependent(ctx, sp.ID, manual.ID)
	r.mu.Unlock()
	if !errors.Is(err, ErrLinkBusy) {
		t.Fatalf("err = %v, want ErrLinkBusy", err)
	}

	// Once the pass is done the same request goes through.
	row, err := r.LinkExistingDependent(ctx, sp.ID, manual.ID)
	if err != nil {
		t.Fatalf("LinkExistingDependent after the pass: %v", err)
	}
	if row.ManagedBy != domain.ManagedByFamily || row.SponsorID != sp.ID {
		t.Errorf("managed_by/sponsor_id = %q/%q, want family/%q", row.ManagedBy, row.SponsorID, sp.ID)
	}
}
