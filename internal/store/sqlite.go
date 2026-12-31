// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"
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
	// Pragmas go in the DSN so the driver applies them to every connection it
	// opens, not just the first. busy_timeout matters because other processes
	// open this file too (deploy/sqlite-shell.sh, the backup sidecar): when one
	// of them holds the write lock, a write here waits up to 5s for it instead
	// of failing at once with SQLITE_BUSY. temp_store(MEMORY) keeps transient
	// B-trees (sorts, ALTER TABLE ... DROP COLUMN) off disk so SQLite works on
	// read-only container filesystems without hitting SQLITE_IOERR_GETTEMPPATH.
	dsn := path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=temp_store(MEMORY)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", path, err)
	}
	// One connection serializes this process's own access to the database.
	// Contention with other processes is handled by busy_timeout above.
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("open sqlite %q: %w", path, err)
	}
	s := &SQLite{db: db}
	if err := s.migrate(context.Background(), migrationFS); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// migrate applies the .sql files under migrations/ in fsys in lexical order,
// tracking applied versions in a schema_migrations table.
//
// Every migration runs with foreign keys OFF, then must pass
// PRAGMA foreign_key_check before it commits. This is SQLite's documented
// procedure for schema changes: with foreign keys on, rebuilding a table
// (CREATE new, copy, DROP old, RENAME) fires ON DELETE CASCADE on the DROP
// and silently empties every child table -- and members has several, some of
// them (waivers, waiver PINs) not regenerable by a sync pass. The pragma has
// to be set here, outside the transaction: SQLite ignores
// PRAGMA foreign_keys inside one, so a migration file can't do it itself.
func (s *SQLite) migrate(ctx context.Context, fsys fs.FS) (err error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("migrate: get connection: %w", err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return fmt.Errorf("migrate: disable foreign keys: %w", err)
	}
	defer func() {
		if _, onErr := conn.ExecContext(ctx, `PRAGMA foreign_keys = ON`); onErr != nil && err == nil {
			err = fmt.Errorf("migrate: re-enable foreign keys: %w", onErr)
			return
		}
		var on int
		if qErr := conn.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&on); err == nil && (qErr != nil || on != 1) {
			err = fmt.Errorf("migrate: foreign keys not re-enabled (foreign_keys=%d, err=%v)", on, qErr)
		}
	}()

	if _, err := conn.ExecContext(ctx,
		`CREATE TABLE IF NOT EXISTS schema_migrations (version TEXT PRIMARY KEY, applied_at TEXT NOT NULL)`,
	); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	entries, err := fs.ReadDir(fsys, "migrations")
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
		if err := conn.QueryRowContext(ctx,
			`SELECT COUNT(1) FROM schema_migrations WHERE version = ?`, name,
		).Scan(&exists); err != nil {
			return fmt.Errorf("check migration %s: %w", name, err)
		}
		if exists > 0 {
			continue
		}
		sqlBytes, err := fs.ReadFile(fsys, "migrations/"+name)
		if err != nil {
			return fmt.Errorf("read migration %s: %w", name, err)
		}
		if err := applyMigration(ctx, conn, name, string(sqlBytes)); err != nil {
			return err
		}
	}
	return nil
}

// applyMigration runs one migration in its own transaction, refusing to
// commit if it left any foreign key dangling.
func applyMigration(ctx context.Context, conn *sql.Conn, name, body string) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, body); err != nil {
		return fmt.Errorf("apply migration %s: %w", name, err)
	}
	if err := checkForeignKeys(ctx, tx); err != nil {
		return fmt.Errorf("apply migration %s: %w", name, err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
		name, time.Now().UTC().Format(time.RFC3339),
	); err != nil {
		return fmt.Errorf("record migration %s: %w", name, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration %s: %w", name, err)
	}
	return nil
}

// checkForeignKeys runs PRAGMA foreign_key_check and returns an error naming
// the first violation (and how many there are) if it finds any.
func checkForeignKeys(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return fmt.Errorf("foreign_key_check: %w", err)
	}
	defer rows.Close()
	var (
		n             int
		table, parent string
		rowid         sql.NullInt64
	)
	for rows.Next() {
		var t, p string
		var r sql.NullInt64
		var fkid int
		if err := rows.Scan(&t, &r, &p, &fkid); err != nil {
			return fmt.Errorf("foreign_key_check: %w", err)
		}
		if n == 0 {
			table, rowid, parent = t, r, p
		}
		n++
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("foreign_key_check: %w", err)
	}
	if n > 0 {
		return fmt.Errorf("foreign_key_check: %d violation(s), first: %s rowid %v references missing %s row",
			n, table, rowid.Int64, parent)
	}
	return nil
}

func (s *SQLite) Close() error { return s.db.Close() }

const memberColumns = `id, wix_member_id, unifi_user_id,
	first_name, last_name, personal_email, plan_name, managed_by, sponsor_id, status,
	created_at, updated_at`

func (s *SQLite) GetByWixID(ctx context.Context, wixID string) (*domain.Member, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+memberColumns+` FROM members WHERE wix_member_id = ?`, wixID)
	return scanMember(row)
}

func (s *SQLite) GetByID(ctx context.Context, id string) (*domain.Member, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+memberColumns+` FROM members WHERE id = ?`, id)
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
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
			wix_member_id  = excluded.wix_member_id,
			unifi_user_id  = excluded.unifi_user_id,
			first_name     = excluded.first_name,
			last_name      = excluded.last_name,
			personal_email = excluded.personal_email,
			plan_name      = excluded.plan_name,
			managed_by     = excluded.managed_by,
			sponsor_id     = excluded.sponsor_id,
			status         = excluded.status,
			updated_at     = excluded.updated_at
	`,
		m.ID, nullable(m.WixMemberID), m.UnifiUserID,
		m.FirstName, m.LastName, m.PersonalEmail, m.PlanName, m.ManagedBy, m.SponsorID, m.Status,
		m.CreatedAt.Format(time.RFC3339), m.UpdatedAt.Format(time.RFC3339),
	)
	if err != nil {
		return fmt.Errorf("upsert member %s: %w", m.ID, err)
	}
	return nil
}

func (s *SQLite) Delete(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM members WHERE id = ?`, id)
	return err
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

func (s *SQLite) ListByManagedBy(ctx context.Context, managedBy string) ([]*domain.Member, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+memberColumns+` FROM members WHERE managed_by = ?`, managedBy)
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

func (s *SQLite) ClearStaleUnifiID(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`UPDATE members SET unifi_user_id = '', updated_at = ? WHERE id = ?`,
		time.Now().UTC().Format(time.RFC3339), id)
	if err != nil {
		return fmt.Errorf("clear unifi_user_id for %s: %w", id, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	var problems string
	err = tx.QueryRowContext(ctx, `SELECT problems FROM member_status WHERE member_id = ?`, id).Scan(&problems)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// No snapshot row yet; nothing cached to correct.
	case err != nil:
		return fmt.Errorf("read cached problems for %s: %w", id, err)
	default:
		if _, err := tx.ExecContext(ctx, `UPDATE member_status SET problems = ? WHERE member_id = ?`,
			strings.Join(withoutProblem(problems, "stale_unifi_id"), ","), id); err != nil {
			return fmt.Errorf("update cached problems for %s: %w", id, err)
		}
	}
	return tx.Commit()
}

// withoutProblem splits a comma-joined problems column and drops code.
func withoutProblem(problems, code string) []string {
	var out []string
	for _, p := range strings.Split(problems, ",") {
		if p != "" && p != code {
			out = append(out, p)
		}
	}
	return out
}

// BackupTo writes a consistent copy of the whole database to path, which must
// not exist yet, readable only by the owner. It uses VACUUM INTO rather than a
// file copy: in WAL mode committed pages can still sit in the -wal file.
func (s *SQLite) BackupTo(ctx context.Context, path string) error {
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("backup %s: already exists", path)
	}
	if _, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, path); err != nil {
		return fmt.Errorf("backup to %s: %w", path, err)
	}
	return os.Chmod(path, 0o600)
}

func (s *SQLite) ListAll(ctx context.Context) ([]*domain.Member, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+memberColumns+` FROM members`)
	if err != nil {
		return nil, err
	}
	return scanMembers(rows)
}

// --- dashboard snapshot cache ---

func (s *SQLite) SaveSnapshot(ctx context.Context, statuses []domain.MemberStatus, unmatched []domain.UnmatchedEntry) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `DELETE FROM member_status`); err != nil {
		return fmt.Errorf("clear member_status: %w", err)
	}
	for _, st := range statuses {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO member_status (member_id, wix_order_status, wix_subscription_id, wix_plan_name, wix_end_date,
				wix_entitled, unifi_exists, unifi_status,
				unifi_has_pin, unifi_has_nfc, unifi_has_touchpass, unifi_has_policy, unifi_role, problems, snapshot_at,
				waiver_state, waiver_id, waiver_signed_at, waiver_via)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		`,
			st.MemberID, st.WixOrderStatus, st.WixSubscriptionID, st.WixPlanName, nullableTime(st.WixEndDate),
			boolToInt(st.WixEntitled),
			boolToInt(st.UnifiExists), st.UnifiStatus,
			boolToInt(st.UnifiHasPIN), boolToInt(st.UnifiHasNFC), boolToInt(st.UnifiHasTouchPass), boolToInt(st.UnifiHasPolicy),
			st.UnifiRole, strings.Join(st.Problems, ","), st.SnapshotAt.UTC().Format(time.RFC3339),
			st.WaiverState, st.WaiverID, nullableTime(st.WaiverSignedAt), st.WaiverVia,
		); err != nil {
			return fmt.Errorf("insert member_status %s: %w", st.MemberID, err)
		}
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM unmatched_entries`); err != nil {
		return fmt.Errorf("clear unmatched_entries: %w", err)
	}
	for _, u := range unmatched {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO unmatched_entries (source, problem, label, email, detail,
				external_id, first_name, last_name, snapshot_at)
			VALUES (?,?,?,?,?,?,?,?,?)
		`, u.Source, u.Problem, u.Label, u.Email, u.Detail,
			u.ExternalID, u.FirstName, u.LastName, u.SnapshotAt.UTC().Format(time.RFC3339)); err != nil {
			return fmt.Errorf("insert unmatched_entry: %w", err)
		}
	}

	// Drop dismissals whose entry is gone or now has a different problem
	// (e.g. a canceled subscriber re-subscribed). Done in this transaction so
	// a pass that never reaches SaveSnapshot (e.g. a failed Wix read) leaves
	// the dismissals alone.
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM dismissed_entries WHERE NOT EXISTS (
			SELECT 1 FROM unmatched_entries u
			WHERE u.source = dismissed_entries.source
			  AND u.external_id = dismissed_entries.external_id
			  AND u.problem = dismissed_entries.problem)`); err != nil {
		return fmt.Errorf("prune dismissed_entries: %w", err)
	}

	return tx.Commit()
}

const memberStatusColumns = `member_id, wix_order_status, wix_subscription_id, wix_plan_name, wix_end_date,
	wix_entitled, unifi_exists, unifi_status,
	unifi_has_pin, unifi_has_nfc, unifi_has_touchpass, unifi_has_policy, unifi_role, problems, snapshot_at,
	waiver_state, waiver_id, waiver_signed_at, waiver_via`

func (s *SQLite) ListMemberStatus(ctx context.Context) (map[string]domain.MemberStatus, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+memberStatusColumns+` FROM member_status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]domain.MemberStatus)
	for rows.Next() {
		var (
			st                       domain.MemberStatus
			endDate, waiverSigned    sql.NullString
			entitled, unifiExists    int
			hasPIN, hasNFC, hasTouch int
			hasPolicy                int
			problems, snapshotAt     string
		)
		if err := rows.Scan(&st.MemberID, &st.WixOrderStatus, &st.WixSubscriptionID, &st.WixPlanName, &endDate,
			&entitled, &unifiExists, &st.UnifiStatus,
			&hasPIN, &hasNFC, &hasTouch, &hasPolicy, &st.UnifiRole, &problems, &snapshotAt,
			&st.WaiverState, &st.WaiverID, &waiverSigned, &st.WaiverVia,
		); err != nil {
			return nil, err
		}
		if endDate.Valid {
			if t, err := time.Parse(time.RFC3339, endDate.String); err == nil {
				st.WixEndDate = &t
			}
		}
		if waiverSigned.Valid {
			if t, err := time.Parse(time.RFC3339, waiverSigned.String); err == nil {
				st.WaiverSignedAt = &t
			}
		}
		st.WixEntitled = entitled != 0
		st.UnifiExists = unifiExists != 0
		st.UnifiHasPIN = hasPIN != 0
		st.UnifiHasNFC = hasNFC != 0
		st.UnifiHasTouchPass = hasTouch != 0
		st.UnifiHasPolicy = hasPolicy != 0
		if problems != "" {
			st.Problems = strings.Split(problems, ",")
		}
		st.SnapshotAt, _ = time.Parse(time.RFC3339, snapshotAt)
		out[st.MemberID] = st
	}
	return out, rows.Err()
}

func (s *SQLite) ListUnmatched(ctx context.Context) ([]domain.UnmatchedEntry, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT u.source, u.problem, u.label, u.email, u.detail, u.external_id,
		        u.first_name, u.last_name, u.snapshot_at, d.source IS NOT NULL
		 FROM unmatched_entries u
		 LEFT JOIN dismissed_entries d
		   ON d.source = u.source AND d.external_id = u.external_id AND d.problem = u.problem
		 ORDER BY u.source, u.label`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.UnmatchedEntry
	for rows.Next() {
		var u domain.UnmatchedEntry
		var snapshotAt string
		var dismissed int
		if err := rows.Scan(&u.Source, &u.Problem, &u.Label, &u.Email, &u.Detail,
			&u.ExternalID, &u.FirstName, &u.LastName, &snapshotAt, &dismissed); err != nil {
			return nil, err
		}
		u.SnapshotAt, _ = time.Parse(time.RFC3339, snapshotAt)
		u.Dismissed = dismissed != 0
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *SQLite) DismissUnmatched(ctx context.Context, source, externalID, problem string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO dismissed_entries (source, external_id, problem, dismissed_at)
		VALUES (?,?,?,?) ON CONFLICT DO NOTHING`,
		source, externalID, problem, time.Now().UTC().Format(time.RFC3339))
	return err
}

func (s *SQLite) RestoreUnmatched(ctx context.Context, source, externalID, problem string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM dismissed_entries WHERE source = ? AND external_id = ? AND problem = ?`,
		source, externalID, problem)
	return err
}

// planActionRetentionRuns bounds worst-case growth of planned_actions: after a
// pass is recorded, actions belonging to runs older than the most recent N are
// pruned. reconcile_runs rows themselves are left untouched.
const planActionRetentionRuns = 200

func (s *SQLite) SaveReconcileRun(ctx context.Context, run domain.ReconcileRun, actions []domain.PlannedAction) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `
		INSERT INTO reconcile_runs (started_at, duration_ms, entitled, provisioned, reactivated,
			suspended, errors, error_detail, dry_run, failed, withheld_creations,
			withheld_suspensions, role_only, withheld_pins, active_members)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
	`,
		run.StartedAt.UTC().Format(time.RFC3339), run.Duration.Milliseconds(), run.Entitled,
		run.Provisioned, run.Reactivated, run.Suspended, run.Errors,
		strings.Join(run.ErrorMessages, "\n"), boolToInt(run.DryRun), boolToInt(run.Failed),
		run.WithheldCreations, run.WithheldSuspensions, run.RoleOnly, run.WithheldPINs,
		run.ActiveMembers,
	)
	if err != nil {
		return fmt.Errorf("insert reconcile_run: %w", err)
	}
	runID, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("reconcile_run id: %w", err)
	}

	for _, a := range actions {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO planned_actions (reconcile_run_id, type, member_id, wix_member_id, label, email, reason,
				wix_subscription_id, outcome, error)
			VALUES (?,?,?,?,?,?,?,?,?,?)
		`, runID, a.Type, a.MemberID, a.WixMemberID, a.Label, a.Email, a.Reason, a.WixSubscriptionID,
			a.Outcome, a.Err); err != nil {
			return fmt.Errorf("insert planned_action: %w", err)
		}
	}

	// Prune planned actions for any run outside the most recent N, bounding
	// worst-case growth without touching the reconcile_runs history itself.
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM planned_actions WHERE reconcile_run_id NOT IN (
			SELECT id FROM reconcile_runs ORDER BY id DESC LIMIT ?
		)
	`, planActionRetentionRuns); err != nil {
		return fmt.Errorf("prune planned_actions: %w", err)
	}

	return tx.Commit()
}

func (s *SQLite) ListReconcileRuns(ctx context.Context, limit int) ([]domain.ReconcileRun, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, started_at, duration_ms, entitled, provisioned, reactivated, suspended, errors,
			error_detail, dry_run, failed, withheld_creations, withheld_suspensions, role_only,
			withheld_pins, active_members
		FROM reconcile_runs ORDER BY id DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.ReconcileRun
	for rows.Next() {
		var (
			r           domain.ReconcileRun
			startedAt   string
			durationMS  int64
			errorDetail string
			dryRun      int
			failed      int
		)
		if err := rows.Scan(&r.ID, &startedAt, &durationMS, &r.Entitled, &r.Provisioned, &r.Reactivated,
			&r.Suspended, &r.Errors, &errorDetail, &dryRun, &failed,
			&r.WithheldCreations, &r.WithheldSuspensions, &r.RoleOnly, &r.WithheldPINs, &r.ActiveMembers); err != nil {
			return nil, err
		}
		r.StartedAt, _ = time.Parse(time.RFC3339, startedAt)
		r.Duration = time.Duration(durationMS) * time.Millisecond
		if errorDetail != "" {
			r.ErrorMessages = strings.Split(errorDetail, "\n")
		}
		r.DryRun = dryRun != 0
		r.Failed = failed != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *SQLite) ListPlanActions(ctx context.Context, runID int64) ([]domain.PlannedAction, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT type, member_id, wix_member_id, label, email, reason, wix_subscription_id, outcome, error
		FROM planned_actions WHERE reconcile_run_id = ? ORDER BY id
	`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.PlannedAction
	for rows.Next() {
		var a domain.PlannedAction
		if err := rows.Scan(&a.Type, &a.MemberID, &a.WixMemberID, &a.Label, &a.Email, &a.Reason, &a.WixSubscriptionID,
			&a.Outcome, &a.Err); err != nil {
			return nil, err
		}
		a.Done = a.Outcome == domain.OutcomeApplied
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *SQLite) RecordAuditEntry(ctx context.Context, entry domain.AuditEntry) error {
	at := entry.At
	if at.IsZero() {
		at = time.Now()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO audit_log (at, actor, action, target_id, detail)
		VALUES (?,?,?,?,?)
	`, at.UTC().Format(time.RFC3339), entry.Actor, entry.Action, entry.TargetID, entry.Detail)
	if err != nil {
		return fmt.Errorf("insert audit_log: %w", err)
	}
	return nil
}

func (s *SQLite) ListAuditEntries(ctx context.Context, limit int) ([]domain.AuditEntry, error) {
	return s.queryAuditEntries(ctx, `
		SELECT id, at, actor, action, target_id, detail
		FROM audit_log ORDER BY id DESC LIMIT ?
	`, limit)
}

func (s *SQLite) ListAuditEntriesForTargets(ctx context.Context, targetIDs []string, limit int) ([]domain.AuditEntry, error) {
	var args []any
	for _, id := range targetIDs {
		if id != "" {
			args = append(args, id)
		}
	}
	if len(args) == 0 {
		return nil, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(args)), ",")
	args = append(args, limit)
	return s.queryAuditEntries(ctx, `
		SELECT id, at, actor, action, target_id, detail
		FROM audit_log WHERE target_id IN (`+placeholders+`)
		ORDER BY id DESC LIMIT ?
	`, args...)
}

// queryAuditEntries runs an audit_log SELECT of id, at, actor, action,
// target_id, detail and scans its rows.
func (s *SQLite) queryAuditEntries(ctx context.Context, query string, args ...any) ([]domain.AuditEntry, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.AuditEntry
	for rows.Next() {
		var (
			e  domain.AuditEntry
			at string
		)
		if err := rows.Scan(&e.ID, &at, &e.Actor, &e.Action, &e.TargetID, &e.Detail); err != nil {
			return nil, err
		}
		e.At, _ = time.Parse(time.RFC3339, at)
		out = append(out, e)
	}
	return out, rows.Err()
}

// --- scanning helpers ---

type scanner interface{ Scan(dest ...any) error }

func scanMember(row scanner) (*domain.Member, error) {
	var (
		m                           domain.Member
		wixID, unifiID, personal    sql.NullString
		planName                    sql.NullString
		createdAt, updatedAt        string
	)
	err := row.Scan(&m.ID, &wixID, &unifiID,
		&m.FirstName, &m.LastName, &personal, &planName, &m.ManagedBy, &m.SponsorID, &m.Status,
		&createdAt, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	m.WixMemberID = wixID.String
	m.UnifiUserID = unifiID.String
	m.PersonalEmail = personal.String
	m.PlanName = planName.String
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

func nullableTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC().Format(time.RFC3339)
}

// --- waivers ---

func (s *SQLite) SaveWaivers(ctx context.Context, snap domain.WaiverSnapshot) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM waivers`); err != nil {
		return fmt.Errorf("clear waivers: %w", err)
	}
	for _, w := range snap.Waivers {
		minors, err := json.Marshal(nonNilMinors(w.Minors))
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO waivers (id, tracking_id, signed_at, first_name, last_name, email, minors, age, pin_ok)
			VALUES (?,?,?,?,?,?,?,?,?)`,
			w.ID, w.TrackingID, w.SignedAt.UTC().Format(time.RFC3339), w.FirstName, w.LastName,
			w.Email, string(minors), w.Age, boolToInt(w.PINOK)); err != nil {
			return fmt.Errorf("insert waiver %s: %w", w.ID, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO waiver_pull (id, pulled_at, count) VALUES (1, ?, ?)
		ON CONFLICT (id) DO UPDATE SET pulled_at = excluded.pulled_at, count = excluded.count`,
		snap.PulledAt.UTC().Format(time.RFC3339), len(snap.Waivers)); err != nil {
		return fmt.Errorf("record waiver pull: %w", err)
	}
	return tx.Commit()
}

func (s *SQLite) LoadWaivers(ctx context.Context) (domain.WaiverSnapshot, error) {
	var snap domain.WaiverSnapshot
	var pulledAt string
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT pulled_at, count FROM waiver_pull WHERE id = 1`).Scan(&pulledAt, &count)
	if errors.Is(err, sql.ErrNoRows) {
		return snap, nil
	}
	if err != nil {
		return snap, err
	}
	if snap.PulledAt, err = time.Parse(time.RFC3339, pulledAt); err != nil {
		return snap, fmt.Errorf("waiver_pull.pulled_at: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, tracking_id, signed_at, first_name, last_name, email, minors, age, pin_ok
		FROM waivers ORDER BY signed_at, id`)
	if err != nil {
		return snap, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			w                domain.Waiver
			signedAt, minors string
			pinOK            int
		)
		if err := rows.Scan(&w.ID, &w.TrackingID, &signedAt, &w.FirstName, &w.LastName,
			&w.Email, &minors, &w.Age, &pinOK); err != nil {
			return snap, err
		}
		w.SignedAt, _ = time.Parse(time.RFC3339, signedAt)
		w.PINOK = pinOK != 0
		if err := json.Unmarshal([]byte(minors), &w.Minors); err != nil {
			return snap, fmt.Errorf("waiver %s minors: %w", w.ID, err)
		}
		snap.Waivers = append(snap.Waivers, w)
	}
	return snap, rows.Err()
}

// nonNilMinors makes an empty list encode as [] rather than null.
func nonNilMinors(m []domain.WaiverMinor) []domain.WaiverMinor {
	if m == nil {
		return []domain.WaiverMinor{}
	}
	return m
}

// --- waiver links, exemptions, suggestions ---

func (s *SQLite) ListWaiverLinks(ctx context.Context) ([]domain.WaiverLink, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT member_id, waiver_id, minor_name, linked_by, linked_at FROM waiver_links ORDER BY linked_at, member_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.WaiverLink
	for rows.Next() {
		var l domain.WaiverLink
		var at string
		if err := rows.Scan(&l.MemberID, &l.WaiverID, &l.MinorName, &l.LinkedBy, &at); err != nil {
			return nil, err
		}
		l.LinkedAt, _ = time.Parse(time.RFC3339, at)
		out = append(out, l)
	}
	return out, rows.Err()
}

func (s *SQLite) LinkWaiver(ctx context.Context, l domain.WaiverLink) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO waiver_links (member_id, waiver_id, minor_name, linked_by, linked_at) VALUES (?,?,?,?,?)
		ON CONFLICT (member_id, waiver_id) DO UPDATE SET
			minor_name = excluded.minor_name, linked_by = excluded.linked_by, linked_at = excluded.linked_at`,
		l.MemberID, l.WaiverID, l.MinorName, l.LinkedBy, l.LinkedAt.UTC().Format(time.RFC3339))
	return err
}

func (s *SQLite) UnlinkWaiver(ctx context.Context, memberID, waiverID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM waiver_links WHERE member_id = ? AND waiver_id = ?`, memberID, waiverID)
	return err
}

func (s *SQLite) ListWaiverExemptions(ctx context.Context) ([]domain.WaiverExemption, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT member_id, reason, exempted_by, exempted_at FROM waiver_exemptions ORDER BY exempted_at, member_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.WaiverExemption
	for rows.Next() {
		var e domain.WaiverExemption
		var at string
		if err := rows.Scan(&e.MemberID, &e.Reason, &e.ExemptedBy, &at); err != nil {
			return nil, err
		}
		e.ExemptedAt, _ = time.Parse(time.RFC3339, at)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *SQLite) ExemptFromWaiver(ctx context.Context, e domain.WaiverExemption) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO waiver_exemptions (member_id, reason, exempted_by, exempted_at) VALUES (?,?,?,?)
		ON CONFLICT (member_id) DO UPDATE SET
			reason = excluded.reason, exempted_by = excluded.exempted_by, exempted_at = excluded.exempted_at`,
		e.MemberID, e.Reason, e.ExemptedBy, e.ExemptedAt.UTC().Format(time.RFC3339))
	return err
}

func (s *SQLite) RemoveWaiverExemption(ctx context.Context, memberID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM waiver_exemptions WHERE member_id = ?`, memberID)
	return err
}

func (s *SQLite) ListWaiverPINRejections(ctx context.Context) ([]domain.WaiverPINRejection, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT member_id, waiver_id, rejected_at, detail FROM waiver_pin_rejections ORDER BY rejected_at, member_id, waiver_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.WaiverPINRejection
	for rows.Next() {
		var r domain.WaiverPINRejection
		var at string
		if err := rows.Scan(&r.MemberID, &r.WaiverID, &at, &r.Detail); err != nil {
			return nil, err
		}
		r.At, _ = time.Parse(time.RFC3339, at)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *SQLite) RecordWaiverPINRejection(ctx context.Context, r domain.WaiverPINRejection) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO waiver_pin_rejections (member_id, waiver_id, rejected_at, detail) VALUES (?,?,?,?)
		ON CONFLICT (member_id, waiver_id) DO UPDATE SET
			rejected_at = excluded.rejected_at, detail = excluded.detail`,
		r.MemberID, r.WaiverID, r.At.UTC().Format(time.RFC3339), r.Detail)
	return err
}

func (s *SQLite) SaveWaiverSuggestions(ctx context.Context, ss []domain.WaiverSuggestion) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM waiver_suggestions`); err != nil {
		return fmt.Errorf("clear waiver_suggestions: %w", err)
	}
	for _, g := range ss {
		if _, err := tx.ExecContext(ctx, `
			INSERT OR REPLACE INTO waiver_suggestions (waiver_id, minor_name, member_id, kind, score) VALUES (?,?,?,?,?)`,
			g.WaiverID, g.MinorName, g.MemberID, g.Kind, g.Score); err != nil {
			return fmt.Errorf("insert waiver suggestion: %w", err)
		}
	}
	return tx.Commit()
}

func (s *SQLite) ListWaiverSuggestions(ctx context.Context) ([]domain.WaiverSuggestion, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT waiver_id, minor_name, member_id, kind, score FROM waiver_suggestions
		ORDER BY waiver_id, minor_name, score, member_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.WaiverSuggestion
	for rows.Next() {
		var g domain.WaiverSuggestion
		if err := rows.Scan(&g.WaiverID, &g.MinorName, &g.MemberID, &g.Kind, &g.Score); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *SQLite) ListWaiverPrompts(ctx context.Context) (map[string]domain.WaiverPrompt, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT waiver_id, status, discord_channel_id, discord_message_id,
		       suggested_member_id, match_kind, acted_by, acted_at, created_at
		FROM waiver_prompts`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]domain.WaiverPrompt{}
	for rows.Next() {
		var p domain.WaiverPrompt
		var actedAt, createdAt string
		if err := rows.Scan(&p.WaiverID, &p.Status, &p.DiscordChannelID, &p.DiscordMessageID,
			&p.SuggestedMemberID, &p.MatchKind, &p.ActedBy, &actedAt, &createdAt); err != nil {
			return nil, err
		}
		if actedAt != "" {
			p.ActedAt, _ = time.Parse(time.RFC3339, actedAt)
		}
		if createdAt != "" {
			p.CreatedAt, _ = time.Parse(time.RFC3339, createdAt)
		}
		out[p.WaiverID] = p
	}
	return out, rows.Err()
}

func (s *SQLite) UpsertWaiverPrompt(ctx context.Context, p domain.WaiverPrompt) error {
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	var actedAt string
	if !p.ActedAt.IsZero() {
		actedAt = p.ActedAt.UTC().Format(time.RFC3339)
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO waiver_prompts (
			waiver_id, status, discord_channel_id, discord_message_id,
			suggested_member_id, match_kind, acted_by, acted_at, created_at
		) VALUES (?,?,?,?,?,?,?,?,?)
		ON CONFLICT (waiver_id) DO UPDATE SET
			status              = excluded.status,
			discord_channel_id  = CASE WHEN excluded.discord_channel_id != '' THEN excluded.discord_channel_id ELSE waiver_prompts.discord_channel_id END,
			discord_message_id  = CASE WHEN excluded.discord_message_id != '' THEN excluded.discord_message_id ELSE waiver_prompts.discord_message_id END,
			suggested_member_id = CASE WHEN excluded.suggested_member_id != '' THEN excluded.suggested_member_id ELSE waiver_prompts.suggested_member_id END,
			match_kind          = CASE WHEN excluded.match_kind != '' THEN excluded.match_kind ELSE waiver_prompts.match_kind END,
			acted_by            = excluded.acted_by,
			acted_at            = excluded.acted_at`,
		p.WaiverID, p.Status, p.DiscordChannelID, p.DiscordMessageID,
		p.SuggestedMemberID, p.MatchKind, p.ActedBy, actedAt, p.CreatedAt.UTC().Format(time.RFC3339))
	return err
}
