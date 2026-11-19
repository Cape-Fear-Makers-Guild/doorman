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
	if r.Status().Running {
		t.Fatal("runner should be idle before any run")
	}
	if _, err := r.RunSync(context.Background(), true); err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if r.Status().Running {
		t.Error("runner should be idle after RunSync returns")
	}
}

// Trigger while a pass is already in flight is a no-op (the lock is held), so
// passes never stack. We simulate an in-flight pass by taking the runner's lock.
func TestRunner_TriggerNoOpWhenBusy(t *testing.T) {
	r := NewRunner(newRunnerTestEngine(store.NewMemory()), discardLogger(), context.Background(), true, true)

	r.mu.Lock() // stand in for a pass in progress
	if r.Trigger(PassOptions{}) {
		t.Error("Trigger while busy should return false (no stacking)")
	}
	r.mu.Unlock()

	// Once free, Trigger starts a pass.
	if !r.Trigger(PassOptions{Apply: true}) {
		t.Error("Trigger while idle should return true")
	}
	// Let the async pass finish so the store write completes before the test ends.
	waitIdle(t, r)
}

// Start reports the pass's outcome exactly once when it ends, and hands back no
// channel when a pass is already in flight.
func TestRunner_StartReportsOutcome(t *testing.T) {
	r := NewRunner(newRunnerTestEngine(store.NewMemory()), discardLogger(), context.Background(), false, false)

	r.mu.Lock()
	if done, started := r.Start(false); started || done != nil {
		t.Errorf("Start while busy = (%v, %v), want (nil, false)", done, started)
	}
	r.mu.Unlock()

	done, started := r.Start(false)
	if !started {
		t.Fatal("Start while idle should start a pass")
	}
	select {
	case out := <-done:
		if out.Err != nil {
			t.Errorf("outcome error: %v", out.Err)
		}
		if out.Summary.Entitled != 1 {
			t.Errorf("Entitled = %d, want 1", out.Summary.Entitled)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no outcome within 5s")
	}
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

	if !r.Trigger(PassOptions{}) {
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
		if !r.Status().Running {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("runner still running after 2s")
}

// TestRunnerDoReportsRunning confirms Do sets busy for its own duration, not
// just for RunSync/Trigger — Status().Running must be true for the whole time
// a Do call (e.g. a member create) is in flight, not just during a reconcile
// pass, so callers like /links/apply see contention instead of racing ahead.
func TestRunnerDoReportsRunning(t *testing.T) {
	ctx := context.Background()
	r := NewRunner(newRunnerTestEngine(store.NewMemory()), discardLogger(), ctx, true, true)

	release := make(chan struct{})
	entered := make(chan struct{})
	blocking := Op{Kind: "test.blocking", run: func(context.Context, *Engine, bool) (*domain.Member, error) {
		close(entered)
		<-release
		return nil, nil
	}}

	done := make(chan struct{})
	go func() {
		_, _ = r.Do(ctx, blocking)
		close(done)
	}()

	<-entered
	if !r.Status().Running {
		t.Error("Status().Running should be true while Do is in flight")
	}
	close(release)
	<-done
	if r.Status().Running {
		t.Error("Status().Running should be false once Do returns")
	}
}

// TestRunnerDoFailsFastDuringAPass exercises Do with a representative sample
// of ops (one per return shape: error-only, and *domain.Member/error) rather
// than one test per op — the fail-fast behavior lives entirely in Do, not in
// any individual op.
func TestRunnerDoFailsFastDuringAPass(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	sp := sponsorRow(t, ctx, st, "wix-1", domain.StatusMemberActive)
	manual := &domain.Member{
		GoogleEmail: "manual@cfmakers.com", FirstName: "Manual", LastName: "Member",
		ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive,
	}
	if err := st.Upsert(ctx, manual); err != nil {
		t.Fatalf("upsert manual: %v", err)
	}
	r := NewRunner(newRunnerTestEngine(st), discardLogger(), ctx, true, true)

	cases := []struct {
		name string
		op   Op
	}{
		{"LinkAccounts", LinkAccounts(domain.LinkRequest{WixMemberID: "wix-1", UnifiUserID: "u-1"})},
		{"CreateFamilyDependent", ProvisionDependent(DependentOptions{SponsorID: sp.ID, First: "Kid", Last: "Doe"})},
		{"LinkExistingDependent", LinkExistingDependent(sp.ID, manual.ID)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r.mu.Lock() // stand in for a pass holding the lock
			_, err := r.Do(ctx, tc.op)
			r.mu.Unlock()
			if !errors.Is(err, ErrBusy) {
				t.Fatalf("err = %v, want ErrBusy", err)
			}
		})
	}

	// Once the pass is done, the same ops go through.
	if _, err := r.Do(ctx, LinkAccounts(domain.LinkRequest{WixMemberID: "wix-1", UnifiUserID: "u-1"})); err != nil {
		t.Fatalf("LinkAccounts after the pass: %v", err)
	}
	if _, err := st.GetByWixID(ctx, "wix-1"); err != nil {
		t.Errorf("member row not written: %v", err)
	}

	dep, err := r.Do(ctx, ProvisionDependent(DependentOptions{SponsorID: sp.ID, First: "Kid", Last: "Doe"}))
	if err != nil {
		t.Fatalf("ProvisionDependent after the pass: %v", err)
	}
	if _, err := st.GetByID(ctx, dep.ID); err != nil {
		t.Errorf("dependent row not written: %v", err)
	}

	row, err := r.Do(ctx, LinkExistingDependent(sp.ID, manual.ID))
	if err != nil {
		t.Fatalf("LinkExistingDependent after the pass: %v", err)
	}
	if row.ManagedBy != domain.ManagedByFamily || row.SponsorID != sp.ID {
		t.Errorf("managed_by/sponsor_id = %q/%q, want family/%q", row.ManagedBy, row.SponsorID, sp.ID)
	}
	if r.Status().Running {
		t.Error("Status().Running should be false once Do returns")
	}
}
