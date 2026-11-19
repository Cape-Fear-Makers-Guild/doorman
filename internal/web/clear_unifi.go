// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
)

// handleClearStaleUnifi drops a member's stored UniFi id that the controller
// no longer has (see reconcile.Engine.ClearStaleUnifi, which re-checks the
// controller live). Only doorman's row changes. An id that turns out to be on
// the controller after all is a 409, not a clear.
func (s *Server) handleClearStaleUnifi(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	id := r.PathValue("id")
	m, err := s.reconciler.Do(r.Context(), reconcile.ClearStaleUnifi(id))
	if errors.Is(err, reconcile.ErrUnifiIDNotStale) {
		http.Error(w, "This member's UniFi user is on the controller, so there is nothing to clear. "+
			"Run a check to refresh the dashboard.", http.StatusConflict)
		return
	}
	if err != nil {
		s.writeOpError(w, r, err)
		return
	}
	s.recordAudit(r, "member.clear_stale_unifi", id,
		fmt.Sprintf("cleared stale UniFi id %s from %s", m.UnifiUserID, memberLabel(m)))
	http.Redirect(w, r, "/members/"+id+"?"+s.refreshAfterClear(1, 0), http.StatusSeeOther)
}

// canClearStaleUnifi reports whether the member detail page offers "Clear
// stale UniFi id": the last snapshot flagged stale_unifi_id and the row has an
// id to clear. The engine re-checks the controller before clearing.
func canClearStaleUnifi(v memberView) bool {
	return slices.Contains(v.Status.Problems, "stale_unifi_id") && domain.Allows(v.Member, domain.MutateClearUnifi)
}

// staleAfter is what happens to a member's door access once its stale UniFi
// id is cleared, which decides the confirm text for both the single and the
// bulk clear.
type staleAfter int

const (
	staleAfterSuspended     staleAfter = iota // just unflagged; door user if they come back
	staleAfterSuspendedLink                   // suspended family dependent; link if it comes back
	staleAfterNextPass                        // active, own Wix plan: next sync pass gives a door user
	staleAfterManual                          // active manual: Deprovision + Reactivate to get one
	staleAfterLink                            // active dependent or sponsor fallback: link on Links page
	staleAfterRole                            // active role member: no door user, so no role; suspended next pass
)

func staleAfterFor(m *domain.Member) staleAfter {
	switch {
	case m.Status != domain.StatusMemberActive && m.ManagedBy == domain.ManagedByFamily:
		return staleAfterSuspendedLink
	case m.Status != domain.StatusMemberActive:
		return staleAfterSuspended
	case m.ManagedBy == domain.ManagedByWix && m.SponsorID == "":
		return staleAfterNextPass
	case m.ManagedBy == domain.ManagedByManual:
		return staleAfterManual
	case m.ManagedBy == domain.ManagedByUnifi:
		return staleAfterRole
	default:
		return staleAfterLink
	}
}

// clearStaleUnifiConfirm is the onsubmit confirm text for "Clear stale UniFi
// id", saying what happens to the member's door access next, which depends on
// whether they're active and who provisions their door user.
func clearStaleUnifiConfirm(v memberView) string {
	name := memberName(v)
	head := fmt.Sprintf("Clear %s's UniFi id? The controller doesn't have it. This only changes doorman's "+
		"records; nothing on UniFi changes. ", name)
	adopt := "a door user is created for them"
	if v.Member.PersonalEmail != "" {
		adopt = fmt.Sprintf("they get a door user: the existing one with %s if the controller has one, "+
			"otherwise a new one", v.Member.PersonalEmail)
	}
	switch staleAfterFor(v.Member) {
	case staleAfterSuspendedLink:
		return head + "If they're reactivated, link their door user on the Links page."
	case staleAfterSuspended:
		return head + "If they're reactivated, " + adopt + "."
	case staleAfterNextPass:
		return head + "On the next sync pass, " + adopt + "."
	case staleAfterManual:
		return head + "They'll show as missing a UniFi account. To give them one, Deprovision and then Reactivate them."
	case staleAfterRole:
		return head + "Their role came from that door user, so the next sync pass suspends them. If they're still " +
			"in a role group under a new door user, the pass adds that door user as a new role member."
	default:
		return head + "They'll show as missing a UniFi account; link their door user on the Links page."
	}
}

// clearAllStaleUnifiConfirm is the confirm text for the Problems page's
// "Clear all" on the stale_unifi_id group, broken down by what happens next.
func clearAllStaleUnifiConfirm(members []*domain.Member) string {
	counts := map[staleAfter]int{}
	for _, m := range members {
		counts[staleAfterFor(m)]++
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Clear the UniFi ids of all %d members in this group? Doorman re-checks the controller "+
		"first and skips any id it has. Only doorman's records change; nothing on UniFi changes.\n", len(members))
	line := func(n int, text string) {
		if n > 0 {
			fmt.Fprintf(&b, "\n• %d %s", n, text)
		}
	}
	line(counts[staleAfterSuspended]+counts[staleAfterSuspendedLink],
		"suspended: no longer flagged. If they come back they get a door user (a dependent needs one linked).")
	line(counts[staleAfterNextPass],
		"active on their own Wix plan: the next sync pass gives each a door user, reusing an unlinked one with their personal email where the controller has one.")
	line(counts[staleAfterLink],
		"active family or sponsor-fallback: shown as missing a UniFi account until linked on the Links page.")
	line(counts[staleAfterManual],
		"active manual: shown as missing a UniFi account; Deprovision and Reactivate to give them one.")
	line(counts[staleAfterRole],
		"active role members: suspended by the next sync pass, since their role came from that door user.")
	return b.String()
}

// handleClearAllStaleUnifi clears the stale UniFi ids of the members that
// were in the Problems page's stale_unifi_id group when the operator clicked
// (one member_id per entry, like Dismiss all), via
// reconcile.Engine.ClearStaleUnifiMany, which re-checks them all against one
// controller listing and skips any that no longer qualify. Each clear is
// audited.
func (s *Server) handleClearAllStaleUnifi(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var ids []string
	for _, id := range r.PostForm["member_id"] {
		if id = strings.TrimSpace(id); id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		http.Error(w, "at least one member_id is required", http.StatusBadRequest)
		return
	}
	var res reconcile.ClearStaleUnifiResult
	_, err := s.reconciler.Do(r.Context(), reconcile.ClearStaleUnifiMany(ids, &res))
	// Audit whatever was cleared, even if the batch stopped partway.
	for _, m := range res.Cleared {
		s.recordAudit(r, "member.clear_stale_unifi_bulk", m.ID,
			fmt.Sprintf("cleared stale UniFi id %s from %s", m.UnifiUserID, memberLabel(m)))
	}
	if err != nil {
		s.writeOpError(w, r, err)
		return
	}
	http.Redirect(w, r, "/problems?"+s.refreshAfterClear(len(res.Cleared), res.Skipped), http.StatusSeeOther)
}

// refreshAfterClear starts a read-only check pass after ids were cleared and
// returns the redirect query clearNotice reads. The clear already dropped
// stale_unifi_id from the cached snapshot; the check fills in what replaces
// it (missing_unifi_account for an active member, and the planned door user
// for one on their own Wix plan), using the same snapshot code as any pass
// rather than a second copy here. If a pass is already running it isn't
// restarted: that pass refreshes the snapshot anyway. Nothing cleared means
// nothing to refresh.
func (s *Server) refreshAfterClear(cleared, skipped int) string {
	q := url.Values{"cleared": {strconv.Itoa(cleared)}}
	if skipped > 0 {
		q.Set("skipped", strconv.Itoa(skipped))
	}
	if cleared > 0 {
		if s.reconciler.Trigger(reconcile.PassOptions{}) {
			q.Set("check", "started")
		} else {
			q.Set("check", "running")
		}
	}
	return q.Encode()
}

// clearNotice turns refreshAfterClear's redirect query into the confirmation
// shown above the member or Problems page, or "" when there is none.
func clearNotice(r *http.Request) string {
	q := r.URL.Query()
	cleared, err := strconv.Atoi(q.Get("cleared"))
	if err != nil || cleared < 0 {
		return ""
	}
	skipped, _ := strconv.Atoi(q.Get("skipped"))
	msg := fmt.Sprintf("Cleared %d stale UniFi %s.", cleared, plural(cleared, "id", "ids"))
	if skipped > 0 {
		msg += fmt.Sprintf(" Skipped %d (relinked, already cleared, or on the controller after all).", skipped)
	}
	switch q.Get("check") {
	case "started":
		msg += " A check is running to update the rest of this page; reload in a minute or two."
	case "running":
		msg += " A pass is already running and will update the rest of this page when it finishes."
	}
	return msg
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
