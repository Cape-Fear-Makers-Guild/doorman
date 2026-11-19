// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
)

// Runner serializes reconcile passes so a UI-triggered pass never overlaps the
// periodic loop (or another trigger), and exposes whether one is in flight. Both
// the scheduler tick and the web handlers go through it, sharing one lock.
type Runner struct {
	engine     *Engine
	log        *slog.Logger
	baseCtx    context.Context // process-lifecycle context for triggered passes
	apply      bool            // whether this process is allowed to mutate Google/UniFi
	linksApply bool            // whether the /links page may mutate UniFi, independent of apply
	mu         sync.Mutex      // held for the duration of a pass; one pass at a time
	busy       atomic.Bool     // observable "is a pass running right now"
}

// NewRunner wraps an engine. A nil logger defaults to the engine's. baseCtx is the
// long-lived process context that triggered passes derive from (see Trigger); a
// nil baseCtx defaults to context.Background(). Cancelling baseCtx during shutdown
// unwinds an in-flight triggered pass at a clean boundary — pair it with Wait.
// apply mirrors the process's configured apply mode (RECONCILE_APPLY/--apply) and
// gates periodic/triggered reconcile passes. linksApply (LINKS_APPLY, or apply)
// separately gates Link's UniFi email correction, so an operator can allow
// one-off link fixes from the dashboard without enabling the autonomous loop.
func NewRunner(engine *Engine, log *slog.Logger, baseCtx context.Context, apply, linksApply bool) *Runner {
	if log == nil {
		log = engine.log
	}
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	return &Runner{engine: engine, log: log, baseCtx: baseCtx, apply: apply, linksApply: linksApply}
}

// RunSync runs a pass and blocks until it completes, waiting for any in-flight
// pass to finish first. Used by the scheduler tick.
func (r *Runner) RunSync(ctx context.Context, apply bool) (Summary, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.busy.Store(true)
	defer r.busy.Store(false)
	return r.engine.ReconcileOnce(ctx, apply)
}

// Trigger starts a pass in the background and returns immediately. It reports
// whether a pass was started: if one is already in flight it is a no-op and
// returns false (no stacking), so the UI can disable its buttons while Running.
// The pass runs on the runner's base context, not the HTTP request's: it isn't
// cancelled when the triggering request returns, but it is tied to the process
// lifecycle so shutdown can cancel it (via baseCtx) and Wait for it to unwind.
func (r *Runner) Trigger(po PassOptions) bool {
	_, started := r.StartPass(po)
	return started
}

// Outcome is how a triggered pass ended: its summary, or the error that
// stopped it.
type Outcome struct {
	Summary Summary
	Err     error
}

// Start is Trigger for a caller that wants to know when the pass ends (the
// Discord bot edits its reply into a summary). If started, done receives
// exactly one Outcome when the pass finishes. done is buffered, so the pass
// never waits on a caller that has stopped listening. If not started, done is
// nil.
func (r *Runner) Start(apply bool) (done <-chan Outcome, started bool) {
	return r.StartPass(PassOptions{Apply: apply})
}

// StartPass is Start with per-pass options (a person's override of a safety
// guard, from the dashboard).
func (r *Runner) StartPass(po PassOptions) (done <-chan Outcome, started bool) {
	if !r.mu.TryLock() {
		return nil, false
	}
	r.busy.Store(true)
	ch := make(chan Outcome, 1)
	go func() {
		defer r.mu.Unlock()
		defer r.busy.Store(false)
		sum, err := r.engine.Reconcile(r.baseCtx, po)
		if err != nil {
			r.log.Error("triggered sync pass failed", "apply", po.Apply, "err", err)
		}
		ch <- Outcome{Summary: sum, Err: err}
	}()
	return ch, true
}

// Wait blocks until no reconcile pass is in flight, or waitCtx is done. Intended
// for shutdown: cancel baseCtx first (an in-flight triggered pass then unwinds via
// ctx propagation), then Wait lets it reach a clean boundary before the process
// exits. Because RunSync and Trigger both hold mu for a pass's full duration,
// acquiring mu is an "idle" barrier that covers either entrypoint.
func (r *Runner) Wait(waitCtx context.Context) {
	idle := make(chan struct{})
	go func() {
		r.mu.Lock()
		r.mu.Unlock() //nolint:staticcheck // acquire+release as an "idle" barrier
		close(idle)
	}()
	select {
	case <-idle:
	case <-waitCtx.Done():
		r.log.Warn("shutdown timed out waiting for in-flight reconcile pass")
	}
}

// Status is the Runner's observable state, read by the dashboard to decide
// what to show and which write actions to allow.
type Status struct {
	// Running reports whether the runner's lock is held right now — by a
	// reconcile pass or by an in-flight Do.
	Running bool
	// ApplyEnabled reports whether this process may mutate Google/UniFi via
	// the periodic/triggered reconcile loop.
	ApplyEnabled bool
	// LinkApplyEnabled reports whether the /links page may mutate UniFi
	// (correcting a door user's email as part of confirming a name-matched
	// link). Independent of ApplyEnabled.
	LinkApplyEnabled bool
}

// Status reports the runner's current state.
func (r *Runner) Status() Status {
	return Status{Running: r.busy.Load(), ApplyEnabled: r.apply, LinkApplyEnabled: r.linksApply}
}

// Do runs one engine mutation (see Op and its constructors), serialized
// against reconcile passes and every other Do/Link call by the same lock (a
// pass mid-flight could otherwise plan a duplicate provision from a snapshot
// the mutation just invalidated). It fails fast with ErrBusy rather than
// queueing behind an in-flight pass, which could easily outlast the HTTP
// request that asked for it. Returns a nil member for ops that produce no row.
func (r *Runner) Do(ctx context.Context, op Op) (*domain.Member, error) {
	if !r.mu.TryLock() {
		r.log.Debug("dashboard mutation rejected: reconcile in flight", "op", op.Kind)
		return nil, ErrBusy
	}
	r.busy.Store(true)
	defer r.busy.Store(false)
	defer r.mu.Unlock()
	start := time.Now()
	m, err := op.run(ctx, r.engine, r.linksApply)
	if err != nil {
		// Op errors otherwise only reach the HTTP response; log them so a failed
		// dashboard action leaves a trace in the service log.
		r.log.Error("dashboard mutation failed", "op", op.Kind, "duration", time.Since(start).String(), "err", err)
		return m, err
	}
	attrs := []any{"op", op.Kind, "duration", time.Since(start).String()}
	if m != nil {
		attrs = append(attrs, "member_id", m.ID)
	}
	r.log.Debug("dashboard mutation ok", attrs...)
	return m, nil
}

// Diagnose runs the read-only connectivity probes for the Diagnostics page. It
// deliberately does not take mu: the probes are read-only and independent of
// any in-flight reconcile pass, and gating them behind the lock would block
// diagnostics exactly when an operator most wants them to work (a pass stuck
// mid-flight).
func (r *Runner) Diagnose(ctx context.Context) []domain.Check {
	return r.engine.Diagnose(ctx)
}
