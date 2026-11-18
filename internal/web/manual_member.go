// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
	"github.com/cfmakers/doorman/internal/store"
)

// readOnlyMessage is returned for POST mutations when this process doesn't
// own the state database (nil reconciler) — same wording handleLinkApply uses.
const readOnlyMessage = "this dashboard is read-only: it doesn't own the state database"

// manualActionVerbs gives memberAction's audit detail a readable verb for
// each action code it's called with.
var manualActionVerbs = map[string]string{
	"member.deprovision": "deprovisioned",
	"member.reactivate":  "reactivated",
	"member.delete":      "deleted",
}

// lookupMember fetches a member by ID (any managed_by). It writes a 404
// itself and returns ok=false when the caller should stop. Used only where a
// handler needs the row before running an op — handleEditMemberForm (to
// pre-fill the form) and handleResendWelcomeMember (whose op returns no row).
// Every other mutation runs its op straight away and lets writeOpError map
// whatever reconcile.Engine (via domain.Allow) rejects it with, rather than
// re-checking the managed_by rule here first.
func (s *Server) lookupMember(w http.ResponseWriter, r *http.Request, id string) (m *domain.Member, ok bool) {
	m, err := s.store.GetByID(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return nil, false
	}
	return m, true
}

// writeOpError maps an error from Runner.Do (or a lookup that reuses the same
// causes) to an HTTP response. This is the only place a status code is chosen
// for a member mutation: reconcile.ErrBusy -> 409 (another pass or Do is
// already running), domain.ErrNotAllowed -> 403 (the managed_by rule in
// domain.Allow said no), store.ErrNotFound -> 404, anything else -> 500.
func (s *Server) writeOpError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, reconcile.ErrBusy):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, domain.ErrNotAllowed):
		http.Error(w, err.Error(), http.StatusForbidden)
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// renderMemberForm renders the add/edit member form with the given status,
// first filling in fv.RoleSuggestions from the roles already in use. A store
// error there only costs the suggestions, so it's logged, not surfaced.
func (s *Server) renderMemberForm(w http.ResponseWriter, r *http.Request, status int, fv memberFormView) {
	all, err := s.store.ListAll(r.Context())
	if err != nil {
		s.log.Warn("list members for role suggestions", "err", err)
	}
	fv.RoleSuggestions = roleSuggestions(all)
	s.renderStatus(w, r, status, s.MemberFormPage(fv))
}

// roleSuggestions returns the distinct non-empty roles across members,
// sorted case-insensitively. Roles differing only in case are collapsed to
// the first spelling seen, so a stray "intern" doesn't sit beside "Intern".
func roleSuggestions(members []*domain.Member) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range members {
		key := strings.ToLower(m.Role)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, m.Role)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i]) < strings.ToLower(out[j]) })
	return out
}

// handleNewMemberForm serves the "add manual member" form. It 404s in
// dashboard-only (read-only) mode, same as any other page this process can't
// act on.
func (s *Server) handleNewMemberForm(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.NotFound(w, r)
		return
	}
	s.renderMemberForm(w, r, http.StatusOK, memberFormView{WithGoogle: true, WithUnifi: true})
}

// handleCreateManualMember provisions a new manual member from the form
// posted by handleNewMemberForm, wrapping reconcile.Engine.ProvisionManual
// via the runner (see Reconciler.CreateManualMember).
func (s *Server) handleCreateManualMember(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	fv := memberFormView{
		First:         strings.TrimSpace(r.FormValue("first")),
		Last:          strings.TrimSpace(r.FormValue("last")),
		PersonalEmail: strings.TrimSpace(r.FormValue("personal_email")),
		Role:          strings.TrimSpace(r.FormValue("role")),
		WithGoogle:    r.FormValue("with_google") != "",
		WithUnifi:     r.FormValue("with_unifi") != "",
	}
	if fv.First == "" || fv.Last == "" {
		fv.Error = "first and last name are required"
		s.renderMemberForm(w, r, http.StatusBadRequest, fv)
		return
	}
	member, err := s.reconciler.Do(r.Context(), reconcile.ProvisionManual(reconcile.ManualOptions{
		First: fv.First, Last: fv.Last, PersonalEmail: fv.PersonalEmail, Role: fv.Role,
		WithGoogle: fv.WithGoogle, WithUnifi: fv.WithUnifi,
	}))
	if err != nil {
		if errors.Is(err, reconcile.ErrBusy) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		fv.Error = err.Error()
		s.renderMemberForm(w, r, http.StatusBadRequest, fv)
		return
	}
	s.recordAudit(r, "member.create", member.ID, "created manual member "+memberLabel(member))
	http.Redirect(w, r, "/members/"+member.ID, http.StatusSeeOther)
}

// handleEditMemberForm serves the edit form for an existing manual or family
// member, pre-filled with its current name/personal email.
func (s *Server) handleEditMemberForm(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.NotFound(w, r)
		return
	}
	id := r.PathValue("id")
	m, ok := s.lookupMember(w, r, id)
	if !ok {
		return
	}
	if err := domain.Allow(m, domain.MutateEdit); err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	s.renderMemberForm(w, r, http.StatusOK, memberFormView{
		Editing: true, ID: id, First: m.FirstName, Last: m.LastName, PersonalEmail: m.PersonalEmail,
		Role: m.Role,
	})
}

// handleUpdateManualMember applies an edit posted by handleEditMemberForm.
// Whether id is manual- or family-managed is enforced by
// reconcile.Engine.UpdateManual (via domain.Allow), not re-checked here.
func (s *Server) handleUpdateManualMember(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	id := r.PathValue("id")
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	fv := memberFormView{
		Editing:       true,
		ID:            id,
		First:         strings.TrimSpace(r.FormValue("first")),
		Last:          strings.TrimSpace(r.FormValue("last")),
		PersonalEmail: strings.TrimSpace(r.FormValue("personal_email")),
		Role:          strings.TrimSpace(r.FormValue("role")),
	}
	if fv.First == "" || fv.Last == "" {
		fv.Error = "first and last name are required"
		s.renderMemberForm(w, r, http.StatusBadRequest, fv)
		return
	}
	updated, err := s.reconciler.Do(r.Context(), reconcile.UpdateManual(id, reconcile.ManualUpdateOptions{
		First: fv.First, Last: fv.Last, PersonalEmail: fv.PersonalEmail, Role: fv.Role,
	}))
	if err != nil {
		switch {
		case errors.Is(err, reconcile.ErrBusy), errors.Is(err, domain.ErrNotAllowed), errors.Is(err, store.ErrNotFound):
			s.writeOpError(w, r, err)
		default:
			fv.Error = err.Error()
			s.renderMemberForm(w, r, http.StatusBadRequest, fv)
		}
		return
	}
	s.recordAudit(r, "member.edit", id, "edited manual member "+memberLabel(updated))
	http.Redirect(w, r, "/members/"+id, http.StatusSeeOther)
}

// handleDeprovisionManualMember suspends the member's Google/UniFi access,
// leaving the row (now suspended) in place. Manual-only, enforced by
// reconcile.Engine.DeprovisionManual (via domain.Allow).
func (s *Server) handleDeprovisionManualMember(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	s.manualMemberAction(w, r, "member.deprovision", reconcile.DeprovisionManual, "/members/"+r.PathValue("id"))
}

// handleReactivateManualMember restores a deprovisioned member's Google/UniFi
// access.
func (s *Server) handleReactivateManualMember(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	s.manualMemberAction(w, r, "member.reactivate", reconcile.ReactivateManual, "/members/"+r.PathValue("id"))
}

// handleDeleteManualMember permanently removes the member's row without
// touching Google/UniFi. Redirects to the member list, since there's no
// longer a detail page to show. Unlike deprovision/reactivate, delete (like
// edit) is also allowed for family rows — enforced by
// reconcile.Engine.DeleteManual (via domain.Allow).
func (s *Server) handleDeleteManualMember(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	id := r.PathValue("id")
	s.memberAction(w, r, id, reconcile.DeleteManual, "member.delete", func(m *domain.Member) string {
		return fmt.Sprintf("%s manual member %s", manualActionVerbs["member.delete"], memberLabel(m))
	}, "/members")
}

// handleResendWelcomeMember resets the member's Google password and re-sends
// the welcome email. Unlike the other member-detail actions, this isn't
// manual-only — it applies to any managed_by (see reconcile.Engine.ResendWelcome).
// ResendWelcome's op returns no row, so the label is built from a lookup done
// before the op runs, unlike the other actions here.
func (s *Server) handleResendWelcomeMember(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	id := r.PathValue("id")
	m, ok := s.lookupMember(w, r, id)
	if !ok {
		return
	}
	s.memberAction(w, r, id, reconcile.ResendWelcome, "member.resend_welcome", func(*domain.Member) string {
		return "resent welcome email to " + memberLabel(m)
	}, "/members/"+id)
}

// manualMemberAction is the shared body for the manual-only, no-payload
// member actions (deprovision/reactivate), called only once the caller has
// confirmed s.reconciler is non-nil: run the op and redirect, building the
// audit detail from the row it returns. actionCode must be a key of
// manualActionVerbs.
func (s *Server) manualMemberAction(w http.ResponseWriter, r *http.Request, actionCode string, newOp func(id string) reconcile.Op, redirectTo string) {
	id := r.PathValue("id")
	s.memberAction(w, r, id, newOp, actionCode, func(m *domain.Member) string {
		return fmt.Sprintf("%s manual member %s", manualActionVerbs[actionCode], memberLabel(m))
	}, redirectTo)
}

// memberAction runs a no-payload id-keyed op and redirects on success, mapping
// errors via writeOpError and recording an audit_log entry once the op has
// actually succeeded. detail is called with the member the op returned (nil
// for an op like ResendWelcome that doesn't return one, in which case detail
// must have captured what it needs beforehand) to build the audit line.
func (s *Server) memberAction(w http.ResponseWriter, r *http.Request, id string, newOp func(id string) reconcile.Op, actionCode string, detail func(m *domain.Member) string, redirectTo string) {
	m, err := s.reconciler.Do(r.Context(), newOp(id))
	if err != nil {
		s.writeOpError(w, r, err)
		return
	}
	s.recordAudit(r, actionCode, id, detail(m))
	http.Redirect(w, r, redirectTo, http.StatusSeeOther)
}
