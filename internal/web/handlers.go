// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/cfmakers/doorman/internal/link"
	"github.com/cfmakers/doorman/internal/reconcile"
	"github.com/cfmakers/doorman/internal/store"
)

// diagnosticsProbeTimeout bounds each Diagnose call so a hung upstream can't
// collide with the server's 30s WriteTimeout (see cli/serve.go).
const diagnosticsProbeTimeout = 10 * time.Second

// errMemberNotFound is returned by lookupMemberView for an unknown id,
// distinct from a genuine store error, so a caller can tell a 404 from a 500.
var errMemberNotFound = errors.New("member not found")

// lookupMemberView finds one memberView by id among memberViews(r)'s full
// list. There's no single-member status lookup today, only
// store.ListMemberStatus's full map, so this is the same pattern
// handleMemberDetail already uses inline.
func (s *Server) lookupMemberView(r *http.Request, id string) (memberView, error) {
	views, err := s.memberViews(r)
	if err != nil {
		return memberView{}, err
	}
	for _, v := range views {
		if v.Member.ID == id {
			return v, nil
		}
	}
	return memberView{}, errMemberNotFound
}

// memberViews loads every member joined with its cached status, sorted by name.
func (s *Server) memberViews(r *http.Request) ([]memberView, error) {
	ctx := r.Context()
	members, err := s.store.ListAll(ctx)
	if err != nil {
		return nil, err
	}
	statuses, err := s.store.ListMemberStatus(ctx)
	if err != nil {
		return nil, err
	}
	nameByID := make(map[string]string, len(members))
	for _, m := range members {
		nameByID[m.ID] = strings.TrimSpace(m.FirstName + " " + m.LastName)
	}
	// dependentsBySponsor groups members riding on a sponsor's entitlement by
	// that sponsor — the reverse direction of the SponsorName lookup below —
	// for the member detail page's Dependents section. Covers both
	// ManagedByFamily dependents and ManagedByWix members that carry a
	// SponsorID as a fallback (LinkExistingDependent).
	dependentsBySponsor := make(map[string][]*domain.Member)
	for _, m := range members {
		if m.SponsorID != "" {
			dependentsBySponsor[m.SponsorID] = append(dependentsBySponsor[m.SponsorID], m)
		}
	}
	for _, deps := range dependentsBySponsor {
		sort.Slice(deps, func(i, j int) bool {
			if deps[i].LastName != deps[j].LastName {
				return deps[i].LastName < deps[j].LastName
			}
			return deps[i].FirstName < deps[j].FirstName
		})
	}
	views := make([]memberView, 0, len(members))
	for _, m := range members {
		st, ok := statuses[m.ID]
		v := memberView{Member: m, Status: st, HasStatus: ok, CanWrite: s.reconciler != nil}
		if m.SponsorID != "" {
			v.SponsorName, v.SponsorExists = nameByID[m.SponsorID]
		}
		if m.ManagedBy == domain.ManagedByWix {
			for _, d := range dependentsBySponsor[m.ID] {
				v.Dependents = append(v.Dependents, dependentView{
					ID:     d.ID,
					Name:   strings.TrimSpace(d.FirstName + " " + d.LastName),
					Status: d.Status,
				})
			}
		}
		views = append(views, v)
	}
	sort.Slice(views, func(i, j int) bool {
		a, b := views[i].Member, views[j].Member
		if a.LastName != b.LastName {
			return a.LastName < b.LastName
		}
		return a.FirstName < b.FirstName
	})
	return views, nil
}

// overviewData loads everything the overview page (and its auto-refreshing
// panel fragment) needs.
func (s *Server) overviewData(r *http.Request) (overviewView, error) {
	ctx := r.Context()
	runs, err := s.store.ListReconcileRuns(ctx, 20)
	if err != nil {
		return overviewView{}, err
	}
	statuses, err := s.store.ListMemberStatus(ctx)
	if err != nil {
		return overviewView{}, err
	}
	unmatched, err := s.store.ListUnmatched(ctx)
	if err != nil {
		return overviewView{}, err
	}
	members, err := s.store.ListAll(ctx)
	if err != nil {
		return overviewView{}, err
	}

	ov := overviewView{
		// A failed pass recorded no counts, so the tiles describe the latest
		// pass that completed; the panel calls out a failed latest pass
		// separately.
		LastRun:        domain.LatestCompleted(runs),
		Runs:           runs,
		UnmatchedCount: domain.CountUndismissed(unmatched),
		OrphanCount:    orphanCount(members),
	}
	for _, st := range statuses {
		ov.ProblemCount += len(st.Problems)
	}
	return ov, nil
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	ov, err := s.overviewData(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.render(w, r, s.OverviewPage(ov))
}

// handleStyleGuide serves the living style guide — a static page rendering every
// design token and shared component with the real stylesheet. It touches no
// store, so it works even before any reconcile pass has run.
func (s *Server) handleStyleGuide(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, s.StyleGuidePage())
}

// handleOverviewPanel serves the fragment the overview page polls every 30s
// (see OverviewPanel's hx-trigger) to refresh the tiles and recent-run table
// in place.
func (s *Server) handleOverviewPanel(w http.ResponseWriter, r *http.Request) {
	ov, err := s.overviewData(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.render(w, r, OverviewPanel(ov))
}

func (s *Server) handleMembers(w http.ResponseWriter, r *http.Request) {
	views, err := s.memberViews(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.render(w, r, s.MembersPage(views, s.reconciler != nil, anyWaiverState(views)))
}

// handleMemberRows serves the live-search fragment: the members page's search
// box issues hx-get requests here on every keystroke and swaps the result
// into the table body (see MembersPage/MemberRows).
func (s *Server) handleMemberRows(w http.ResponseWriter, r *http.Request) {
	views, err := s.memberViews(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// Decided from every member, not the matches, so the search never drops
	// the column from a table that has it.
	showWaivers := anyWaiverState(views)
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	if q != "" {
		filtered := views[:0:0]
		for _, v := range views {
			haystack := strings.ToLower(v.Member.FirstName + " " + v.Member.LastName + " " + v.Member.GoogleEmail + " " + v.Member.PersonalEmail + " " + planCell(v))
			if showWaivers {
				_, text := waiverBadge(v.Status.WaiverState)
				haystack += " " + text
			}
			if strings.Contains(haystack, q) {
				filtered = append(filtered, v)
			}
		}
		views = filtered
	}
	s.render(w, r, MemberRows(views, "no members match", showWaivers))
}

func (s *Server) handleMemberDetail(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	views, err := s.memberViews(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	for _, v := range views {
		if v.Member.ID == id {
			v.Notice = clearNotice(r)
			if v.Notice == "" {
				v.Notice = waiverNotice(r)
			}
			if v.WaiverLinks, v.Exemption, err = s.memberWaiverData(r, id); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			entries, err := s.store.ListAuditEntriesForTargets(r.Context(), memberAuditIDs(v.Member), memberActivityLimit+1)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if v.ActivityMore = len(entries) > memberActivityLimit; v.ActivityMore {
				entries = entries[:memberActivityLimit]
			}
			v.Activity = auditViews(entries, nil)
			s.render(w, r, s.MemberPage(v))
			return
		}
	}
	http.NotFound(w, r)
}

// planData loads the latest pass + its actions and a short run history for the
// /plan page and its polling fragment.
func (s *Server) planData(r *http.Request) (planView, error) {
	ctx := r.Context()
	runs, err := s.store.ListReconcileRuns(ctx, 20)
	if err != nil {
		return planView{}, err
	}
	statuses, err := s.store.ListMemberStatus(ctx)
	if err != nil {
		return planView{}, err
	}
	pv := planView{
		Recent:    runs,
		HasRunner: s.reconciler != nil,
		Statuses:  statuses,
	}
	if s.reconciler != nil {
		status := s.reconciler.Status()
		pv.ApplyEnabled = status.ApplyEnabled
		pv.Running = status.Running
	}
	// A failed pass recorded no plan, so show the latest one that completed.
	if latest := domain.LatestCompleted(runs); latest != nil {
		pv.LatestRun = latest
		actions, err := s.store.ListPlanActions(ctx, latest.ID)
		if err != nil {
			return planView{}, err
		}
		pv.Actions = actions
	}
	return pv, nil
}

func (s *Server) handlePlan(w http.ResponseWriter, r *http.Request) {
	pv, err := s.planData(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.render(w, r, s.PlanPage(pv))
}

// handleDiagnostics renders the Diagnostics page with a "Run checks" prompt —
// probes run on demand only, never on GET.
func (s *Server) handleDiagnostics(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, s.DiagnosticsPage(diagnosticsView{HasRunner: s.reconciler != nil}))
}

// handleDiagnosticsRun runs the connectivity probes and returns the results
// fragment. Mirrors the s.reconciler == nil → 403 guard used elsewhere (e.g.
// triggerAndRenderPanel).
func (s *Server) handleDiagnosticsRun(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, "no sync credentials configured", http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), diagnosticsProbeTimeout)
	defer cancel()
	checks := s.reconciler.Diagnose(ctx)
	s.render(w, r, DiagnosticsResults(diagnosticsView{HasRunner: true, Checks: checks, Ran: true}))
}

// auditEntryLimit caps how many audit_log rows the /audit page shows.
const auditEntryLimit = 200

// memberActivityLimit caps the member detail page's Activity section; past
// it, the section links to /audit?member=.
const memberActivityLimit = 25

// handleAudit serves /audit, or with ?member=<id> just that member's rows (the
// Activity section's "show all" link).
func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if id := r.URL.Query().Get("member"); id != "" {
		m, err := s.store.GetByID(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		entries, err := s.store.ListAuditEntriesForTargets(ctx, memberAuditIDs(m), auditEntryLimit)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		s.render(w, r, s.AuditPage(auditViews(entries, nil), m))
		return
	}
	entries, err := s.store.ListAuditEntries(ctx, auditEntryLimit)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	members, err := s.store.ListAll(ctx)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	memberIDs := make(map[string]bool, len(members))
	for _, m := range members {
		memberIDs[m.ID] = true
	}
	s.render(w, r, s.AuditPage(auditViews(entries, memberIDs), nil))
}

func (s *Server) handlePlanPanel(w http.ResponseWriter, r *http.Request) {
	pv, err := s.planData(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.render(w, r, PlanPanel(pv))
}

func (s *Server) handlePlanDetail(w http.ResponseWriter, r *http.Request) {
	runID, err := strconv.ParseInt(r.PathValue("runID"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	runs, err := s.store.ListReconcileRuns(ctx, 200)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	for i := range runs {
		if runs[i].ID == runID {
			actions, err := s.store.ListPlanActions(ctx, runID)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			statuses, err := s.store.ListMemberStatus(ctx)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			s.render(w, r, s.PlanDetailPage(runs[i], actions, statuses))
			return
		}
	}
	http.NotFound(w, r)
}

// handlePlanCheck triggers a read-only pass; handlePlanReconcile triggers a full
// (mutating) one. Both kick the pass off asynchronously (the runner serializes
// and no-ops if one is already in flight) and return the refreshed panel, which
// then polls itself until the pass completes.
func (s *Server) handlePlanCheck(w http.ResponseWriter, r *http.Request) {
	s.triggerAndRenderPanel(w, r, reconcile.PassOptions{})
}

func (s *Server) handlePlanReconcile(w http.ResponseWriter, r *http.Request) {
	s.triggerAndRenderPanel(w, r, reconcile.PassOptions{Apply: true})
}

// handlePlanOverride triggers a full pass that overrides the safety guards
// (issue #114) for up to the given number of creations and suspensions: the
// counts the last pass withheld (door PINs from waivers too), which the
// person just confirmed. If the pass
// plans more than they approved, the guard withholds them again and the Plan
// panel asks again with the new count.
func (s *Server) handlePlanOverride(w http.ResponseWriter, r *http.Request) {
	creations, errC := nonNegativeInt(r.FormValue("creations"))
	suspensions, errS := nonNegativeInt(r.FormValue("suspensions"))
	pins, errP := nonNegativeInt(r.FormValue("pins"))
	if errC != nil || errS != nil || errP != nil || creations+suspensions+pins == 0 {
		http.Error(w, "override needs a count of creations, suspensions, and/or PINs to allow", http.StatusBadRequest)
		return
	}
	s.triggerAndRenderPanel(w, r, reconcile.PassOptions{
		Apply: true, AllowCreations: creations, AllowSuspensions: suspensions, AllowPINs: pins,
	})
}

// nonNegativeInt parses an optional form count: "" is 0.
func nonNegativeInt(v string) (int, error) {
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err == nil && n < 0 {
		err = fmt.Errorf("negative count %d", n)
	}
	return n, err
}

func (s *Server) triggerAndRenderPanel(w http.ResponseWriter, r *http.Request, po reconcile.PassOptions) {
	if s.reconciler == nil {
		http.Error(w, "no sync credentials configured", http.StatusForbidden)
		return
	}
	started := s.reconciler.Trigger(po)
	// Only a full (apply) pass is a mutation worth auditing; a read-only check
	// changes nothing, and a no-op trigger (one was already running) didn't
	// start anything new to record. What the applied pass actually did is
	// already captured separately in reconcile_runs/planned_actions.
	switch {
	case !started || !po.Apply:
	case po.AllowCreations > 0 || po.AllowSuspensions > 0 || po.AllowPINs > 0:
		s.recordAudit(r, "plan.override", "", overrideDetail(po))
	default:
		s.recordAudit(r, "plan.reconcile", "", "triggered a full sync pass")
	}
	s.handlePlanPanel(w, r)
}

// overrideDetail describes an override for the audit log.
func overrideDetail(po reconcile.PassOptions) string {
	var parts []string
	if po.AllowCreations > 0 {
		parts = append(parts, fmt.Sprintf("up to %d creations", po.AllowCreations))
	}
	if po.AllowSuspensions > 0 {
		parts = append(parts, fmt.Sprintf("up to %d suspensions", po.AllowSuspensions))
	}
	if po.AllowPINs > 0 {
		parts = append(parts, fmt.Sprintf("up to %d door PINs", po.AllowPINs))
	}
	return "triggered a full sync pass overriding the safety guards: " + strings.Join(parts, " and ")
}

// linkCandidates recomputes the current link proposals from the cached
// snapshot: the email/name tiers (anchored on unmatched Wix entries) and the
// family tier (anchored on existing Wix-managed members as candidate
// sponsors).
//
// Entries whose account is already recorded on some member row are dropped first:
// the snapshot is only refreshed by a reconcile pass, so without this a link the
// operator just confirmed would keep being proposed until the next pass ran.
//
// The family tier also skips an account whose email is an existing member's
// personal email: it belongs to that member (e.g. a door user migrated to a
// new controller and not yet relinked, which the member's next door-user
// step adopts by email), so proposing it as a new dependent would make a
// second row for the same person.
func (s *Server) linkCandidates(r *http.Request) ([]link.Candidate, []link.FamilyCandidate, error) {
	ctx := r.Context()
	unmatched, err := s.store.ListUnmatched(ctx)
	if err != nil {
		return nil, nil, err
	}
	members, err := s.store.ListAll(ctx)
	if err != nil {
		return nil, nil, err
	}
	linked := make(map[string]bool, len(members)*3)
	memberEmail := make(map[string]bool, len(members))
	var sponsors []*domain.Member
	for _, m := range members {
		for _, id := range []string{m.WixMemberID, m.GoogleUserID, m.UnifiUserID} {
			if id != "" {
				linked[id] = true
			}
		}
		if e := strings.ToLower(strings.TrimSpace(m.PersonalEmail)); e != "" {
			memberEmail[e] = true
		}
		if domain.CanSponsor(m) == nil {
			sponsors = append(sponsors, m)
		}
	}
	fresh := unmatched[:0:0]
	var familyPool []domain.UnmatchedEntry
	for _, u := range unmatched {
		if linked[u.ExternalID] {
			continue
		}
		fresh = append(fresh, u)
		if !memberEmail[strings.ToLower(strings.TrimSpace(u.Email))] {
			familyPool = append(familyPool, u)
		}
	}
	return link.Propose(fresh), link.ProposeFamily(familyPool, sponsors), nil
}

func (s *Server) linksData(r *http.Request) (linksView, error) {
	candidates, familyCandidates, err := s.linkCandidates(r)
	if err != nil {
		return linksView{}, err
	}
	lv := linksView{HasRunner: s.reconciler != nil}
	if s.reconciler != nil {
		lv.ApplyEnabled = s.reconciler.Status().LinkApplyEnabled
	}
	for _, c := range candidates {
		if c.Tier == link.TierEmail {
			lv.EmailMatches = append(lv.EmailMatches, c)
		} else {
			lv.NameMatches = append(lv.NameMatches, c)
		}
	}
	lv.FamilyMatches = familyCandidates
	return lv, nil
}

func (s *Server) handleLinks(w http.ResponseWriter, r *http.Request) {
	lv, err := s.linksData(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if lv.Waivers, err = s.unmatchedWaivers(r); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	lv.Notice = waiverNotice(r)
	s.render(w, r, s.LinksPage(lv))
}

// handleLinkApply confirms one proposal. The form posts only the candidate id: the
// handler re-derives the proposals and looks that id up, so what gets written is
// always something this server computed, never fields a client supplied. A stale
// page (the snapshot moved on, so the id no longer matches) is rejected rather
// than applied against different accounts than the operator saw.
func (s *Server) handleLinkApply(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	id := strings.TrimSpace(r.FormValue("candidate_id"))
	if id == "" {
		http.Error(w, "candidate_id required", http.StatusBadRequest)
		return
	}
	candidates, familyCandidates, err := s.linkCandidates(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var found *link.Candidate
	for i := range candidates {
		if candidates[i].ID == id {
			found = &candidates[i]
			break
		}
	}
	var foundFamily *link.FamilyCandidate
	if found == nil {
		for i := range familyCandidates {
			if familyCandidates[i].ID == id {
				foundFamily = &familyCandidates[i]
				break
			}
		}
	}
	if found == nil && foundFamily == nil {
		http.Error(w, "that proposal is no longer current — reload the page", http.StatusConflict)
		return
	}
	status := s.reconciler.Status()
	// A pass in flight holds the runner's lock for its whole duration, which can
	// outlast this request — say so rather than hanging on to it.
	if status.Running {
		http.Error(w, reconcile.ErrBusy.Error(), http.StatusConflict)
		return
	}
	if found != nil {
		if found.EmailFix != nil && !status.LinkApplyEnabled {
			http.Error(w, "this link edits the UniFi user's email, which needs apply mode", http.StatusForbidden)
			return
		}
		if _, err := s.reconciler.Do(r.Context(), reconcile.LinkAccounts(found.Request())); err != nil {
			if errors.Is(err, reconcile.ErrBusy) {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		s.recordAudit(r, "link.apply", found.Wix.ExternalID, linkCandidateDetail(found))
	} else {
		if _, err := s.reconciler.Do(r.Context(), reconcile.LinkFamily(foundFamily.Request())); err != nil {
			if errors.Is(err, reconcile.ErrBusy) {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		s.recordAudit(r, "link.apply", foundFamily.SponsorID, familyCandidateDetail(foundFamily))
	}
	// Re-render the list, now without the proposal just applied.
	lv, err := s.linksData(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.render(w, r, LinkList(lv))
}

// handleLinkApplyBulk confirms several proposals from one dialog. It applies
// each requested id independently — one stale or rejected selection doesn't
// abort the rest — and reports what happened via linksView.Bulk so the
// re-rendered list can show which selections landed.
func (s *Server) handleLinkApplyBulk(w http.ResponseWriter, r *http.Request) {
	if s.reconciler == nil {
		http.Error(w, readOnlyMessage, http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	seen := make(map[string]bool)
	var ids []string
	for _, id := range r.Form["candidate_id"] {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		http.Error(w, "select at least one proposal", http.StatusBadRequest)
		return
	}
	// Same rationale as the single-apply handler: a pass holds the lock for its
	// whole duration, which can easily outlast this request.
	status := s.reconciler.Status()
	if status.Running {
		http.Error(w, reconcile.ErrBusy.Error(), http.StatusConflict)
		return
	}

	candidates, familyCandidates, err := s.linkCandidates(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	byID := make(map[string]*link.Candidate, len(candidates))
	for i := range candidates {
		byID[candidates[i].ID] = &candidates[i]
	}
	byFamilyID := make(map[string]*link.FamilyCandidate, len(familyCandidates))
	for i := range familyCandidates {
		byFamilyID[familyCandidates[i].ID] = &familyCandidates[i]
	}

	result := &linkBulkResult{Attempted: len(ids)}
	staleCount := 0
	for _, id := range ids {
		if c, ok := byID[id]; ok {
			if c.EmailFix != nil && !status.LinkApplyEnabled {
				result.Failed = append(result.Failed, linkFailure{
					Label: c.Wix.Label, Reason: "edits the UniFi user's email, which needs apply mode",
				})
				continue
			}
			if _, err := s.reconciler.Do(r.Context(), reconcile.LinkAccounts(c.Request())); err != nil {
				result.Failed = append(result.Failed, linkFailure{Label: c.Wix.Label, Reason: err.Error()})
				continue
			}
			result.Applied++
			s.recordAudit(r, "link.apply_bulk", c.Wix.ExternalID, linkCandidateDetail(c))
			continue
		}
		if fc, ok := byFamilyID[id]; ok {
			if _, err := s.reconciler.Do(r.Context(), reconcile.LinkFamily(fc.Request())); err != nil {
				result.Failed = append(result.Failed, linkFailure{Label: fc.SponsorName, Reason: err.Error()})
				continue
			}
			result.Applied++
			s.recordAudit(r, "link.apply_bulk", fc.SponsorID, familyCandidateDetail(fc))
			continue
		}
		staleCount++
	}
	if staleCount > 0 {
		reason := "no longer current — reload the page"
		if staleCount > 1 {
			reason = strconv.Itoa(staleCount) + " selections are " + reason
		}
		result.Failed = append(result.Failed, linkFailure{Reason: reason})
	}

	lv, err := s.linksData(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	lv.Bulk = result
	s.render(w, r, LinkList(lv))
}

// memberProblemEntry is one row under a problem group on the /problems page.
type memberProblemEntry struct {
	ID, Name, Email string
	Status          string // members.status (active/suspended); shown only when the group's ShowStatus is set
	Detail          string // shown only when the group's ShowDetail is set
}

type problemGroup struct {
	Code    string
	Label   string
	Entries []memberProblemEntry
	// ClearConfirm is set only on the stale_unifi_id group when this process
	// can write: the confirm text for its "Clear all" button.
	ClearConfirm string
	// ShowStatus adds an active/suspended column. Set for stale_unifi_id,
	// where it decides what clearing the id does next.
	ShowStatus bool
	// ShowDetail adds a Detail column. Set for the waiver problems, where it
	// says how the waiver matched or which emails were tried.
	ShowDetail bool
}

type unmatchedGroup struct {
	Code    string
	Label   string
	Entries []domain.UnmatchedEntry
	// CanDismiss is true when this process can write and the group's problem
	// code may be dismissed (domain.CanDismissUnmatched).
	CanDismiss bool
}

// problemsView is everything the /problems page renders.
type problemsView struct {
	MemberGroups    []problemGroup
	NoNameEntries   []memberProblemEntry
	UnmatchedGroups []unmatchedGroup
	// Dismissed lists entries an operator dismissed, in unmatchedGroupOrder,
	// with a Restore action when CanWrite.
	Dismissed []domain.UnmatchedEntry
	CanWrite  bool
	Notice    string // see clearNotice
}

// unmatchedGroupLabels fixes the display order and heading text for each
// unmatched-entry problem code (see internal/reconcile/snapshot.go). The
// Google/UniFi orphan codes say "member or sponsor" because an entry that
// matches exactly one existing sponsor's last name is excluded from these
// groups below — it already has a family-match proposal on the Links page,
// so listing it again here as a bare, actionless orphan would be redundant.
var unmatchedGroupOrder = []struct{ code, label string }{
	{"entitled_not_provisioned", "Entitled Wix member, not yet provisioned"},
	{"orphan_active_door", "Active UniFi door user with no matching member or sponsor"},
	{"orphan_inactive_door", "Deactivated UniFi door user with no matching member or sponsor"},
	{"orphan_account", "Google account with no matching member or sponsor"},
	{"orphan_account_suspended", "Suspended Google account with no matching member or sponsor"},
	{"wix_canceled_unlinked", "Canceled Wix subscriber, UniFi/Google account not linked"},
}

func (s *Server) handleProblems(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	members, err := s.store.ListAll(ctx)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	statuses, err := s.store.ListMemberStatus(ctx)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	unmatched, err := s.store.ListUnmatched(ctx)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// Entries already proposed as somebody's family dependent (see /links'
	// family tier) are dropped from the orphan groups below — same store read,
	// just also fed through link.ProposeFamily so this page and the Links page
	// never disagree about who already has a candidate sponsor.
	_, familyCandidates, err := s.linkCandidates(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	sponsored := make(map[string]bool, len(familyCandidates)*2)
	for _, c := range familyCandidates {
		if c.Google != nil {
			sponsored[c.Google.ExternalID] = true
		}
		if c.Unifi != nil {
			sponsored[c.Unifi.ExternalID] = true
		}
	}

	byCode := make(map[string][]memberProblemEntry)
	var codeOrder []string
	var staleUnifi []*domain.Member
	for _, m := range members {
		st, ok := statuses[m.ID]
		if !ok {
			continue
		}
		for _, code := range st.Problems {
			if code == "stale_unifi_id" {
				staleUnifi = append(staleUnifi, m)
			}
			if _, seen := byCode[code]; !seen {
				codeOrder = append(codeOrder, code)
			}
			e := memberProblemEntry{
				ID: m.ID, Name: m.FirstName + " " + m.LastName, Email: displayEmail(m), Status: m.Status,
			}
			if waiverProblemCodes[code] {
				e.Detail = st.WaiverVia
				if st.WaiverID != "" {
					e.Detail += " (waiver " + st.WaiverID + ")"
				}
			}
			byCode[code] = append(byCode[code], e)
		}
	}
	sort.Strings(codeOrder)
	memberGroups := make([]problemGroup, 0, len(codeOrder))
	for _, code := range codeOrder {
		g := problemGroup{Code: code, Label: problemLabelText[code], Entries: byCode[code],
			ShowStatus: code == "stale_unifi_id", ShowDetail: waiverProblemCodes[code]}
		if code == "stale_unifi_id" && s.reconciler != nil {
			g.ClearConfirm = clearAllStaleUnifiConfirm(staleUnifi)
		}
		memberGroups = append(memberGroups, g)
	}

	// Members with no first/last name on file — typically a Wix contact that
	// was never given a name (e.g. link-only members adopted via /links; see
	// reconcile.LinkAccounts), not something a reconcile pass can fix, so it's
	// surfaced as its own section rather than a snapshot problem code.
	var noNameEntries []memberProblemEntry
	for _, m := range members {
		if strings.TrimSpace(m.FirstName+m.LastName) != "" {
			continue
		}
		noNameEntries = append(noNameEntries, memberProblemEntry{ID: m.ID, Name: m.FirstName + " " + m.LastName, Email: displayEmail(m)})
	}

	canWrite := s.reconciler != nil
	unmatchedByCode := make(map[string][]domain.UnmatchedEntry)
	dismissedByCode := make(map[string][]domain.UnmatchedEntry)
	for _, u := range unmatched {
		if u.Dismissed {
			dismissedByCode[u.Problem] = append(dismissedByCode[u.Problem], u)
			continue
		}
		if sponsored[u.ExternalID] {
			continue
		}
		unmatchedByCode[u.Problem] = append(unmatchedByCode[u.Problem], u)
	}
	unmatchedGroups := make([]unmatchedGroup, 0, len(unmatchedGroupOrder))
	var dismissed []domain.UnmatchedEntry
	for _, g := range unmatchedGroupOrder {
		unmatchedGroups = append(unmatchedGroups, unmatchedGroup{
			Code: g.code, Label: g.label, Entries: unmatchedByCode[g.code],
			CanDismiss: canWrite && domain.CanDismissUnmatched(g.code),
		})
		dismissed = append(dismissed, dismissedByCode[g.code]...)
	}

	s.render(w, r, s.ProblemsPage(problemsView{
		MemberGroups: memberGroups, NoNameEntries: noNameEntries,
		UnmatchedGroups: unmatchedGroups, Dismissed: dismissed, CanWrite: canWrite,
		Notice: clearNotice(r),
	}))
}
