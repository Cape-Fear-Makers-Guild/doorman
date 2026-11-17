// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package discord

import (
	"context"
	"fmt"
	"runtime/debug"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
)

// Snapshot is the point-in-time picture /status reports. It is plain data with
// no I/O, so view.go's formatting can be tested without a store or a gateway
// connection.
type Snapshot struct {
	// Version identifies the running binary (VCS revision when built from a git
	// checkout, else "dev").
	Version string
	// Mode is the process's run mode: "viewer", "check", or "sync".
	Mode string
	// Uptime is how long `doorman serve` has been up. Deliberately one number
	// rather than separate process and gateway uptimes: discordgo reconnects
	// internally without telling us, so a "connection uptime" would silently be
	// the process's anyway, and reporting it as if it weren't would be a lie.
	Uptime time.Duration
	// GatewayLatency is the last measured heartbeat round-trip to Discord.
	GatewayLatency time.Duration

	// LastRun is the most recent reconcile pass that completed, or nil if none
	// has yet (a fresh database, or a viewer-mode process whose writer hasn't
	// started). A pass that failed outright records no counts or plan, so it's
	// reported separately, in LatestFailure.
	LastRun *domain.ReconcileRun
	// LastRunAge is how long ago LastRun started. Computed here rather than in
	// the view so formatting stays a pure function of this struct, with no clock
	// of its own.
	LastRunAge time.Duration
	// PendingActions is how many mutations LastRun planned.
	PendingActions int
	// LatestFailure is the most recent pass when that pass failed outright
	// (e.g. the Wix read failed), else nil; LatestFailureAge is how long ago it
	// started.
	LatestFailure    *domain.ReconcileRun
	LatestFailureAge time.Duration
	// Reconciling reports whether a pass is in flight right now. Always false in
	// viewer mode, where this process runs no passes at all.
	Reconciling bool

	// Members is every row in the store; ActiveMembers is those with status
	// active. Problems counts flagged problems across all members, and Unmatched
	// counts orphan Wix/Google/UniFi records with no member row.
	Members       int
	ActiveMembers int
	Problems      int
	Unmatched     int
}

// Reporter supplies the numbers behind /status. StoreReporter is the real
// implementation; tests substitute a stub to exercise the failure path.
type Reporter interface {
	Snapshot(ctx context.Context) (Snapshot, error)
}

// Store is the slice of store.Store the bot needs: five read methods and
// nothing else. Declaring the narrow interface here — rather than accepting a
// store.Store — is what makes "the bot never mutates member state" a property of
// the type rather than a promise in a doc comment. *store.SQLite and
// *store.Memory both satisfy it.
type Store interface {
	ListReconcileRuns(ctx context.Context, limit int) ([]domain.ReconcileRun, error)
	ListPlanActions(ctx context.Context, runID int64) ([]domain.PlannedAction, error)
	ListAll(ctx context.Context) ([]*domain.Member, error)
	ListMemberStatus(ctx context.Context) (map[string]domain.MemberStatus, error)
	ListUnmatched(ctx context.Context) ([]domain.UnmatchedEntry, error)
}

// ReporterConfig configures a StoreReporter.
type ReporterConfig struct {
	// Mode is the process's resolved run mode (config.Mode).
	Mode string
	// StartedAt is when `doorman serve` started, for uptime.
	StartedAt time.Time
	// Running reports whether a reconcile pass is in flight. Nil in viewer mode,
	// where no runner exists.
	Running func() bool
}

// StoreReporter builds a Snapshot from the local state store — the same cached
// cross-system data the web dashboard's overview page reads. It never calls Wix,
// Google, or UniFi.
type StoreReporter struct {
	store Store
	cfg   ReporterConfig
	now   func() time.Time
}

// NewReporter builds a StoreReporter. It follows the repo's New(deps, Config)
// shape (see web.New) rather than exposing a bare struct literal.
func NewReporter(st Store, cfg ReporterConfig) *StoreReporter {
	return &StoreReporter{store: st, cfg: cfg, now: time.Now}
}

// Snapshot implements Reporter.
func (r *StoreReporter) Snapshot(ctx context.Context) (Snapshot, error) {
	s := Snapshot{
		Version: buildVersion(),
		Mode:    r.cfg.Mode,
		Uptime:  r.now().Sub(r.cfg.StartedAt),
	}
	if r.cfg.Running != nil {
		s.Reconciling = r.cfg.Running()
	}

	// The store returns runs newest-first. The plan actions must be read against
	// the same run LastRun reports — pairing a fresh count with a stale pass
	// would misreport what's pending. recentRuns only bounds how far back to
	// look past failed passes for one that completed.
	runs, err := r.store.ListReconcileRuns(ctx, recentRuns)
	if err != nil {
		return Snapshot{}, fmt.Errorf("listing reconcile runs: %w", err)
	}
	if len(runs) > 0 && runs[0].Failed {
		s.LatestFailure = &runs[0]
		s.LatestFailureAge = r.now().Sub(runs[0].StartedAt)
	}
	if last := domain.LatestCompleted(runs); last != nil {
		s.LastRun = last
		s.LastRunAge = r.now().Sub(last.StartedAt)
		actions, err := r.store.ListPlanActions(ctx, last.ID)
		if err != nil {
			return Snapshot{}, fmt.Errorf("listing plan actions: %w", err)
		}
		s.PendingActions = len(actions)
	}

	members, err := r.store.ListAll(ctx)
	if err != nil {
		return Snapshot{}, fmt.Errorf("listing members: %w", err)
	}
	s.Members = len(members)
	for _, m := range members {
		if m.Status == domain.StatusMemberActive {
			s.ActiveMembers++
		}
	}

	statuses, err := r.store.ListMemberStatus(ctx)
	if err != nil {
		return Snapshot{}, fmt.Errorf("listing member status: %w", err)
	}
	for _, st := range statuses {
		s.Problems += len(st.Problems)
	}

	unmatched, err := r.store.ListUnmatched(ctx)
	if err != nil {
		return Snapshot{}, fmt.Errorf("listing unmatched: %w", err)
	}
	s.Unmatched = domain.CountUndismissed(unmatched)

	return s, nil
}

// recentRuns is how many passes Snapshot reads to find the latest completed
// one behind any failed ones.
const recentRuns = 50

// buildVersion reports the VCS revision stamped into the binary by `go build`
// from a git checkout, falling back to "dev" for `go run` or a build with no VCS
// info (e.g. inside the Docker build, which copies the source without .git).
func buildVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	var rev, modified string
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			modified = s.Value
		}
	}
	if rev == "" {
		return "dev"
	}
	if len(rev) > 7 {
		rev = rev[:7]
	}
	if modified == "true" {
		rev += "-dirty"
	}
	return rev
}
