// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/cfmakers/doorman/internal/domain"
)

// AuditActor is the audit_log actor for changes a sync pass makes on its
// own, as distinct from a person's dashboard or Discord login.
const AuditActor = "reconcile"

// AuditAction is the audit_log action code for an applied plan action:
// "member.<type>", e.g. "member.deprovision" for a suspend. The "member."
// prefix is what links the row to its member on the audit page.
func AuditAction(actionType string) string { return "member." + actionType }

// AuditFailedSuffix ends the action code of a plan action an applied pass
// attempted and failed: "member.deprovision_failed".
const AuditFailedSuffix = "_failed"

// Audit action codes for a safety guard that withheld changes on an applied
// pass. A person's override of one is the dashboard's own plan.override row.
const (
	AuditCreationsWithheld   = "plan.creations_withheld"
	AuditSuspensionsWithheld = "plan.suspensions_withheld"
	AuditPINsWithheld        = "plan.pins_withheld"
)

// auditDetailMax caps a failure row's detail: error text from an API can be
// long, and the run's own error list keeps the full text.
const auditDetailMax = 500

// attempt carries out one plan action's mutation and records the outcome on
// a: Done when do succeeds, and in Err whatever error lines the run gained
// meanwhile. do must not append to the plan, since a points into it.
func (e *Engine) attempt(a *domain.PlannedAction, sum *Summary, do func() bool) bool {
	n := len(sum.ErrorMessages)
	a.Done = do()
	a.Err = strings.Join(sum.ErrorMessages[n:], "; ")
	return a.Done
}

// guardTrip is a safety guard that withheld changes on a pass.
type guardTrip struct {
	action string // AuditCreationsWithheld, AuditSuspensionsWithheld, or AuditPINsWithheld
	count  int
	reason string
}

// guardTrips lists the guards that fired, from each guard's reason ("" when
// it didn't) and the number of changes it withheld.
func guardTrips(createReason string, creations int, suspendReason string, suspensions int,
	pinReason string, pins int) []guardTrip {
	var out []guardTrip
	if createReason != "" {
		out = append(out, guardTrip{AuditCreationsWithheld, creations, createReason})
	}
	if suspendReason != "" {
		out = append(out, guardTrip{AuditSuspensionsWithheld, suspensions, suspendReason})
	}
	if pinReason != "" {
		out = append(out, guardTrip{AuditPINsWithheld, pins, pinReason})
	}
	return out
}

// auditApplied writes the audit_log rows for an applied pass:
//
//   - one row per action carried out (PlannedAction.Done), "member.<type>";
//   - one row per action attempted and failed (Err set, not Done),
//     "member.<type>_failed", naming the error;
//   - one row per safety guard that withheld changes, with the count.
//
// An action a guard withheld isn't attempted, so it has no row of its own.
// A failure or guard trip already recorded is not written again until it
// clears: a stuck failure would otherwise add a row every pass. A failure
// clears when an applied pass carries the action out or no longer plans it;
// a pass that plans it but doesn't attempt it (a guard withheld it) leaves it
// standing. A guard trip clears on an applied pass where the guard holds
// nothing back. That memory is the engine's, so a restart writes each
// standing failure once more.
//
// created supplies the member id for a creation action, whose PlannedAction
// has none. A failed creation has no member, so its row names the email.
//
// A failed write is logged at error level and otherwise ignored: the change
// already happened, and the pass's own history still records it.
func (e *Engine) auditApplied(ctx context.Context, plan []domain.PlannedAction, created map[int]string, guards []guardTrip) {
	at := e.opt.Now()
	e.auditMu.Lock()
	defer e.auditMu.Unlock()
	seen := map[string]bool{}
	record := func(action, target, detail string) {
		entry := domain.AuditEntry{At: at, Actor: AuditActor, Action: action, TargetID: target, Detail: detail}
		if err := e.store.RecordAuditEntry(ctx, entry); err != nil {
			e.log.Error("record audit entry failed", "action", action, "target_id", target, "err", err)
		}
	}
	// recordOnce records a failure or guard trip unless the last pass did.
	recordOnce := func(action, target, detail string) {
		key := failureKey(action, target)
		seen[key] = true
		if !e.auditedLast[key] {
			record(action, target, detail)
		}
	}

	for i, a := range plan {
		switch {
		case a.Done:
			target := a.MemberID
			if target == "" {
				target = created[i]
			}
			detail := auditDetail(a)
			if a.Err != "" {
				detail += " (with errors: " + a.Err + ")"
			}
			record(AuditAction(a.Type), target, trimDetail(detail))
		case a.Err != "":
			recordOnce(AuditAction(a.Type)+AuditFailedSuffix, failureTarget(a), trimDetail(auditDetail(a)+" — failed: "+a.Err))
		default:
			// Planned but not attempted: a failure on record stays on record.
			if key := failureKey(AuditAction(a.Type)+AuditFailedSuffix, failureTarget(a)); e.auditedLast[key] {
				seen[key] = true
			}
		}
	}
	for _, g := range guards {
		recordOnce(g.action, "", fmt.Sprintf("withheld %d: %s", g.count, g.reason))
	}
	e.auditedLast = seen
}

// failureKey identifies a failure or guard trip across passes.
func failureKey(action, target string) string { return action + "\x00" + target }

// failureTarget is a failed action's audit target: its member, or for a
// failed creation, which has no member, the email (else the Wix member id).
func failureTarget(a domain.PlannedAction) string {
	switch {
	case a.MemberID != "":
		return a.MemberID
	case a.Email != "":
		return a.Email
	}
	return a.WixMemberID
}

// trimDetail caps s at auditDetailMax bytes, on a rune boundary.
func trimDetail(s string) string {
	if len(s) <= auditDetailMax {
		return s
	}
	cut := auditDetailMax - len("…")
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// alreadyDone notes, for a step's error, the steps of the same action that
// had already been carried out: the member is now half changed.
func alreadyDone(steps []string) string {
	if len(steps) == 0 {
		return ""
	}
	return " (already done: " + strings.Join(steps, ", ") + ")"
}

// auditDetail describes an applied action for the audit log: who it was for
// and the reason the plan gave for it.
func auditDetail(a domain.PlannedAction) string {
	who := strings.TrimSpace(a.Label)
	switch {
	case who == "" && a.Email == "":
		who = "(unnamed)"
	case who == "":
		who = "<" + a.Email + ">"
	case a.Email != "":
		who += " <" + a.Email + ">"
	}
	return who + ": " + a.Reason
}
