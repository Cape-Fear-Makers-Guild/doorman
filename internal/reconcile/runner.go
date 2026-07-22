// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
)

// Runner serializes reconcile passes so a UI-triggered pass never overlaps the
// periodic loop (or another trigger), and exposes whether one is in flight. Both
// the scheduler tick and the web handlers go through it, sharing one lock.
type Runner struct {
	engine  *Engine
	log     *slog.Logger
	baseCtx context.Context // process-lifecycle context for triggered passes
	mu      sync.Mutex      // held for the duration of a pass; one pass at a time
	busy    atomic.Bool     // observable "is a pass running right now"
}

// NewRunner wraps an engine. A nil logger defaults to the engine's. baseCtx is the
// long-lived process context that triggered passes derive from (see Trigger); a
// nil baseCtx defaults to context.Background(). Cancelling baseCtx during shutdown
// unwinds an in-flight triggered pass at a clean boundary — pair it with Wait.
func NewRunner(engine *Engine, log *slog.Logger, baseCtx context.Context) *Runner {
	if log == nil {
		log = engine.log
	}
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	return &Runner{engine: engine, log: log, baseCtx: baseCtx}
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
func (r *Runner) Trigger(apply bool) bool {
	if !r.mu.TryLock() {
		return false
	}
	r.busy.Store(true)
	go func() {
		defer r.mu.Unlock()
		defer r.busy.Store(false)
		if _, err := r.engine.ReconcileOnce(r.baseCtx, apply); err != nil {
			r.log.Error("triggered reconcile failed", "apply", apply, "err", err)
		}
	}()
	return true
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

// Running reports whether a pass is in flight right now.
func (r *Runner) Running() bool { return r.busy.Load() }
