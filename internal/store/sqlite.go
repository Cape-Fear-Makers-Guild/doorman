// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/cfmakers/doorman/internal/domain"
	"github.com/google/uuid"
	_ "modernc.org/sqlite" // pure-Go driver, no cgo
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// SQLite is the production Store, backed by a pure-Go SQLite database.
type SQLite struct {
	db *sql.DB
}

// OpenSQLite opens (creating if needed) the database at path and applies any
// pending migrations.
func OpenSQLite(path string) (*SQLite, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", path, err)
	}
	// Single-instance service; one connection avoids SQLITE_BUSY entirely.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON;"); err != nil {
		db.Close()
		return nil, fmt.Errorf("set pragmas: %w", err)
	}
	s := &SQLite{db: db}
	if err := s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// migrate applies embedded .sql files in lexical order, tracking applied versions
// in a schema_migrations table.
func (s *SQLite) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx,
		`CREATE TABLE IF NOT EXISTS schema_migrations (version TEXT PRIMARY KEY, applied_at TEXT NOT NULL)`,
	); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	entries, err := migrationFS.ReadDir("migrations")
	if err != nil {
		return fmt.Errorf("read migrations: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)

	for _, name := range names {
		var exists int
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(1) FROM schema_migrations WHERE version = ?`, name,
		).Scan(&exists); err != nil {
			return fmt.Errorf("check migration %s: %w", name, err)
		}
		if exists > 0 {
			continue
		}
		sqlBytes, err := migrationFS.ReadFile("migrations/" + name)
		if err != nil {
			return fmt.Errorf("read migration %s: %w", name, err)
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, string(sqlBytes)); err != nil {
			tx.Rollback()
			return fmt.Errorf("apply migration %s: %w", name, err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
			name, time.Now().UTC().Format(time.RFC3339),
		); err != nil {
			tx.Rollback()
			return fmt.Errorf("record migration %s: %w", name, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %s: %w", name, err)
		}
	}
	return nil
}

func (s *SQLite) Close() error { return s.db.Close() }

const memberColumns = `id, wix_member_id, google_email, google_user_id, unifi_user_id,
	first_name, last_name, personal_email, plan_name, managed_by, status, welcome_sent,
	created_at, updated_at`

func (s *SQLite) GetByWixID(ctx context.Context, wixID string) (*domain.Member, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+memberColumns+` FROM members WHERE wix_member_id = ?`, wixID)
	return scanMember(row)
}

func (s *SQLite) GetByEmail(ctx context.Context, email string) (*domain.Member, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+memberColumns+` FROM members WHERE google_email = ?`, email)
	return scanMember(row)
}

func (s *SQLite) Upsert(ctx context.Context, m *domain.Member) error {
	now := time.Now().UTC()
	if m.ID == "" {
		m.ID = uuid.NewString()
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = now
	}
	m.UpdatedAt = now

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO members (`+memberColumns+`)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
			wix_member_id  = excluded.wix_member_id,
			google_email   = excluded.google_email,
			google_user_id = excluded.google_user_id,
			unifi_user_id  = excluded.unifi_user_id,
			first_name     = excluded.first_name,
			last_name      = excluded.last_name,
			personal_email = excluded.personal_email,
			plan_name      = excluded.plan_name,
			managed_by     = excluded.managed_by,
			status         = excluded.status,
			welcome_sent   = excluded.welcome_sent,
			updated_at     = excluded.updated_at
	`,
		m.ID, nullable(m.WixMemberID), m.GoogleEmail, m.GoogleUserID, m.UnifiUserID,
		m.FirstName, m.LastName, m.PersonalEmail, m.PlanName, m.ManagedBy, m.Status,
		boolToInt(m.WelcomeSent), m.CreatedAt.Format(time.RFC3339), m.UpdatedAt.Format(time.RFC3339),
	)
	if err != nil {
		return fmt.Errorf("upsert member %s: %w", m.ID, err)
	}
	return nil
}

func (s *SQLite) ListManagedActive(ctx context.Context, managedBy string) ([]*domain.Member, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+memberColumns+` FROM members WHERE managed_by = ? AND status = ?`,
		managedBy, domain.StatusMemberActive)
	if err != nil {
		return nil, err
	}
	return scanMembers(rows)
}

func (s *SQLite) SetStatus(ctx context.Context, id, status string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE members SET status = ?, updated_at = ? WHERE id = ?`,
		status, time.Now().UTC().Format(time.RFC3339), id)
	return err
}

func (s *SQLite) MarkWelcomeSent(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE members SET welcome_sent = 1, updated_at = ? WHERE id = ?`,
		time.Now().UTC().Format(time.RFC3339), id)
	return err
}

func (s *SQLite) ListWelcomePending(ctx context.Context) ([]*domain.Member, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+memberColumns+` FROM members WHERE status = ? AND welcome_sent = 0`,
		domain.StatusMemberActive)
	if err != nil {
		return nil, err
	}
	return scanMembers(rows)
}

// --- scanning helpers ---

type scanner interface{ Scan(dest ...any) error }

func scanMember(row scanner) (*domain.Member, error) {
	var (
		m                                      domain.Member
		wixID, googleUserID, unifiID, personal sql.NullString
		planName                               sql.NullString
		welcomeSent                            int
		createdAt, updatedAt                   string
	)
	err := row.Scan(&m.ID, &wixID, &m.GoogleEmail, &googleUserID, &unifiID,
		&m.FirstName, &m.LastName, &personal, &planName, &m.ManagedBy, &m.Status,
		&welcomeSent, &createdAt, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	m.WixMemberID = wixID.String
	m.GoogleUserID = googleUserID.String
	m.UnifiUserID = unifiID.String
	m.PersonalEmail = personal.String
	m.PlanName = planName.String
	m.WelcomeSent = welcomeSent != 0
	m.CreatedAt, _ = time.Parse(time.RFC3339, createdAt)
	m.UpdatedAt, _ = time.Parse(time.RFC3339, updatedAt)
	return &m, nil
}

func scanMembers(rows *sql.Rows) ([]*domain.Member, error) {
	defer rows.Close()
	var out []*domain.Member
	for rows.Next() {
		m, err := scanMember(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
