// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"context"
	"strings"

	"github.com/cfmakers/doorman/internal/domain"
)

// AuditActor is the audit_log actor for changes a sync pass makes on its
// own, as distinct from a person's dashboard or Discord login.
const AuditActor = "reconcile"

// AuditAction is the audit_log action code for an applied plan action:
// "member.<type>", e.g. "member.deprovision" for a suspend. The "member."
// prefix is what links the row to its member on the audit page.
func AuditAction(actionType string) string { return "member." + actionType }

// auditApplied writes one audit_log row for each action an applied pass
// actually carried out (PlannedAction.Done). Planned, withheld, and failed
// actions write nothing, so a read-only pass writes nothing either. created
// supplies the member id for a creation action, whose PlannedAction has none.
//
// A failed write is logged at error level and otherwise ignored: the change
// already happened, and the pass's own history still records it.
func (e *Engine) auditApplied(ctx context.Context, plan []domain.PlannedAction, created map[int]string) {
	at := e.opt.Now()
	for i, a := range plan {
		if !a.Done {
			continue
		}
		target := a.MemberID
		if target == "" {
			target = created[i]
		}
		entry := domain.AuditEntry{
			At: at, Actor: AuditActor, Action: AuditAction(a.Type),
			TargetID: target, Detail: auditDetail(a),
		}
		if err := e.store.RecordAuditEntry(ctx, entry); err != nil {
			e.log.Error("record audit entry failed", "action", entry.Action, "member_id", target, "err", err)
		}
	}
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
