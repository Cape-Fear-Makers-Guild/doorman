// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/cfmakers/doorman/internal/domain"
)

// Dismissing an unmatched entry hides it from the Problems page and the
// Overview/Discord counts. It writes only the dismissed_entries table; nothing
// in Wix, Google, UniFi, or the members table changes, and the Links page still
// matches against dismissed entries. Only problem codes allowed by
// domain.CanDismissUnmatched can be dismissed, and that is checked here, not
// just by hiding the button.

// unmatchedDetail formats an unmatched entry for an audit-log detail string.
func unmatchedDetail(verb string, u domain.UnmatchedEntry) string {
	who := u.Label
	if u.Email != "" {
		who = fmt.Sprintf("%s <%s>", u.Label, u.Email)
	}
	return fmt.Sprintf("%s %s entry %s (%s)", verb, u.Source, who, u.Problem)
}

// findUnmatched returns the current snapshot entry with the given key.
func (s *Server) findUnmatched(r *http.Request, source, externalID, problem string) (domain.UnmatchedEntry, bool, error) {
	entries, err := s.store.ListUnmatched(r.Context())
	if err != nil {
		return domain.UnmatchedEntry{}, false, err
	}
	for _, u := range entries {
		if u.Source == source && u.ExternalID == externalID && u.Problem == problem {
			return u, true, nil
		}
	}
	return domain.UnmatchedEntry{}, false, nil
}

// unmatchedKey reads the (source, external_id, problem) form fields.
func unmatchedKey(r *http.Request) (source, externalID, problem string, ok bool) {
	source = strings.TrimSpace(r.FormValue("source"))
	externalID = strings.TrimSpace(r.FormValue("external_id"))
	problem = strings.TrimSpace(r.FormValue("problem"))
	return source, externalID, problem, source != "" && externalID != "" && problem != ""
}

const staleEntryMessage = "that entry is no longer current — reload the page"

func (s *Server) handleDismissUnmatched(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	source, externalID, problem, ok := unmatchedKey(r)
	if !ok {
		http.Error(w, "source, external_id, and problem are required", http.StatusBadRequest)
		return
	}
	if !domain.CanDismissUnmatched(problem) {
		http.Error(w, "entries with this problem can't be dismissed", http.StatusForbidden)
		return
	}
	u, found, err := s.findUnmatched(r, source, externalID, problem)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !found {
		http.Error(w, staleEntryMessage, http.StatusConflict)
		return
	}
	if !u.Dismissed {
		if err := s.store.DismissUnmatched(r.Context(), source, externalID, problem); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		s.recordAudit(r, "unmatched.dismiss", externalID, unmatchedDetail("dismissed", u))
	}
	http.Redirect(w, r, "/problems", http.StatusSeeOther)
}

// handleDismissAllUnmatched dismisses the entries of one problem group that
// were on screen when the operator clicked: the form posts each one's
// external_id, so an entry added by a pass after the page loaded stays visible.
// Submitted ids that are no longer current are skipped.
func (s *Server) handleDismissAllUnmatched(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	problem := strings.TrimSpace(r.PostForm.Get("problem"))
	ids := r.PostForm["external_id"]
	if problem == "" || len(ids) == 0 {
		http.Error(w, "problem and at least one external_id are required", http.StatusBadRequest)
		return
	}
	if !domain.CanDismissUnmatched(problem) {
		http.Error(w, "entries with this problem can't be dismissed", http.StatusForbidden)
		return
	}
	entries, err := s.store.ListUnmatched(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	current := make(map[string]domain.UnmatchedEntry)
	for _, u := range entries {
		if u.Problem == problem && !u.Dismissed {
			current[u.ExternalID] = u
		}
	}
	for _, id := range ids {
		u, ok := current[strings.TrimSpace(id)]
		if !ok {
			continue
		}
		delete(current, u.ExternalID) // ignore a repeated id
		if err := s.store.DismissUnmatched(r.Context(), u.Source, u.ExternalID, u.Problem); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		s.recordAudit(r, "unmatched.dismiss_bulk", u.ExternalID, unmatchedDetail("dismissed", u))
	}
	http.Redirect(w, r, "/problems", http.StatusSeeOther)
}

func (s *Server) handleRestoreUnmatched(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	source, externalID, problem, ok := unmatchedKey(r)
	if !ok {
		http.Error(w, "source, external_id, and problem are required", http.StatusBadRequest)
		return
	}
	u, found, err := s.findUnmatched(r, source, externalID, problem)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !found {
		http.Error(w, staleEntryMessage, http.StatusConflict)
		return
	}
	if u.Dismissed {
		if err := s.store.RestoreUnmatched(r.Context(), source, externalID, problem); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		s.recordAudit(r, "unmatched.restore", externalID, unmatchedDetail("restored", u))
	}
	http.Redirect(w, r, "/problems", http.StatusSeeOther)
}

// dismissAllConfirm is the confirm text for a group's "Dismiss all" button.
func dismissAllConfirm(n int) string {
	return fmt.Sprintf("Dismiss all %d entries in this group? They'll be hidden from Problems "+
		"and the counts, but stay on the Links page. You can restore them below.", n)
}
