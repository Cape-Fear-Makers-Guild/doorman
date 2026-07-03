// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"sort"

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

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	runs, err := s.store.ListReconcileRuns(ctx, 20)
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

	problemCount := 0
	for _, st := range statuses {
		problemCount += len(st.Problems)
	}

	var lastRun *domain.ReconcileRun
	if len(runs) > 0 {
		lastRun = &runs[0]
	}

	s.render(w, "overview.html", struct {
		LastRun        *domain.ReconcileRun
		Runs           []domain.ReconcileRun
		ProblemCount   int
		UnmatchedCount int
	}{lastRun, runs, problemCount, len(unmatched)})
}

func (s *Server) handleMembers(w http.ResponseWriter, r *http.Request) {
	views, err := s.memberViews(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.render(w, "members.html", struct{ Members []memberView }{views})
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
			s.render(w, "member.html", v)
			return
		}
	}
	http.NotFound(w, r)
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

	s.render(w, "problems.html", struct {
		MemberGroups    []problemGroup
		UnmatchedGroups []unmatchedGroup
	}{memberGroups, unmatchedGroups})
}
