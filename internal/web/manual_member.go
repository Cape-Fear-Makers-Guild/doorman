// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/reconcile"
)

// readOnlyMessage is returned for POST mutations when this process doesn't
// own the state database (nil reconciler) — same wording handleLinkApply uses.
const readOnlyMessage = "this dashboard is read-only: it doesn't own the state database"

// manualActionVerbs gives manualMemberAction's audit detail a readable verb
// for each action code it's called with.
var manualActionVerbs = map[string]string{
	"member.deprovision": "deprovisioned",
	"member.reactivate":  "reactivated",
	"member.delete":      "deleted",
}

// lookupManualMember fetches a member by ID and confirms it's manual-managed,
// so edit/deprovision/reactivate/delete can't be pointed at a Wix or family
// row. It writes the appropriate 404/403 response itself and returns ok=false
// when the caller should stop.
func (s *Server) lookupManualMember(w http.ResponseWriter, r *http.Request, id string) (m *domain.Member, ok bool) {
	m, err := s.store.GetByID(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return nil, false
	}
	if m.ManagedBy != domain.ManagedByManual {
		http.Error(w, "this member isn't manually managed", http.StatusForbidden)
		return nil, false
	}
	return m, true
}

// lookupEditableMember fetches a member by ID and confirms it's manual- or
// family-managed, so edit/delete can be used on either kind of
// locally-created row (unlike deprovision/reactivate, which stay
// manual-only — see lookupManualMember). It writes the appropriate 404/403
// response itself and returns ok=false when the caller should stop.
func (s *Server) lookupEditableMember(w http.ResponseWriter, r *http.Request, id string) (m *domain.Member, ok bool) {
	m, err := s.store.GetByID(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return nil, false
	}
	if m.ManagedBy != domain.ManagedByManual && m.ManagedBy != domain.ManagedByFamily {
		http.Error(w, "this member isn't manually or family managed", http.StatusForbidden)
		return nil, false
	}
	return m, true
}

// lookupMember fetches a member by ID (any managed_by). It writes a 404
// itself and returns ok=false when the caller should stop.
func (s *Server) lookupMember(w http.ResponseWriter, r *http.Request, id string) (m *domain.Member, ok bool) {
	m, err := s.store.GetByID(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return nil, false
	}
	return m, true
}

// handleNewMemberForm serves the "add manual member" form. It 404s in
// dashboard-only (read-only) mode, same as any other page this process can't
// act on.
func (s *Server) handleNewMemberForm(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.NotFound(w, r)
		return
	}
	s.render(w, r, s.MemberFormPage(memberFormView{WithGoogle: true, WithUnifi: true}))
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
		WithGoogle:    r.FormValue("with_google") != "",
		WithUnifi:     r.FormValue("with_unifi") != "",
	}
	if fv.First == "" || fv.Last == "" {
		fv.Error = "first and last name are required"
		s.renderStatus(w, r, http.StatusBadRequest, s.MemberFormPage(fv))
		return
	}
	member, err := s.reconciler.CreateManualMember(r.Context(), reconcile.ManualOptions{
		First: fv.First, Last: fv.Last, PersonalEmail: fv.PersonalEmail,
		WithGoogle: fv.WithGoogle, WithUnifi: fv.WithUnifi,
	})
	if err != nil {
		if errors.Is(err, reconcile.ErrLinkBusy) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		fv.Error = err.Error()
		s.renderStatus(w, r, http.StatusBadRequest, s.MemberFormPage(fv))
		return
	}
	s.recordAudit(r, "member.create", member.ID, "created manual member "+memberLabel(member))
	http.Redirect(w, r, "/members/"+member.ID, http.StatusSeeOther)
}

// handleEditMemberForm serves the edit form for an existing manual member,
// pre-filled with its current name/personal email.
func (s *Server) handleEditMemberForm(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.NotFound(w, r)
		return
	}
	id := r.PathValue("id")
	m, ok := s.lookupEditableMember(w, r, id)
	if !ok {
		return
	}
	s.render(w, r, s.MemberFormPage(memberFormView{
		Editing: true, ID: id, First: m.FirstName, Last: m.LastName, PersonalEmail: m.PersonalEmail,
	}))
}

// handleUpdateManualMember applies an edit posted by handleEditMemberForm.
func (s *Server) handleUpdateManualMember(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	id := r.PathValue("id")
	if _, ok := s.lookupEditableMember(w, r, id); !ok {
		return
	}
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
	}
	if fv.First == "" || fv.Last == "" {
		fv.Error = "first and last name are required"
		s.renderStatus(w, r, http.StatusBadRequest, s.MemberFormPage(fv))
		return
	}
	updated, err := s.reconciler.UpdateManualMember(r.Context(), id, reconcile.ManualUpdateOptions{
		First: fv.First, Last: fv.Last, PersonalEmail: fv.PersonalEmail,
	})
	if err != nil {
		if errors.Is(err, reconcile.ErrLinkBusy) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		fv.Error = err.Error()
		s.renderStatus(w, r, http.StatusBadRequest, s.MemberFormPage(fv))
		return
	}
	s.recordAudit(r, "member.edit", id, "edited manual member "+memberLabel(updated))
	http.Redirect(w, r, "/members/"+id, http.StatusSeeOther)
}

// handleDeprovisionManualMember suspends the member's Google/UniFi access,
// leaving the row (now suspended) in place.
func (s *Server) handleDeprovisionManualMember(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	s.manualMemberAction(w, r, "member.deprovision", s.reconciler.DeprovisionManualMember, "/members/"+r.PathValue("id"))
}

// handleReactivateManualMember restores a deprovisioned member's Google/UniFi
// access.
func (s *Server) handleReactivateManualMember(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	s.manualMemberAction(w, r, "member.reactivate", s.reconciler.ReactivateManualMember, "/members/"+r.PathValue("id"))
}

// handleDeleteManualMember permanently removes the member's row without
// touching Google/UniFi. Redirects to the member list, since there's no
// longer a detail page to show. Unlike deprovision/reactivate, delete (like
// edit) is also allowed for family rows — see lookupEditableMember.
func (s *Server) handleDeleteManualMember(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	id := r.PathValue("id")
	m, ok := s.lookupEditableMember(w, r, id)
	if !ok {
		return
	}
	detail := fmt.Sprintf("%s manual member %s", manualActionVerbs["member.delete"], memberLabel(m))
	s.memberAction(w, r, id, s.reconciler.DeleteManualMember, "member.delete", detail, "/members")
}

// handleResendWelcomeMember resets the member's Google password and re-sends
// the welcome email. Unlike the other member-detail actions, this isn't
// manual-only — it applies to any managed_by (see reconcile.Engine.ResendWelcome).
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
	s.memberAction(w, r, id, s.reconciler.ResendWelcome, "member.resend_welcome",
		"resent welcome email to "+memberLabel(m), "/members/"+id)
}

// manualMemberAction is the shared body for the manual-only, no-payload
// member actions (deprovision/reactivate), called only once the caller has
// confirmed s.reconciler is non-nil: validate the target is manual-managed,
// run the action, then redirect. actionCode must be a key of
// manualActionVerbs. Delete uses the same manualActionVerbs/memberAction
// plumbing but calls it directly (see handleDeleteManualMember), since it
// also permits family rows via lookupEditableMember instead of
// lookupManualMember.
func (s *Server) manualMemberAction(w http.ResponseWriter, r *http.Request, actionCode string, action func(ctx context.Context, id string) error, redirectTo string) {
	id := r.PathValue("id")
	m, ok := s.lookupManualMember(w, r, id)
	if !ok {
		return
	}
	detail := fmt.Sprintf("%s manual member %s", manualActionVerbs[actionCode], memberLabel(m))
	s.memberAction(w, r, id, action, actionCode, detail, redirectTo)
}

// memberAction runs a no-payload id-keyed action and redirects on success,
// mapping reconcile.ErrLinkBusy to 409 and recording an audit_log entry once
// the action has actually succeeded. Shared by manualMemberAction and
// handleResendWelcomeMember, which each look up (and authorize) the target
// row differently before calling this.
func (s *Server) memberAction(w http.ResponseWriter, r *http.Request, id string, action func(ctx context.Context, id string) error, actionCode, detail, redirectTo string) {
	if err := action(r.Context(), id); err != nil {
		if errors.Is(err, reconcile.ErrLinkBusy) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.recordAudit(r, actionCode, id, detail)
	http.Redirect(w, r, redirectTo, http.StatusSeeOther)
}
