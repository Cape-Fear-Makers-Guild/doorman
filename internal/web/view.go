// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"fmt"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/unifi"
)

// memberView pairs a member row with its cached cross-system status for
// rendering. HasStatus is false when no snapshot pass has run yet for this
// member (e.g. it was just provisioned).
type memberView struct {
	Member    *domain.Member
	Status    domain.MemberStatus
	HasStatus bool
}

// problemLabelText maps a machine problem code (see internal/audit and
// internal/reconcile/snapshot.go) to the text shown on the dashboard.
var problemLabelText = map[string]string{
	"no_access_method":         "No access method",
	"missing_policy":           "Missing access policy",
	"org_domain_email":         "Org-domain email on UniFi",
	"no_email":                 "No email (UniFi)",
	"no_name":                  "No name (UniFi)",
	"missing_unifi_account":    "Missing UniFi account",
	"missing_google_account":   "Missing Google account",
	"google_suspended_drift":   "Google suspended (member active)",
	"unifi_inactive_drift":     "UniFi deactivated (member active)",
	"unentitled_still_active":  "Unentitled but still active",
	"wix_ending_soon":          "Wix plan ending soon",
	"entitled_not_provisioned": "Entitled, not yet provisioned",
	"orphan_account":           "Orphan Google account",
	"orphan_active_door":       "Orphan active door user",
}

// planView is everything the /plan page (and its polling panel fragment) needs:
// the most recent pass and its pending actions, a short history of recent passes,
// and the runner state that decides whether the trigger buttons show.
type planView struct {
	LatestRun *domain.ReconcileRun   // nil until at least one pass has run
	Actions   []domain.PlannedAction // actions recorded for LatestRun
	Recent    []domain.ReconcileRun  // recent passes, newest first (for the history table)
	HasRunner bool                   // reconcile credentials present → show trigger buttons
	Running   bool                   // a pass is in flight right now
}

// planActionOrder fixes the display order and heading for each action type.
var planActionOrder = []struct{ typ, label string }{
	{domain.ActionProvision, "Provision new member"},
	{domain.ActionReactivate, "Reactivate member"},
	{domain.ActionCompleteUnifi, "Create missing UniFi door user"},
	{domain.ActionDeprovision, "Suspend (no longer entitled)"},
	{domain.ActionResendWelcome, "Resend welcome email"},
}

type actionGroup struct {
	Label   string
	Actions []domain.PlannedAction
}

// groupActions buckets planned actions by type into the fixed display order,
// omitting empty groups.
func groupActions(actions []domain.PlannedAction) []actionGroup {
	byType := make(map[string][]domain.PlannedAction)
	for _, a := range actions {
		byType[a.Type] = append(byType[a.Type], a)
	}
	out := make([]actionGroup, 0, len(planActionOrder))
	for _, g := range planActionOrder {
		if len(byType[g.typ]) > 0 {
			out = append(out, actionGroup{Label: g.label, Actions: byType[g.typ]})
		}
	}
	return out
}

// runModeBadge returns the (class, text) pill describing whether a pass mutated.
func runModeBadge(run domain.ReconcileRun) (class, text string) {
	if run.DryRun {
		return "muted", "read-only"
	}
	return "ok", "applied"
}

// planPoll is the panel's hx-trigger: poll fast while a pass runs, slowly when
// idle (to catch a pass triggered elsewhere).
func planPoll(running bool) string {
	if running {
		return "every 2s"
	}
	return "every 30s"
}

func problemLabels(codes []string) []string {
	out := make([]string, 0, len(codes))
	for _, c := range codes {
		if label, ok := problemLabelText[c]; ok {
			out = append(out, label)
		} else {
			out = append(out, c)
		}
	}
	return out
}

// ago renders a coarse, human-scale duration ("5m", "3h", "2d") since t.
func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// wixBadge, googleBadge, and unifiBadge return the (class, text) pair for the
// badge templ component. Keeping the decision logic as plain Go — rather than
// building markup here — keeps it unit-testable independent of rendering.
func wixBadge(v memberView) (class, text string) {
	if v.Member.ManagedBy == domain.ManagedByManual {
		return "muted", "N/A (manual)"
	}
	if !v.HasStatus {
		return "muted", "unknown"
	}
	if !v.Status.WixEntitled {
		status := v.Status.WixOrderStatus
		if status == "" {
			status = "unentitled"
		}
		return "bad", status
	}
	for _, p := range v.Status.Problems {
		if p == "wix_ending_soon" {
			return "warn", "ending soon"
		}
	}
	return "ok", "active"
}

func googleBadge(v memberView) (class, text string) {
	if !v.HasStatus || !v.Status.GoogleExists {
		return "muted", "none"
	}
	if v.Status.GoogleSuspended {
		return "bad", "suspended"
	}
	return "ok", "active"
}

func unifiBadge(v memberView) (class, text string) {
	if !v.HasStatus || !v.Status.UnifiExists {
		return "muted", "none"
	}
	if v.Status.UnifiStatus != unifi.StatusActive {
		return "bad", "deactivated"
	}
	return "ok", "active"
}
