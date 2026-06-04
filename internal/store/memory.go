// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"sync"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/google/uuid"
)

// Memory is an in-memory Store for tests. It is safe for concurrent use.
type Memory struct {
	mu   sync.Mutex
	rows map[string]*domain.Member // keyed by ID
}

// NewMemory returns an empty in-memory store.
func NewMemory() *Memory {
	return &Memory{rows: make(map[string]*domain.Member)}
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

func (s *Memory) GetByEmail(_ context.Context, email string) (*domain.Member, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.rows {
		if m.GoogleEmail == email {
			return s.clone(m), nil
		}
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

func (s *Memory) SetStatus(_ context.Context, id, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m, ok := s.rows[id]; ok {
		m.Status = status
		m.UpdatedAt = time.Now().UTC()
	}
	return nil
}

func (s *Memory) MarkWelcomeSent(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m, ok := s.rows[id]; ok {
		m.WelcomeSent = true
		m.UpdatedAt = time.Now().UTC()
	}
	return nil
}

func (s *Memory) ListWelcomePending(_ context.Context) ([]*domain.Member, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*domain.Member
	for _, m := range s.rows {
		if m.Status == domain.StatusMemberActive && !m.WelcomeSent {
			out = append(out, s.clone(m))
		}
	}
	return out, nil
}

func (s *Memory) Close() error { return nil }
