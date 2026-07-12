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
	engine *Engine
	log    *slog.Logger
	mu     sync.Mutex  // held for the duration of a pass; one pass at a time
	busy   atomic.Bool // observable "is a pass running right now"
}

// NewRunner wraps an engine. A nil logger defaults to the engine's.
func NewRunner(engine *Engine, log *slog.Logger) *Runner {
	if log == nil {
		log = engine.log
	}
	return &Runner{engine: engine, log: log}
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
// The pass runs on a detached context so it isn't cancelled when the triggering
// HTTP request returns.
func (r *Runner) Trigger(apply bool) bool {
	if !r.mu.TryLock() {
		return false
	}
	r.busy.Store(true)
	go func() {
		defer r.mu.Unlock()
		defer r.busy.Store(false)
		if _, err := r.engine.ReconcileOnce(context.Background(), apply); err != nil {
			r.log.Error("triggered reconcile failed", "apply", apply, "err", err)
		}
	}()
	return true
}

// Running reports whether a pass is in flight right now.
func (r *Runner) Running() bool { return r.busy.Load() }
