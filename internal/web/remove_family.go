// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"fmt"
	"net/http"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
)

// handleRemoveFromFamily detaches a member from its sponsor (see
// reconcile.Engine.RemoveFromFamily): a family dependent becomes a manual
// member, a sponsor-fallback Wix member just loses the fallback. Eligibility
// is enforced by the engine via domain.Allow(MutateLeaveFamily). The row is
// looked up first only to name the former sponsor in the audit line, since
// the op clears SponsorID.
func (s *Server) handleRemoveFromFamily(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	id := r.PathValue("id")
	before, ok := s.lookupMember(w, r, id)
	if !ok {
		return
	}
	sponsor := "a missing sponsor"
	if sp, err := s.store.GetByID(r.Context(), before.SponsorID); err == nil {
		sponsor = memberLabel(sp)
	}
	s.memberAction(w, r, id, reconcile.RemoveFromFamily, "member.remove_from_family", func(m *domain.Member) string {
		return fmt.Sprintf("removed %s from %s's family (now managed_by=%s)", memberLabel(m), sponsor, m.ManagedBy)
	}, "/members/"+id)
}

// removeFromFamilyConfirm is the onsubmit confirm text for the member detail
// page's "Remove from family" button, spelling out what happens to access,
// which differs for a family dependent and a sponsor-fallback Wix member.
func removeFromFamilyConfirm(v memberView) string {
	name := memberName(v)
	sponsor := v.SponsorName
	if sponsor == "" {
		sponsor = "their (missing) sponsor"
	}
	if v.Member.ManagedBy == domain.ManagedByWix {
		return fmt.Sprintf("Remove %s from %s's family? %s will rely on their own Wix plan only: if it isn't "+
			"active, the next sync pass suspends their Google account and UniFi door access.", name, sponsor, name)
	}
	return fmt.Sprintf("Remove %s from %s's family? %s becomes a manual member and keeps their current "+
		"Google/UniFi access (%s). Deprovision or delete them afterwards to change that. This only updates "+
		"doorman's own records.", name, sponsor, name, v.Member.Status)
}
