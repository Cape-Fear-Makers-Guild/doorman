// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"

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

// ApplyEnabled reports whether this process may mutate Google/UniFi via the
// periodic/triggered reconcile loop.
func (r *Runner) ApplyEnabled() bool { return r.apply }

// LinkApplyEnabled reports whether the /links page may mutate UniFi (correcting
// a door user's email as part of confirming a name-matched link).
func (r *Runner) LinkApplyEnabled() bool { return r.linksApply }

// Link applies a confirmed account link, serialized against reconcile passes by
// the same lock so it can never interleave with one (a pass mid-flight could
// otherwise plan a duplicate provision from a snapshot the link just invalidated).
// Unlike Trigger it is synchronous: the caller wants the result. It fails fast
// rather than queueing behind an in-flight pass, which could easily outlast the
// HTTP request that asked for it.
func (r *Runner) Link(ctx context.Context, req domain.LinkRequest) error {
	if !r.mu.TryLock() {
		return ErrLinkBusy
	}
	defer r.mu.Unlock()
	return r.engine.LinkAccounts(ctx, req, r.linksApply)
}

// LinkFamily applies a confirmed family-dependent link (see /links' family
// tier), serialized against reconcile passes the same way Link is. It never
// mutates UniFi/Google, so it isn't gated by linksApply.
func (r *Runner) LinkFamily(ctx context.Context, req domain.FamilyLinkRequest) error {
	if !r.mu.TryLock() {
		return ErrLinkBusy
	}
	defer r.mu.Unlock()
	return r.engine.LinkFamily(ctx, req)
}

// LinkExistingDependent converts an existing manual member into a family
// dependent of the given Wix sponsor (see /members/{id}/link-existing),
// serialized against reconcile passes the same way Link is.
func (r *Runner) LinkExistingDependent(ctx context.Context, sponsorID, memberID string) (*domain.Member, error) {
	if !r.mu.TryLock() {
		return nil, ErrLinkBusy
	}
	defer r.mu.Unlock()
	return r.engine.LinkExistingDependent(ctx, sponsorID, memberID)
}

// CreateManualMember provisions a new manual member (see /members/new),
// serialized against reconcile passes the same way Link is.
func (r *Runner) CreateManualMember(ctx context.Context, opt ManualOptions) (*domain.Member, error) {
	if !r.mu.TryLock() {
		return nil, ErrLinkBusy
	}
	defer r.mu.Unlock()
	return r.engine.ProvisionManual(ctx, opt)
}

// CreateFamilyDependent provisions a new family-plan dependent under a Wix
// sponsor (see /members/{id}/new-dependent), serialized against reconcile
// passes the same way Link/CreateManualMember are.
func (r *Runner) CreateFamilyDependent(ctx context.Context, opt DependentOptions) (*domain.Member, error) {
	if !r.mu.TryLock() {
		return nil, ErrLinkBusy
	}
	defer r.mu.Unlock()
	return r.engine.ProvisionDependent(ctx, opt)
}

// UpdateManualMember edits a manual member's name/personal email (see
// /members/{id}/edit), serialized against reconcile passes the same way Link is.
func (r *Runner) UpdateManualMember(ctx context.Context, id string, opt ManualUpdateOptions) (*domain.Member, error) {
	if !r.mu.TryLock() {
		return nil, ErrLinkBusy
	}
	defer r.mu.Unlock()
	return r.engine.UpdateManual(ctx, id, opt)
}

// DeprovisionManualMember suspends a manual member's Google/UniFi access
// without deleting their row, serialized against reconcile passes the same
// way Link is.
func (r *Runner) DeprovisionManualMember(ctx context.Context, id string) error {
	if !r.mu.TryLock() {
		return ErrLinkBusy
	}
	defer r.mu.Unlock()
	return r.engine.DeprovisionManual(ctx, id)
}

// ReactivateManualMember restores a deprovisioned manual member's
// Google/UniFi access, serialized against reconcile passes the same way Link is.
func (r *Runner) ReactivateManualMember(ctx context.Context, id string) error {
	if !r.mu.TryLock() {
		return ErrLinkBusy
	}
	defer r.mu.Unlock()
	return r.engine.ReactivateManual(ctx, id)
}

// DeleteManualMember permanently removes a manual member's row (without
// touching Google/UniFi), serialized against reconcile passes the same way
// Link is.
func (r *Runner) DeleteManualMember(ctx context.Context, id string) error {
	if !r.mu.TryLock() {
		return ErrLinkBusy
	}
	defer r.mu.Unlock()
	return r.engine.DeleteManual(ctx, id)
}

// ResendWelcome resets a member's Google password and re-sends the welcome
// email on demand (any managed_by), serialized against reconcile passes the
// same way Link is.
func (r *Runner) ResendWelcome(ctx context.Context, id string) error {
	if !r.mu.TryLock() {
		return ErrLinkBusy
	}
	defer r.mu.Unlock()
	return r.engine.ResendWelcome(ctx, id)
}

// Diagnose runs the read-only connectivity probes for the Diagnostics page. It
// deliberately does not take mu: the probes are read-only and independent of
// any in-flight reconcile pass, and gating them behind the lock would block
// diagnostics exactly when an operator most wants them to work (a pass stuck
// mid-flight).
func (r *Runner) Diagnose(ctx context.Context) []domain.Check {
	return r.engine.Diagnose(ctx)
}
