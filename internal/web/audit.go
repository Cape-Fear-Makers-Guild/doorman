// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"fmt"
	"net/http"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/link"
)

// memberLabel formats a member for an audit-log detail string: "First Last
// <email>", falling back to the Google email when there's no personal email
// on file, or to just the name when there's neither.
func memberLabel(m *domain.Member) string {
	email := m.PersonalEmail
	if email == "" {
		email = m.GoogleEmail
	}
	name := m.FirstName + " " + m.LastName
	if email == "" {
		return name
	}
	return fmt.Sprintf("%s <%s>", name, email)
}

// linkCandidateDetail formats a confirmed /links proposal for the audit log.
func linkCandidateDetail(c *link.Candidate) string {
	return fmt.Sprintf("linked Wix member %s (%s tier)", c.Wix.Label, c.Tier)
}

// familyCandidateDetail formats a confirmed family-tier /links proposal for
// the audit log.
func familyCandidateDetail(c *link.FamilyCandidate) string {
	return fmt.Sprintf("linked %s %s as a family dependent of %s", c.FirstName, c.LastName, c.SponsorName)
}

// recordAudit appends one audit_log row for a mutation this request just
// completed successfully. actor is whatever HTTP Basic Auth username signed
// the request — the only identity available until per-user OAuth lands (see
// issue #20). Called only after the mutation itself has already succeeded, so
// a failed write here is logged and swallowed rather than surfaced to the
// caller: the mutation happened regardless, and a 500 at this point would be
// misleading.
func (s *Server) recordAudit(r *http.Request, action, targetID, detail string) {
	actor, _, _ := r.BasicAuth()
	err := s.store.RecordAuditEntry(r.Context(), domain.AuditEntry{
		At: s.now(), Actor: actor, Action: action, TargetID: targetID, Detail: detail,
	})
	if err != nil {
		s.log.Error("record audit entry failed", "action", action, "target_id", targetID, "err", err)
	}
}
