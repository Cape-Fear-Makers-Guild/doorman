// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/cfmakers/doorman/internal/domain"
)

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
	views := make([]memberView, 0, len(members))
	for _, m := range members {
		st, ok := statuses[m.ID]
		views = append(views, memberView{Member: m, Status: st, HasStatus: ok})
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
func (s *Server) overviewData(r *http.Request) (lastRun *domain.ReconcileRun, runs []domain.ReconcileRun, problemCount, unmatchedCount int, err error) {
	ctx := r.Context()
	runs, err = s.store.ListReconcileRuns(ctx, 20)
	if err != nil {
		return nil, nil, 0, 0, err
	}
	statuses, err := s.store.ListMemberStatus(ctx)
	if err != nil {
		return nil, nil, 0, 0, err
	}
	unmatched, err := s.store.ListUnmatched(ctx)
	if err != nil {
		return nil, nil, 0, 0, err
	}

	for _, st := range statuses {
		problemCount += len(st.Problems)
	}
	if len(runs) > 0 {
		lastRun = &runs[0]
	}
	return lastRun, runs, problemCount, len(unmatched), nil
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	lastRun, runs, problemCount, unmatchedCount, err := s.overviewData(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.render(w, r, OverviewPage(lastRun, runs, problemCount, unmatchedCount))
}

// handleStyleGuide serves the living style guide — a static page rendering every
// design token and shared component with the real stylesheet. It touches no
// store, so it works even before any reconcile pass has run.
func (s *Server) handleStyleGuide(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, StyleGuidePage())
}

// handleOverviewPanel serves the fragment the overview page polls every 30s
// (see OverviewPanel's hx-trigger) to refresh the tiles and recent-run table
// in place.
func (s *Server) handleOverviewPanel(w http.ResponseWriter, r *http.Request) {
	lastRun, runs, problemCount, unmatchedCount, err := s.overviewData(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.render(w, r, OverviewPanel(lastRun, runs, problemCount, unmatchedCount))
}

func (s *Server) handleMembers(w http.ResponseWriter, r *http.Request) {
	views, err := s.memberViews(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.render(w, r, MembersPage(views))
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
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	if q != "" {
		filtered := views[:0:0]
		for _, v := range views {
			haystack := strings.ToLower(v.Member.FirstName + " " + v.Member.LastName + " " + v.Member.GoogleEmail + " " + v.Status.WixPlanName)
			if strings.Contains(haystack, q) {
				filtered = append(filtered, v)
			}
		}
		views = filtered
	}
	s.render(w, r, MemberRows(views, "no members match"))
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
			s.render(w, r, MemberPage(v))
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
	pv := planView{
		Recent:    runs,
		HasRunner: s.reconciler != nil,
		Running:   s.reconciler != nil && s.reconciler.Running(),
	}
	if len(runs) > 0 {
		pv.LatestRun = &runs[0]
		actions, err := s.store.ListPlanActions(ctx, runs[0].ID)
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
	s.render(w, r, PlanPage(pv))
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
			s.render(w, r, PlanDetailPage(runs[i], actions))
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
	s.triggerAndRenderPanel(w, r, false)
}

func (s *Server) handlePlanReconcile(w http.ResponseWriter, r *http.Request) {
	s.triggerAndRenderPanel(w, r, true)
}

func (s *Server) triggerAndRenderPanel(w http.ResponseWriter, r *http.Request, apply bool) {
	if s.reconciler == nil {
		http.Error(w, "no reconcile credentials configured", http.StatusForbidden)
		return
	}
	s.reconciler.Trigger(apply)
	s.handlePlanPanel(w, r)
}

// memberProblemEntry is one row under a problem group on the /problems page.
type memberProblemEntry struct {
	ID, Name, Email string
}

type problemGroup struct {
	Label   string
	Entries []memberProblemEntry
}

type unmatchedGroup struct {
	Label   string
	Entries []domain.UnmatchedEntry
}

// unmatchedGroupLabels fixes the display order and heading text for each
// unmatched-entry problem code (see internal/reconcile/snapshot.go).
var unmatchedGroupOrder = []struct{ code, label string }{
	{"entitled_not_provisioned", "Entitled Wix member, not yet provisioned"},
	{"orphan_active_door", "Active UniFi door user with no matching member"},
	{"orphan_account", "Google account with no matching member"},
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

	byCode := make(map[string][]memberProblemEntry)
	var codeOrder []string
	for _, m := range members {
		st, ok := statuses[m.ID]
		if !ok {
			continue
		}
		for _, code := range st.Problems {
			if _, seen := byCode[code]; !seen {
				codeOrder = append(codeOrder, code)
			}
			byCode[code] = append(byCode[code], memberProblemEntry{
				ID: m.ID, Name: m.FirstName + " " + m.LastName, Email: m.GoogleEmail,
			})
		}
	}
	sort.Strings(codeOrder)
	memberGroups := make([]problemGroup, 0, len(codeOrder))
	for _, code := range codeOrder {
		memberGroups = append(memberGroups, problemGroup{Label: problemLabelText[code], Entries: byCode[code]})
	}

	unmatchedByCode := make(map[string][]domain.UnmatchedEntry)
	for _, u := range unmatched {
		unmatchedByCode[u.Problem] = append(unmatchedByCode[u.Problem], u)
	}
	unmatchedGroups := make([]unmatchedGroup, 0, len(unmatchedGroupOrder))
	for _, g := range unmatchedGroupOrder {
		unmatchedGroups = append(unmatchedGroups, unmatchedGroup{Label: g.label, Entries: unmatchedByCode[g.code]})
	}

	s.render(w, r, ProblemsPage(memberGroups, unmatchedGroups))
}
