// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"slices"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
)

// Notifier receives a report of each reconcile pass that has something new to
// say (issue #118). The Discord package implements it; the engine owns the
// interface so it never depends on a chat client.
//
// Notify must not block or fail the pass: an implementation queues the report
// and delivers it best effort on its own goroutine.
type Notifier interface {
	Notify(PassReport)
}

// SetNotifier attaches n so every later pass reports to it. It must be called
// before the first pass runs; nil turns reporting off.
func (e *Engine) SetNotifier(n Notifier) { e.notifier = n }

// PassReport is what one pass has to say that the previous pass of the same
// mode didn't already say. A zero report (Empty) is not sent.
type PassReport struct {
	StartedAt time.Time
	// Apply is the pass's mode: true for an applied pass, false for read-only.
	Apply bool
	// Failed is set when the pass couldn't run at all (e.g. the Wix read
	// failed); Errors then says why.
	Failed bool

	// Changed lists what an applied pass actually did. Always empty on a
	// read-only pass.
	Changed []domain.PlannedAction

	// NowPending and NoLongerPending are a read-only pass's plan, compared with
	// the previous read-only pass's. PlanEmpty is set when the plan has just
	// gone from something to nothing. All empty on an applied pass.
	NowPending      []domain.PlannedAction
	NoLongerPending []domain.PlannedAction
	PlanEmpty       bool

	// Errors is the pass's full, sorted error list. It is set only when that
	// list differs from the previous pass's, so an unchanged failure isn't
	// reported every poll interval. Recovered is set instead when the previous
	// pass had errors and this one has none.
	Errors    []string
	Recovered bool

	// WithheldCreations and WithheldSuspensions are what a safety guard
	// withheld this pass. Like Errors (where the guard's reason is), they're
	// set only when the error list changed, so a guard that keeps firing on
	// the same reason is announced once.
	WithheldCreations   int
	WithheldSuspensions int
	WithheldPINs        int

	// NewWaiverPrompts are newly matched unmatched adult waivers (either a
	// near-name match for an existing waiverless member, or a fuzzy address /
	// last-name match to an active Family-plan sponsor) that haven't been
	// prompted, baselined, dismissed, or linked yet.
	NewWaiverPrompts []WaiverPromptNotice
}

// WaiverPromptCandidate is one suggested person for an unmatched waiver:
// an existing waiverless member (Kind == WaiverSuggestName) or an active
// Family-plan sponsor (Kind == WaiverSuggestFamilyAddress | WaiverSuggestFamilyLastName).
type WaiverPromptCandidate struct {
	MemberID          string
	Name              string
	Email             string
	PlanName          string
	WixSubscriptionID string
	Score             float64
}

// WaiverPromptNotice carries one newly matched unmatched adult waiver ready
// for Discord to post as an interactive card.
type WaiverPromptNotice struct {
	WaiverID   string
	SignerName string
	Email      string
	SignedAt   time.Time
	Kind       string // domain.WaiverSuggestName | WaiverSuggestFamilyAddress | WaiverSuggestFamilyLastName
	Candidates []WaiverPromptCandidate
}

// HasPassSummary reports whether r has pass-level changes, plan diffs, errors,
// or a recovery to post (as distinct from NewWaiverPrompts).
func (r PassReport) HasPassSummary() bool {
	return len(r.Changed) > 0 || len(r.NowPending) > 0 || len(r.NoLongerPending) > 0 ||
		r.PlanEmpty || len(r.Errors) > 0 || r.Recovered
}

// Empty reports whether r has nothing to say.
func (r PassReport) Empty() bool {
	return !r.HasPassSummary() && len(r.NewWaiverPrompts) == 0
}

// baseline is what a pass compares itself against: the previous pass of the
// same mode (for errors), and the previous one of that mode that completed (for
// the plan — a failed pass has no plan to compare with).
type baseline struct {
	errors []string
	plan   []domain.PlannedAction
}

// baselineRuns bounds how far back loadBaseline looks for a previous pass of
// the same mode. It matches the store's planned-action retention, beyond which
// the plan is gone anyway.
const baselineRuns = 200

// loadBaseline reads the previous passes' state. It must run before the
// current pass is saved. ok is false if the store couldn't be read, in which
// case the pass reports nothing rather than risk repeating an old report.
func (e *Engine) loadBaseline(ctx context.Context, apply bool) (base baseline, ok bool) {
	runs, err := e.store.ListReconcileRuns(ctx, baselineRuns)
	if err != nil {
		e.log.Warn("pass report skipped: listing previous runs failed", "err", err)
		return baseline{}, false
	}
	var sameMode []domain.ReconcileRun
	for _, run := range runs {
		if run.DryRun == !apply {
			sameMode = append(sameMode, run)
		}
	}
	if len(sameMode) > 0 {
		base.errors = sameMode[0].ErrorMessages
	}
	if prev := domain.LatestCompleted(sameMode); prev != nil && !apply {
		base.plan, err = e.store.ListPlanActions(ctx, prev.ID)
		if err != nil {
			e.log.Warn("pass report skipped: listing previous plan failed", "err", err)
			return baseline{}, false
		}
	}
	return base, true
}

// saveAndNotify records run and its plan, then reports the pass if a notifier
// is attached and the pass has something new to say.
func (e *Engine) saveAndNotify(ctx context.Context, run domain.ReconcileRun, plan []domain.PlannedAction, prompts []WaiverPromptNotice) {
	var base baseline
	ok := false
	if e.notifier != nil {
		base, ok = e.loadBaseline(ctx, !run.DryRun)
	}
	if err := e.store.SaveReconcileRun(ctx, run, plan); err != nil {
		e.log.Error("save reconcile run history failed", "err", err)
		// Report anyway: the pass happened. The next pass then compares with
		// an older run, which at worst repeats this report once.
	}
	if !ok {
		return
	}
	r := buildReport(run, plan, base)
	r.NewWaiverPrompts = prompts
	if !r.Empty() {
		e.notifier.Notify(r)
	}
}

// recordFailedPass records a pass that couldn't run at all, so it appears in
// run history and the next pass can tell whether the failure is new.
func (e *Engine) recordFailedPass(ctx context.Context, start time.Time, apply bool, msg string) {
	e.saveAndNotify(ctx, domain.ReconcileRun{
		StartedAt: start, Duration: e.opt.Now().Sub(start),
		Errors: 1, ErrorMessages: []string{msg}, DryRun: !apply, Failed: true,
	}, nil, nil)
}

// buildReport compares a pass with its baseline. It's pure so the rules —
// what counts as new, what's suppressed — are tested directly.
func buildReport(run domain.ReconcileRun, plan []domain.PlannedAction, base baseline) PassReport {
	r := PassReport{StartedAt: run.StartedAt, Apply: !run.DryRun, Failed: run.Failed}

	// Error lines are built in walk order, and parts of the walk iterate maps,
	// so compare (and report) them sorted.
	errs, prevErrs := sorted(run.ErrorMessages), sorted(base.errors)
	if !slices.Equal(errs, prevErrs) {
		if len(errs) > 0 {
			r.Errors = errs
			r.WithheldCreations, r.WithheldSuspensions = run.WithheldCreations, run.WithheldSuspensions
			r.WithheldPINs = run.WithheldPINs
		} else {
			r.Recovered = true
		}
	}

	switch {
	case run.Failed:
		// No plan to report or compare.
	case r.Apply:
		for _, a := range plan {
			if a.Done {
				r.Changed = append(r.Changed, a)
			}
		}
	default:
		cur := keyed(plan)
		prev := keyed(base.plan)
		for _, a := range plan {
			if _, ok := prev[actionKey(a)]; !ok {
				r.NowPending = append(r.NowPending, a)
			}
		}
		for _, a := range base.plan {
			if _, ok := cur[actionKey(a)]; !ok {
				r.NoLongerPending = append(r.NoLongerPending, a)
			}
		}
		r.PlanEmpty = len(plan) == 0 && len(base.plan) > 0
	}
	return r
}

// actionKey identifies "the same pending action" across passes: the same kind
// of action for the same person. The reason text is deliberately not part of
// it, so a reworded reason doesn't re-announce the action.
func actionKey(a domain.PlannedAction) string {
	return a.Type + "\x00" + a.MemberID + "\x00" + a.WixMemberID
}

func keyed(plan []domain.PlannedAction) map[string]struct{} {
	m := make(map[string]struct{}, len(plan))
	for _, a := range plan {
		m[actionKey(a)] = struct{}{}
	}
	return m
}

func sorted(s []string) []string {
	out := slices.Clone(s)
	slices.Sort(out)
	return out
}

// subscriptionFor is the Wix subscription id of wixMemberID's order this pass,
// if there is one.
func subscriptionFor(wixMemberID string, idx Orders) string {
	if wixMemberID == "" {
		return ""
	}
	bo, _ := idx.For(wixMemberID)
	return bo.SubscriptionID
}

// setSubscriptionIDs fills each action's WixSubscriptionID, so a report can
// link to the order that explains it: the member's own order, else (for a
// family member) their sponsor's.
func setSubscriptionIDs(plan []domain.PlannedAction, byID map[string]*domain.Member, idx Orders) {
	for i := range plan {
		a := &plan[i]
		if a.WixSubscriptionID != "" || a.MemberID == "" {
			continue
		}
		row, ok := byID[a.MemberID]
		if !ok {
			continue
		}
		a.WixSubscriptionID = subscriptionFor(row.WixMemberID, idx)
		if a.WixSubscriptionID == "" && row.SponsorID != "" {
			if sponsor, ok := byID[row.SponsorID]; ok {
				a.WixSubscriptionID = subscriptionFor(sponsor.WixMemberID, idx)
			}
		}
	}
}
