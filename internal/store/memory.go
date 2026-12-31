// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/google/uuid"
)

// Memory is an in-memory Store for tests. It is safe for concurrent use.
type Memory struct {
	mu          sync.Mutex
	rows        map[string]*domain.Member // keyed by ID
	statuses    map[string]domain.MemberStatus
	unmatched   []domain.UnmatchedEntry
	dismissed   map[dismissKey]bool
	runs        []domain.ReconcileRun            // newest last; ID assigned on save
	actions     map[int64][]domain.PlannedAction // keyed by run ID
	nextRunID   int64
	entries     []domain.AuditEntry // newest last; ID assigned on save
	nextEntryID int64
	waivers     domain.WaiverSnapshot
	waiverLinks []domain.WaiverLink
	exemptions  map[string]domain.WaiverExemption
	suggestions []domain.WaiverSuggestion
	prompts     map[string]domain.WaiverPrompt
	pinRejects  []domain.WaiverPINRejection
}

// NewMemory returns an empty in-memory store.
func NewMemory() *Memory {
	return &Memory{
		rows:      make(map[string]*domain.Member),
		statuses:  make(map[string]domain.MemberStatus),
		actions:   make(map[int64][]domain.PlannedAction),
		dismissed: make(map[dismissKey]bool),
	}
}

// dismissKey identifies a dismissed unmatched entry, matching the SQLite
// dismissed_entries primary key.
type dismissKey struct{ source, externalID, problem string }

func keyOf(u domain.UnmatchedEntry) dismissKey {
	return dismissKey{u.Source, u.ExternalID, u.Problem}
}

func (s *Memory) clone(m *domain.Member) *domain.Member {
	c := *m
	return &c
}

func (s *Memory) GetByWixID(_ context.Context, wixID string) (*domain.Member, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.rows {
		if m.WixMemberID != "" && m.WixMemberID == wixID {
			return s.clone(m), nil
		}
	}
	return nil, ErrNotFound
}

func (s *Memory) GetByID(_ context.Context, id string) (*domain.Member, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m, ok := s.rows[id]; ok {
		return s.clone(m), nil
	}
	return nil, ErrNotFound
}

func (s *Memory) Upsert(_ context.Context, m *domain.Member) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	if m.ID == "" {
		m.ID = uuid.NewString()
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = now
	}
	m.UpdatedAt = now
	s.rows[m.ID] = s.clone(m)
	return nil
}

func (s *Memory) Delete(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.rows, id)
	return nil
}

func (s *Memory) ListManagedActive(_ context.Context, managedBy string) ([]*domain.Member, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*domain.Member
	for _, m := range s.rows {
		if m.ManagedBy == managedBy && m.Status == domain.StatusMemberActive {
			out = append(out, s.clone(m))
		}
	}
	return out, nil
}

func (s *Memory) ListByManagedBy(_ context.Context, managedBy string) ([]*domain.Member, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*domain.Member
	for _, m := range s.rows {
		if m.ManagedBy == managedBy {
			out = append(out, s.clone(m))
		}
	}
	return out, nil
}

func (s *Memory) SetStatus(_ context.Context, id, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m, ok := s.rows[id]; ok {
		m.Status = status
		m.UpdatedAt = time.Now().UTC()
	}
	return nil
}

func (s *Memory) ClearStaleUnifiID(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.rows[id]
	if !ok {
		return ErrNotFound
	}
	m.UnifiUserID = ""
	m.UpdatedAt = time.Now().UTC()
	if st, ok := s.statuses[id]; ok {
		var kept []string
		for _, p := range st.Problems {
			if p != "stale_unifi_id" {
				kept = append(kept, p)
			}
		}
		st.Problems = kept
		s.statuses[id] = st
	}
	return nil
}

func (s *Memory) ListAll(_ context.Context) ([]*domain.Member, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*domain.Member
	for _, m := range s.rows {
		out = append(out, s.clone(m))
	}
	return out, nil
}

func (s *Memory) SaveSnapshot(_ context.Context, statuses []domain.MemberStatus, unmatched []domain.UnmatchedEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.statuses = make(map[string]domain.MemberStatus, len(statuses))
	for _, st := range statuses {
		s.statuses[st.MemberID] = st
	}
	s.unmatched = append([]domain.UnmatchedEntry(nil), unmatched...)
	current := make(map[dismissKey]bool, len(s.unmatched))
	for i := range s.unmatched {
		s.unmatched[i].Dismissed = false // derived on read, matching SQLite
		current[keyOf(s.unmatched[i])] = true
	}
	for k := range s.dismissed {
		if !current[k] {
			delete(s.dismissed, k)
		}
	}
	return nil
}

func (s *Memory) ListMemberStatus(_ context.Context) (map[string]domain.MemberStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]domain.MemberStatus, len(s.statuses))
	for k, v := range s.statuses {
		out[k] = v
	}
	return out, nil
}

func (s *Memory) ListUnmatched(_ context.Context) ([]domain.UnmatchedEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]domain.UnmatchedEntry(nil), s.unmatched...)
	for i := range out {
		out[i].Dismissed = s.dismissed[keyOf(out[i])]
	}
	return out, nil
}

func (s *Memory) DismissUnmatched(_ context.Context, source, externalID, problem string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dismissed[dismissKey{source, externalID, problem}] = true
	return nil
}

func (s *Memory) RestoreUnmatched(_ context.Context, source, externalID, problem string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.dismissed, dismissKey{source, externalID, problem})
	return nil
}

func (s *Memory) SaveReconcileRun(_ context.Context, run domain.ReconcileRun, actions []domain.PlannedAction) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextRunID++
	run.ID = s.nextRunID
	s.runs = append(s.runs, run)
	if len(actions) > 0 {
		saved := append([]domain.PlannedAction(nil), actions...)
		for i := range saved {
			saved[i].Done = saved[i].Outcome == domain.OutcomeApplied // derived on load, matching SQLite
		}
		s.actions[run.ID] = saved
	}
	return nil
}

func (s *Memory) ListReconcileRuns(_ context.Context, limit int) ([]domain.ReconcileRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.ReconcileRun, 0, limit)
	for i := len(s.runs) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, s.runs[i])
	}
	return out, nil
}

func (s *Memory) ListPlanActions(_ context.Context, runID int64) ([]domain.PlannedAction, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]domain.PlannedAction(nil), s.actions[runID]...), nil
}

func (s *Memory) RecordAuditEntry(_ context.Context, entry domain.AuditEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextEntryID++
	entry.ID = s.nextEntryID
	if entry.At.IsZero() {
		entry.At = time.Now()
	}
	s.entries = append(s.entries, entry)
	return nil
}

func (s *Memory) ListAuditEntries(_ context.Context, limit int) ([]domain.AuditEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.AuditEntry, 0, limit)
	for i := len(s.entries) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, s.entries[i])
	}
	return out, nil
}

func (s *Memory) ListAuditEntriesForTargets(_ context.Context, targetIDs []string, limit int) ([]domain.AuditEntry, error) {
	want := make(map[string]bool, len(targetIDs))
	for _, id := range targetIDs {
		if id != "" {
			want[id] = true
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.AuditEntry
	for i := len(s.entries) - 1; i >= 0 && len(out) < limit; i-- {
		if want[s.entries[i].TargetID] {
			out = append(out, s.entries[i])
		}
	}
	return out, nil
}

func (s *Memory) SaveWaivers(_ context.Context, snap domain.WaiverSnapshot) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.waivers = copyWaivers(snap)
	return nil
}

func (s *Memory) LoadWaivers(context.Context) (domain.WaiverSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return copyWaivers(s.waivers), nil
}

func copyWaivers(snap domain.WaiverSnapshot) domain.WaiverSnapshot {
	out := domain.WaiverSnapshot{PulledAt: snap.PulledAt}
	for _, w := range snap.Waivers {
		w.Minors = append([]domain.WaiverMinor(nil), w.Minors...)
		out.Waivers = append(out.Waivers, w)
	}
	return out
}

func (s *Memory) ListWaiverLinks(context.Context) ([]domain.WaiverLink, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]domain.WaiverLink(nil), s.waiverLinks...), nil
}

func (s *Memory) LinkWaiver(_ context.Context, l domain.WaiverLink) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, have := range s.waiverLinks {
		if have.MemberID == l.MemberID && have.WaiverID == l.WaiverID {
			s.waiverLinks[i] = l
			return nil
		}
	}
	s.waiverLinks = append(s.waiverLinks, l)
	return nil
}

func (s *Memory) UnlinkWaiver(_ context.Context, memberID, waiverID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.waiverLinks[:0]
	for _, l := range s.waiverLinks {
		if l.MemberID != memberID || l.WaiverID != waiverID {
			out = append(out, l)
		}
	}
	s.waiverLinks = out
	return nil
}

func (s *Memory) ListWaiverExemptions(context.Context) ([]domain.WaiverExemption, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.WaiverExemption, 0, len(s.exemptions))
	for _, e := range s.exemptions {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].MemberID < out[j].MemberID })
	return out, nil
}

func (s *Memory) ExemptFromWaiver(_ context.Context, e domain.WaiverExemption) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.exemptions == nil {
		s.exemptions = map[string]domain.WaiverExemption{}
	}
	s.exemptions[e.MemberID] = e
	return nil
}

func (s *Memory) RemoveWaiverExemption(_ context.Context, memberID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.exemptions, memberID)
	return nil
}

func (s *Memory) ListWaiverPINRejections(context.Context) ([]domain.WaiverPINRejection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]domain.WaiverPINRejection(nil), s.pinRejects...), nil
}

func (s *Memory) RecordWaiverPINRejection(_ context.Context, r domain.WaiverPINRejection) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, have := range s.pinRejects {
		if have.MemberID == r.MemberID && have.WaiverID == r.WaiverID {
			s.pinRejects[i] = r
			return nil
		}
	}
	s.pinRejects = append(s.pinRejects, r)
	return nil
}

func (s *Memory) SaveWaiverSuggestions(_ context.Context, ss []domain.WaiverSuggestion) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.suggestions = append([]domain.WaiverSuggestion(nil), ss...)
	return nil
}

func (s *Memory) ListWaiverSuggestions(context.Context) ([]domain.WaiverSuggestion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]domain.WaiverSuggestion(nil), s.suggestions...), nil
}

func (s *Memory) ListWaiverPrompts(context.Context) (map[string]domain.WaiverPrompt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]domain.WaiverPrompt, len(s.prompts))
	for k, v := range s.prompts {
		out[k] = v
	}
	return out, nil
}

func (s *Memory) UpsertWaiverPrompt(_ context.Context, p domain.WaiverPrompt) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.prompts == nil {
		s.prompts = make(map[string]domain.WaiverPrompt)
	}
	if prev, ok := s.prompts[p.WaiverID]; ok {
		if p.CreatedAt.IsZero() {
			p.CreatedAt = prev.CreatedAt
		}
		if p.DiscordChannelID == "" {
			p.DiscordChannelID = prev.DiscordChannelID
		}
		if p.DiscordMessageID == "" {
			p.DiscordMessageID = prev.DiscordMessageID
		}
		if p.SuggestedMemberID == "" {
			p.SuggestedMemberID = prev.SuggestedMemberID
		}
		if p.MatchKind == "" {
			p.MatchKind = prev.MatchKind
		}
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	s.prompts[p.WaiverID] = p
	return nil
}

func (s *Memory) Close() error { return nil }
