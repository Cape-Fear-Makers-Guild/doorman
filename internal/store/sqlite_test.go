// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/cfmakers/doorman/internal/domain"
)

func newTestStore(t *testing.T) *SQLite {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	s, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestSQLite_UpsertAndGet(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	m := &domain.Member{
		WixMemberID: "wix-1", GoogleEmail: "jsmith@cfmakers.com", GoogleUserID: "gid-1",
		FirstName: "Jane", LastName: "Smith", PersonalEmail: "jane@personal.com",
		PlanName: "Maker", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive,
	}
	if err := s.Upsert(ctx, m); err != nil {
		t.Fatal(err)
	}
	if m.ID == "" {
		t.Fatal("Upsert should assign an ID")
	}

	got, err := s.GetByWixID(ctx, "wix-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.GoogleEmail != "jsmith@cfmakers.com" || got.PlanName != "Maker" {
		t.Errorf("round-trip mismatch: %+v", got)
	}

	byEmail, err := s.GetByEmail(ctx, "jsmith@cfmakers.com")
	if err != nil || byEmail.ID != m.ID {
		t.Errorf("GetByEmail mismatch: %+v err=%v", byEmail, err)
	}

	// update path: set unifi id via Upsert with same ID
	got.UnifiUserID = "uid-1"
	if err := s.Upsert(ctx, got); err != nil {
		t.Fatal(err)
	}
	again, _ := s.GetByWixID(ctx, "wix-1")
	if again.UnifiUserID != "uid-1" {
		t.Errorf("update did not persist unifi id: %+v", again)
	}
}

func TestSQLite_NotFound(t *testing.T) {
	s := newTestStore(t)
	_, err := s.GetByWixID(context.Background(), "nope")
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("got %v, want ErrNotFound", err)
	}
}

func TestSQLite_ListManagedActiveExcludesManualAndSuspended(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	s.Upsert(ctx, &domain.Member{WixMemberID: "w1", GoogleEmail: "a@x", FirstName: "A", LastName: "A",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive})
	s.Upsert(ctx, &domain.Member{WixMemberID: "w2", GoogleEmail: "b@x", FirstName: "B", LastName: "B",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberSuspended})
	s.Upsert(ctx, &domain.Member{GoogleEmail: "c@x", FirstName: "C", LastName: "C",
		ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive})

	active, err := s.ListManagedActive(ctx, domain.ManagedByWix)
	if err != nil {
		t.Fatal(err)
	}
	if len(active) != 1 || active[0].GoogleEmail != "a@x" {
		t.Errorf("ListManagedActive(wix) = %+v, want only the active wix member", active)
	}
}

func TestSQLite_WelcomePendingAndMark(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	m := &domain.Member{WixMemberID: "w1", GoogleEmail: "a@x", GoogleUserID: "gid-1",
		FirstName: "A", LastName: "A", PersonalEmail: "a@personal",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive, WelcomeSent: false}
	s.Upsert(ctx, m)

	pending, _ := s.ListWelcomePending(ctx)
	if len(pending) != 1 {
		t.Fatalf("pending = %d, want 1", len(pending))
	}
	if err := s.MarkWelcomeSent(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	pending, _ = s.ListWelcomePending(ctx)
	if len(pending) != 0 {
		t.Errorf("pending after mark = %d, want 0", len(pending))
	}
}

// A manual member provisioned with --no-google (no google_user_id) or with no
// personal email on file can never complete a welcome retry, so it must not be
// returned as pending — otherwise reconcile retries it forever (issue #24).
func TestSQLite_WelcomePendingExcludesUnwelcomeable(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	// no google account: SetPassword would 404 forever
	s.Upsert(ctx, &domain.Member{GoogleEmail: "nog@x", FirstName: "N", LastName: "G",
		PersonalEmail: "ng@personal", ManagedBy: domain.ManagedByManual,
		Status: domain.StatusMemberActive})
	// no personal email: SendWelcome would error forever
	s.Upsert(ctx, &domain.Member{GoogleEmail: "nop@x", GoogleUserID: "gid-2",
		FirstName: "N", LastName: "P", ManagedBy: domain.ManagedByManual,
		Status: domain.StatusMemberActive})
	// fully provisioned: the one row that should be pending
	s.Upsert(ctx, &domain.Member{GoogleEmail: "ok@x", GoogleUserID: "gid-3",
		FirstName: "O", LastName: "K", PersonalEmail: "ok@personal",
		ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive})

	pending, err := s.ListWelcomePending(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].GoogleEmail != "ok@x" {
		t.Errorf("pending = %+v, want only the fully-provisioned member", pending)
	}
}

func TestSQLite_MigrationsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	s1, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	s1.Close()
	// re-open: migrations must not re-run / error
	s2, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	s2.Close()
}
