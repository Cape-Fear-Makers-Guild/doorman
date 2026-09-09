// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"errors"
	"net/http"
	"sort"
	"strings"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
)

// handleLinkExistingForm serves the "link existing member" form, scoped to
// one sponsor at a time — a new action on the sponsor's own member detail
// page (see member.templ's memberActions) for when the dependent is already
// a separate member row (e.g. joined independently) rather than a brand-new
// person (see handleNewDependentForm) or something the Links page's
// family-match tier already proposed. 404s in dashboard-only (read-only)
// mode or when the id doesn't resolve; 403s when it resolves to a non-Wix
// member (only a Wix-managed member can sponsor a dependent — same rule
// LinkFamily/ProvisionDependent enforce), reusing lookupSponsor.
func (s *Server) handleLinkExistingForm(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.NotFound(w, r)
		return
	}
	sv, ok := s.lookupSponsor(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	candidates, err := s.linkExistingCandidates(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.render(w, r, s.LinkExistingFormPage(linkExistingFormView{
		SponsorID:   sv.Member.ID,
		SponsorName: sv.Member.FirstName + " " + sv.Member.LastName,
		Candidates:  candidates,
	}))
}

// handleLinkExistingSubmit applies the pick posted by handleLinkExistingForm,
// wrapping reconcile.Engine.LinkExistingDependent via the runner. Redirects
// to the sponsor's own member page — not the dependent's — same as
// handleCreateFamilyDependent, since the sponsor's Dependents section
// already renders it.
func (s *Server) handleLinkExistingSubmit(w http.ResponseWriter, r *http.Request) {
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
	candidates, err := s.linkExistingCandidates(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	fv := linkExistingFormView{
		SponsorID:   sv.Member.ID,
		SponsorName: sv.Member.FirstName + " " + sv.Member.LastName,
		Candidates:  candidates,
		SelectedID:  strings.TrimSpace(r.FormValue("member_id")),
	}
	if fv.SelectedID == "" {
		fv.Error = "pick a member to link"
		s.renderStatus(w, r, http.StatusBadRequest, s.LinkExistingFormPage(fv))
		return
	}
	dependent, err := s.reconciler.Do(r.Context(), reconcile.LinkExistingDependent(sv.Member.ID, fv.SelectedID))
	if err != nil {
		if errors.Is(err, reconcile.ErrBusy) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		fv.Error = err.Error()
		s.renderStatus(w, r, http.StatusBadRequest, s.LinkExistingFormPage(fv))
		return
	}
	s.recordAudit(r, "member.link_existing_dependent", dependent.ID,
		"linked existing member "+memberLabel(dependent)+" as a family dependent of "+memberLabel(sv.Member))
	http.Redirect(w, r, "/members/"+sv.Member.ID, http.StatusSeeOther)
}

// linkExistingCandidates lists the members eligible to become a family
// dependent — manual members, plus Wix-managed members who aren't currently
// entitled and don't already have a sponsor fallback (e.g. someone who joined
// individually and then canceled) — sorted by name for the form's dropdown.
// Eligibility by managed_by (manual or Wix, not family — the same rule
// LinkExistingDependent enforces) is domain.MutateBecomeDependent; everything
// else here is candidate selection, not permission.
// Currently-entitled Wix members are left off: linking is for people who need
// the fallback, not a belt-and-suspenders on an active subscription.
// "Currently entitled" is read from the cached snapshot's WixEntitled (the
// same reconcile.Resolve verdict every other entitlement check in this
// package agrees with), not guessed from Status — a member can be Active with
// no snapshot yet, or briefly Active-but-unentitled between reconcile passes.
func (s *Server) linkExistingCandidates(r *http.Request) ([]linkExistingCandidate, error) {
	ctx := r.Context()
	all, err := s.store.ListAll(ctx)
	if err != nil {
		return nil, err
	}
	statuses, err := s.store.ListMemberStatus(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]linkExistingCandidate, 0, len(all))
	for _, m := range all {
		if !domain.Allows(m, domain.MutateBecomeDependent) {
			continue
		}
		if m.ManagedBy == domain.ManagedByManual {
			out = append(out, linkExistingCandidate{
				ID:   m.ID,
				Name: strings.TrimSpace(m.FirstName + " " + m.LastName),
			})
			continue
		}
		// Wix-managed: skip a member who already has a sponsor fallback, and
		// skip one who's currently entitled — see doc comment above.
		if m.SponsorID != "" {
			continue
		}
		// Prefer the cached snapshot's WixEntitled once one exists; a row with
		// no snapshot yet (just linked/created, no reconcile pass since) falls
		// back to its Status, same heuristic reconcile itself starts a new row
		// at.
		entitled := m.Status != domain.StatusMemberSuspended
		if st, ok := statuses[m.ID]; ok {
			entitled = st.WixEntitled
		}
		if entitled {
			continue
		}
		out = append(out, linkExistingCandidate{
			ID:   m.ID,
			Name: strings.TrimSpace(m.FirstName + " " + m.LastName),
			Note: "Wix member, subscription lapsed",
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
