// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"errors"
	"net/http"
	"strings"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
)

// handleNewDependentForm serves the "add family member" form, scoped to one
// sponsor at a time — a new action on the sponsor's own member detail page
// rather than a standalone page (see member.templ's memberActions). 404s in
// dashboard-only (read-only) mode or when the id doesn't resolve; 403s when
// it resolves to a non-Wix member (only a Wix-managed member can sponsor a
// dependent — same rule LinkFamily enforces).
func (s *Server) handleNewDependentForm(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.NotFound(w, r)
		return
	}
	sv, ok := s.lookupSponsor(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	s.render(w, r, s.DependentFormPage(dependentFormView{
		SponsorID:              sv.Member.ID,
		SponsorName:            sv.Member.FirstName + " " + sv.Member.LastName,
		SponsorKnownUnentitled: sv.HasStatus && !sv.Status.WixEntitled,
		WithGoogle:             true,
		WithUnifi:              true,
	}))
}

// handleCreateFamilyDependent provisions a new family-plan dependent from the
// form posted by handleNewDependentForm, wrapping
// reconcile.Engine.ProvisionDependent via the runner (see
// Reconciler.CreateFamilyDependent). Redirects to the sponsor's own member
// page — not the new dependent's — since the sponsor's Dependents section
// already renders it.
func (s *Server) handleCreateFamilyDependent(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	sv, ok := s.lookupSponsor(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	fv := dependentFormView{
		SponsorID:              sv.Member.ID,
		SponsorName:            sv.Member.FirstName + " " + sv.Member.LastName,
		SponsorKnownUnentitled: sv.HasStatus && !sv.Status.WixEntitled,
		First:                  strings.TrimSpace(r.FormValue("first")),
		Last:                   strings.TrimSpace(r.FormValue("last")),
		PersonalEmail:          strings.TrimSpace(r.FormValue("personal_email")),
		WithGoogle:             r.FormValue("with_google") != "",
		WithUnifi:              r.FormValue("with_unifi") != "",
	}
	if fv.First == "" || fv.Last == "" {
		fv.Error = "first and last name are required"
		s.renderStatus(w, r, http.StatusBadRequest, s.DependentFormPage(fv))
		return
	}
	dependent, err := s.reconciler.Do(r.Context(), reconcile.ProvisionDependent(reconcile.DependentOptions{
		SponsorID: sv.Member.ID, First: fv.First, Last: fv.Last, PersonalEmail: fv.PersonalEmail,
		WithGoogle: fv.WithGoogle, WithUnifi: fv.WithUnifi,
	}))
	if err != nil {
		if errors.Is(err, reconcile.ErrBusy) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		fv.Error = err.Error()
		s.renderStatus(w, r, http.StatusBadRequest, s.DependentFormPage(fv))
		return
	}
	s.recordAudit(r, "member.create_dependent", dependent.ID,
		"created family dependent "+memberLabel(dependent)+", sponsored by "+memberLabel(sv.Member))
	http.Redirect(w, r, "/members/"+sv.Member.ID, http.StatusSeeOther)
}

// lookupSponsor resolves a path {id} to a memberView and validates it's
// ManagedByWix (the only kind of member allowed to sponsor a dependent — the
// same rule LinkFamily enforces at the engine level). Writes the appropriate
// 404/403/500 response itself and returns ok=false when the caller should
// stop, mirroring lookupManualMember's shape for the manual-member routes.
func (s *Server) lookupSponsor(w http.ResponseWriter, r *http.Request, id string) (sv memberView, ok bool) {
	v, err := s.lookupMemberView(r, id)
	if errors.Is(err, errMemberNotFound) {
		http.NotFound(w, r)
		return memberView{}, false
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return memberView{}, false
	}
	if domain.CanSponsor(v.Member) != nil {
		http.Error(w, "only a Wix-managed member can sponsor a family dependent", http.StatusForbidden)
		return memberView{}, false
	}
	return v, true
}
