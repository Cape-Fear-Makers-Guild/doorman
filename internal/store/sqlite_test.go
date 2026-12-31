// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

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
		WixMemberID: "wix-1",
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
	if got.PersonalEmail != "jane@personal.com" || got.PlanName != "Maker" {
		t.Errorf("round-trip mismatch: %+v", got)
	}

	byID, err := s.GetByID(ctx, m.ID)
	if err != nil || byID.WixMemberID != "wix-1" {
		t.Errorf("GetByID mismatch: %+v err=%v", byID, err)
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

func TestSQLite_Delete(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	m := &domain.Member{FirstName: "Jane", LastName: "Doe",
		ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive}
	if err := s.Upsert(ctx, m); err != nil {
		t.Fatal(err)
	}

	if err := s.Delete(ctx, m.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := s.GetByID(ctx, m.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetByID after delete = %v, want ErrNotFound", err)
	}

	// Deleting a nonexistent id is not an error.
	if err := s.Delete(ctx, "does-not-exist"); err != nil {
		t.Errorf("Delete of unknown id = %v, want nil", err)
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

	s.Upsert(ctx, &domain.Member{WixMemberID: "w1", PersonalEmail: "a@x", FirstName: "A", LastName: "A",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive})
	s.Upsert(ctx, &domain.Member{WixMemberID: "w2", PersonalEmail: "b@x", FirstName: "B", LastName: "B",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberSuspended})
	s.Upsert(ctx, &domain.Member{PersonalEmail: "c@x", FirstName: "C", LastName: "C",
		ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive})

	active, err := s.ListManagedActive(ctx, domain.ManagedByWix)
	if err != nil {
		t.Fatal(err)
	}
	if len(active) != 1 || active[0].WixMemberID != "w1" {
		t.Errorf("ListManagedActive(wix) = %+v, want only the active wix member", active)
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

// A members table created before this migration set existed can carry a
// legacy UNIQUE on google_email that 001_initial.sql never declares. That
// collides the moment a second member with no Google account (google_email
// = "", the only sentinel available on a NOT NULL column) is upserted --
// exactly what /links hits linking two UniFi-only name-match proposals in a
// row. This reproduces that legacy table directly, then confirms
// 005_relax_member_uniqueness.sql fixes it on the next open.
func TestSQLite_MigrationRelaxesLegacyGoogleEmailUniqueness(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy.db")

	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`
		CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at TEXT NOT NULL);
		INSERT INTO schema_migrations (version, applied_at) VALUES ('001_initial.sql', '2020-01-01T00:00:00Z');
		CREATE TABLE members (
			id             TEXT PRIMARY KEY,
			wix_member_id  TEXT UNIQUE,
			google_email   TEXT UNIQUE NOT NULL,
			google_user_id TEXT,
			unifi_user_id  TEXT,
			first_name     TEXT NOT NULL,
			last_name      TEXT NOT NULL,
			personal_email TEXT,
			plan_name      TEXT,
			managed_by     TEXT NOT NULL,
			status         TEXT NOT NULL,
			welcome_sent   INTEGER NOT NULL DEFAULT 0,
			created_at     TEXT NOT NULL,
			updated_at     TEXT NOT NULL
		);
		INSERT INTO members (id, google_email, first_name, last_name, managed_by, status, created_at, updated_at)
		VALUES ('existing-1', '', 'Chris', 'Ray', 'wix', 'active', '2020-01-01T00:00:00Z', '2020-01-01T00:00:00Z');
	`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopening runs every migration after 001_initial.sql, including this
	// one, against the legacy table above -- the same path a real upgrade
	// takes.
	s, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer s.Close()

	// Before the fix, this second empty-google_email member would fail with
	// "UNIQUE constraint failed: members.google_email".
	second := &domain.Member{
		WixMemberID: "wix-dmitri", UnifiUserID: "u-dmitri",
		FirstName: "Dmitri", LastName: "Volkov",
		ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive,
	}
	if err := s.Upsert(ctx, second); err != nil {
		t.Fatalf("Upsert second Google-less member: %v", err)
	}

	got, err := s.GetByWixID(ctx, "wix-dmitri")
	if err != nil || got.FirstName != "Dmitri" {
		t.Errorf("round-trip mismatch: %+v err=%v", got, err)
	}

	// The pre-existing row (created directly, before OpenSQLite ever ran)
	// must have survived the table rebuild untouched.
	row := s.db.QueryRowContext(ctx, `SELECT first_name FROM members WHERE id = ?`, "existing-1")
	var name string
	if err := row.Scan(&name); err != nil {
		t.Fatalf("pre-existing row lost in migration: %v", err)
	}
	if name != "Chris" {
		t.Errorf("pre-existing row corrupted: got name %q", name)
	}
}

// migrationSubset returns an FS holding only the named real migrations, so a
// test can stop the schema partway through the migration set.
func migrationSubset(t *testing.T, names ...string) fstest.MapFS {
	t.Helper()
	m := fstest.MapFS{}
	for _, n := range names {
		b, err := fs.ReadFile(migrationFS, "migrations/"+n)
		if err != nil {
			t.Fatal(err)
		}
		m["migrations/"+n] = &fstest.MapFile{Data: b}
	}
	return m
}

// openUnmigrated opens path the way OpenSQLite does (foreign keys on) but
// applies only the migrations in fsys.
func openUnmigrated(t *testing.T, path string, fsys fs.FS) (*SQLite, error) {
	t.Helper()
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	s := &SQLite{db: db}
	return s, s.migrate(context.Background(), fsys)
}

// 005_relax_member_uniqueness.sql rebuilds members with DROP TABLE. With
// foreign keys on, that cascades into member_status (ON DELETE CASCADE) and
// empties it; the runner must run migrations with foreign keys off so the
// rows survive. Regression test for issue #3.
func TestSQLite_MemberStatusSurvivesMembersRebuild(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pre005.db")

	s, err := openUnmigrated(t, path, migrationSubset(t,
		"001_initial.sql", "002_dashboard_snapshot.sql",
		"003_planned_actions.sql", "004_unmatched_identity.sql"))
	if err != nil {
		t.Fatalf("migrate to 004: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO members (id, google_email, first_name, last_name, managed_by, status, created_at, updated_at)
		VALUES ('m-1', 'ada@example.org', 'Ada', 'Lovelace', 'wix', 'active', '2020-01-01T00:00:00Z', '2020-01-01T00:00:00Z');
		INSERT INTO member_status (member_id, wix_order_status, snapshot_at)
		VALUES ('m-1', 'ACTIVE', '2020-01-01T00:00:00Z');
	`); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s, err = OpenSQLite(path)
	if err != nil {
		t.Fatalf("open (runs 005 onward): %v", err)
	}
	defer s.Close()

	var status string
	if err := s.db.QueryRowContext(ctx,
		`SELECT wix_order_status FROM member_status WHERE member_id = 'm-1'`,
	).Scan(&status); err != nil {
		t.Fatalf("member_status row lost in members rebuild: %v", err)
	}
	if status != "ACTIVE" {
		t.Errorf("member_status row corrupted: wix_order_status = %q", status)
	}
}

// Running migrations with foreign keys off means a migration could leave a
// dangling reference; PRAGMA foreign_key_check must catch it, roll the
// migration back, and leave foreign keys back on.
func TestSQLite_MigrationForeignKeyCheck(t *testing.T) {
	ctx := context.Background()
	fsys := migrationSubset(t, "001_initial.sql", "002_dashboard_snapshot.sql")
	fsys["migrations/999_dangling.sql"] = &fstest.MapFile{Data: []byte(
		`INSERT INTO member_status (member_id, snapshot_at) VALUES ('no-such-member', '2020-01-01T00:00:00Z');`,
	)}

	s, err := openUnmigrated(t, filepath.Join(t.TempDir(), "fk.db"), fsys)
	defer s.Close()
	if err == nil || !strings.Contains(err.Error(), "999_dangling.sql") || !strings.Contains(err.Error(), "foreign_key_check") {
		t.Fatalf("migrate err = %v, want a foreign_key_check failure naming 999_dangling.sql", err)
	}

	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM schema_migrations WHERE version = '999_dangling.sql'`,
	).Scan(&n); err != nil || n != 0 {
		t.Errorf("failed migration recorded: count=%d err=%v", n, err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM member_status`).Scan(&n); err != nil || n != 0 {
		t.Errorf("failed migration not rolled back: member_status count=%d err=%v", n, err)
	}
	var fk int
	if err := s.db.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
		t.Errorf("foreign_keys after failed migrate = %d (err %v), want 1", fk, err)
	}
}

func TestSQLite_ReconcileRunWithActionsRoundTrip(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	actions := []domain.PlannedAction{
		{Type: domain.ActionProvision, WixMemberID: "wix-1", Label: "New Person", Email: "new@personal.com", Reason: "entitled"},
		{Type: domain.ActionDeprovision, MemberID: "m-2", Label: "Old Person", Email: "old@cfmakers.com", Reason: "unentitled"},
	}
	errMsgs := []string{"list google users failed: oauth2: invalid_grant", "reactivate unifi failed: 503"}
	if err := s.SaveReconcileRun(ctx, domain.ReconcileRun{
		StartedAt: time.Now(), Duration: time.Second, Entitled: 3, Errors: 2,
		ErrorMessages: errMsgs, DryRun: true,
	}, actions); err != nil {
		t.Fatalf("save: %v", err)
	}

	runs, err := s.ListReconcileRuns(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 {
		t.Fatalf("runs = %d, want 1", len(runs))
	}
	if runs[0].ID == 0 {
		t.Errorf("run ID not populated")
	}
	if !runs[0].DryRun {
		t.Errorf("DryRun not round-tripped")
	}
	if !reflect.DeepEqual(runs[0].ErrorMessages, errMsgs) {
		t.Errorf("ErrorMessages = %v, want %v", runs[0].ErrorMessages, errMsgs)
	}

	got, err := s.ListPlanActions(ctx, runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("actions = %d, want 2", len(got))
	}
	if got[0].Type != domain.ActionProvision || got[0].WixMemberID != "wix-1" || got[0].Label != "New Person" {
		t.Errorf("first action round-trip wrong: %+v", got[0])
	}
	if got[1].Type != domain.ActionDeprovision || got[1].MemberID != "m-2" {
		t.Errorf("second action round-trip wrong: %+v", got[1])
	}

	// A run with no actions returns an empty list, not an error.
	if err := s.SaveReconcileRun(ctx, domain.ReconcileRun{StartedAt: time.Now()}, nil); err != nil {
		t.Fatal(err)
	}
	runs, _ = s.ListReconcileRuns(ctx, 1)
	if len(runs[0].ErrorMessages) != 0 {
		t.Errorf("ErrorMessages for error-free run = %v, want empty", runs[0].ErrorMessages)
	}
	empty, err := s.ListPlanActions(ctx, runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(empty) != 0 {
		t.Errorf("actions for empty run = %d, want 0", len(empty))
	}
}

// An applied pass's outcome and error per action round-trip, and Done is
// derived from the outcome on load.
func TestSQLite_PlanActionOutcome(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	in := []domain.PlannedAction{
		{Type: domain.ActionDeprovision, MemberID: "m-1", Done: true, Outcome: domain.OutcomeApplied},
		{Type: domain.ActionDeprovision, MemberID: "m-2", Err: "suspend google failed: 503", Outcome: domain.OutcomeFailed},
		{Type: domain.ActionDeprovision, MemberID: "m-3", Outcome: domain.OutcomeNotAttempted},
		{Type: domain.ActionDeprovision, MemberID: "m-4"}, // as saved before outcomes were recorded
	}
	if err := s.SaveReconcileRun(ctx, domain.ReconcileRun{StartedAt: time.Now()}, in); err != nil {
		t.Fatal(err)
	}
	runs, _ := s.ListReconcileRuns(ctx, 1)
	got, err := s.ListPlanActions(ctx, runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, in) {
		t.Errorf("actions = %+v\nwant %+v", got, in)
	}
}

// Planned actions are pruned for runs older than the retention window, while the
// run history rows themselves are retained.
func TestSQLite_PlanActionRetention(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	total := planActionRetentionRuns + 5
	var firstID int64
	for i := 0; i < total; i++ {
		if err := s.SaveReconcileRun(ctx, domain.ReconcileRun{StartedAt: time.Now(), DryRun: true},
			[]domain.PlannedAction{{Type: domain.ActionProvision, WixMemberID: "w", Label: "x"}}); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			runs, _ := s.ListReconcileRuns(ctx, 1)
			firstID = runs[0].ID
		}
	}

	// Oldest run's actions have been pruned...
	old, err := s.ListPlanActions(ctx, firstID)
	if err != nil {
		t.Fatal(err)
	}
	if len(old) != 0 {
		t.Errorf("oldest run's actions = %d, want 0 (pruned)", len(old))
	}
	// ...but the newest run's actions survive...
	runs, _ := s.ListReconcileRuns(ctx, 1)
	newest, _ := s.ListPlanActions(ctx, runs[0].ID)
	if len(newest) != 1 {
		t.Errorf("newest run's actions = %d, want 1", len(newest))
	}
	// ...and the run history itself is not pruned.
	all, _ := s.ListReconcileRuns(ctx, total+10)
	if len(all) != total {
		t.Errorf("reconcile_runs = %d, want %d (history retained)", len(all), total)
	}
}

func TestSQLite_UnmatchedEntriesRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Second)

	want := domain.UnmatchedEntry{
		Source: "unifi", Problem: "orphan_active_door", Label: "Jane Doe",
		Email: "jane.doe@example.com", ExternalID: "unifi-uuid-1",
		FirstName: "Jane", LastName: "Doe", SnapshotAt: now,
	}
	if err := s.SaveSnapshot(ctx, nil, []domain.UnmatchedEntry{want}); err != nil {
		t.Fatalf("SaveSnapshot: %v", err)
	}

	got, err := s.ListUnmatched(ctx)
	if err != nil {
		t.Fatalf("ListUnmatched: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d entries, want 1", len(got))
	}
	if got[0] != want {
		t.Errorf("round trip = %+v, want %+v", got[0], want)
	}

	// Each pass replaces the table wholesale.
	if err := s.SaveSnapshot(ctx, nil, nil); err != nil {
		t.Fatalf("SaveSnapshot: %v", err)
	}
	if got, err := s.ListUnmatched(ctx); err != nil || len(got) != 0 {
		t.Errorf("ListUnmatched after empty snapshot = %+v, %v; want empty", got, err)
	}
}

// TestSQLite_MemberStatusRoundTrip covers the member_status snapshot cache,
// including WixSubscriptionID (issue #64's Wix deep link — added in
// migration 010_wix_subscription_id.sql), which no other test round-trips
// through SQLite.
func TestSQLite_MemberStatusRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Second)

	m := &domain.Member{WixMemberID: "wix-1", FirstName: "Jane", LastName: "Smith", ManagedBy: domain.ManagedByWix}
	if err := s.Upsert(ctx, m); err != nil {
		t.Fatal(err)
	}

	end := now.Add(30 * 24 * time.Hour)
	want := domain.MemberStatus{
		MemberID: m.ID, WixOrderStatus: "ACTIVE", WixSubscriptionID: "sub-123", WixPlanName: "Maker",
		WixEndDate: &end, WixEntitled: true, UnifiExists: true,
		UnifiStatus: "ACTIVE", UnifiRole: "Wired Wizards Mentor", UnifiHasPIN: true, Problems: []string{"wix_ending_soon"}, SnapshotAt: now,
	}
	if err := s.SaveSnapshot(ctx, []domain.MemberStatus{want}, nil); err != nil {
		t.Fatalf("SaveSnapshot: %v", err)
	}

	got, err := s.ListMemberStatus(ctx)
	if err != nil {
		t.Fatalf("ListMemberStatus: %v", err)
	}
	st, ok := got[m.ID]
	if !ok {
		t.Fatal("no status for the member")
	}
	if st.WixSubscriptionID != "sub-123" {
		t.Errorf("WixSubscriptionID = %q, want sub-123", st.WixSubscriptionID)
	}
	if st.WixOrderStatus != want.WixOrderStatus || st.WixPlanName != want.WixPlanName || !st.WixEntitled {
		t.Errorf("round trip = %+v, want %+v", st, want)
	}
	if st.WixEndDate == nil || !st.WixEndDate.Equal(end) {
		t.Errorf("WixEndDate = %v, want %v", st.WixEndDate, end)
	}
}

func TestSQLite_RecordAndListAuditEntries(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	if err := s.RecordAuditEntry(ctx, domain.AuditEntry{
		Actor: "admin", Action: "member.create", TargetID: "m-1", Detail: "created manual member Jane Doe",
	}); err != nil {
		t.Fatalf("RecordAuditEntry: %v", err)
	}
	if err := s.RecordAuditEntry(ctx, domain.AuditEntry{
		Actor: "admin", Action: "member.delete", TargetID: "m-2", Detail: "deleted manual member John Roe",
	}); err != nil {
		t.Fatalf("RecordAuditEntry: %v", err)
	}

	got, err := s.ListAuditEntries(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("entries = %d, want 2", len(got))
	}
	// Newest first.
	if got[0].Action != "member.delete" || got[0].TargetID != "m-2" {
		t.Errorf("got[0] = %+v, want the member.delete entry", got[0])
	}
	if got[1].Action != "member.create" || got[1].TargetID != "m-1" || got[1].Actor != "admin" {
		t.Errorf("got[1] = %+v, want the member.create entry", got[1])
	}
	if got[0].ID == 0 || got[0].At.IsZero() {
		t.Errorf("ID/At not populated: %+v", got[0])
	}

	if got, err := s.ListAuditEntries(ctx, 1); err != nil || len(got) != 1 {
		t.Errorf("ListAuditEntries limit=1 = %+v, %v; want 1 entry", got, err)
	}
}

func TestSQLite_BackupTo(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	m := &domain.Member{PersonalEmail: "a@example.com", ManagedBy: domain.ManagedByManual, Status: domain.StatusMemberActive}
	if err := s.Upsert(ctx, m); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "backup.db")
	if err := s.BackupTo(ctx, path); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := fi.Mode().Perm(); mode != 0o600 {
		t.Errorf("mode = %o, want 600", mode)
	}
	b, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if _, err := b.GetByID(ctx, m.ID); err != nil {
		t.Errorf("backup is missing the row: %v", err)
	}

	if err := s.BackupTo(ctx, path); err == nil {
		t.Error("backing up over an existing file should fail")
	}
}

func TestSQLite_FailedRunAndSubscriptionIDRoundTrip(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if err := s.SaveReconcileRun(ctx, domain.ReconcileRun{StartedAt: time.Now()}, []domain.PlannedAction{
		{Type: domain.ActionDeprovision, MemberID: "m-1", WixSubscriptionID: "sub-1", Done: true},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveReconcileRun(ctx, domain.ReconcileRun{
		StartedAt: time.Now(), Errors: 1, ErrorMessages: []string{"wix read failed"}, Failed: true,
	}, nil); err != nil {
		t.Fatal(err)
	}

	runs, err := s.ListReconcileRuns(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if !runs[0].Failed || runs[1].Failed {
		t.Errorf("Failed = %v, %v; want the newer run failed only", runs[0].Failed, runs[1].Failed)
	}
	if latest := domain.LatestCompleted(runs); latest == nil || latest.ID != runs[1].ID {
		t.Errorf("LatestCompleted = %+v, want the older, completed run", latest)
	}
	got, err := s.ListPlanActions(ctx, runs[1].ID)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].WixSubscriptionID != "sub-1" {
		t.Errorf("WixSubscriptionID = %q, want sub-1", got[0].WixSubscriptionID)
	}
	if got[0].Done {
		t.Error("Done is in-memory only and must not round-trip")
	}
}

func TestSQLite_WithheldCountsRoundTrip(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if err := s.SaveReconcileRun(ctx, domain.ReconcileRun{
		StartedAt: time.Now(), WithheldCreations: 84, WithheldSuspensions: 12, RoleOnly: 7, WithheldPINs: 31, ActiveMembers: 42,
	}, nil); err != nil {
		t.Fatal(err)
	}
	runs, err := s.ListReconcileRuns(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if runs[0].WithheldCreations != 84 || runs[0].WithheldSuspensions != 12 {
		t.Errorf("withheld = %d/%d, want 84/12", runs[0].WithheldCreations, runs[0].WithheldSuspensions)
	}
	if runs[0].RoleOnly != 7 {
		t.Errorf("role only = %d, want 7", runs[0].RoleOnly)
	}
	if runs[0].WithheldPINs != 31 {
		t.Errorf("withheld pins = %d, want 31", runs[0].WithheldPINs)
	}
	if runs[0].ActiveMembers != 42 {
		t.Errorf("active members = %d, want 42", runs[0].ActiveMembers)
	}
}

func TestSQLite_WaiverPINRejections(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	m := &domain.Member{FirstName: "Jane", LastName: "Smith", ManagedBy: domain.ManagedByManual}
	if err := s.Upsert(ctx, m); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 5, 1, 2, 3, 0, time.UTC)
	r := domain.WaiverPINRejection{MemberID: m.ID, WaiverID: "w1", At: at, Detail: "first"}
	if err := s.RecordWaiverPINRejection(ctx, r); err != nil {
		t.Fatal(err)
	}
	r.Detail = "again" // recording it again replaces it
	if err := s.RecordWaiverPINRejection(ctx, r); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListWaiverPINRejections(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != r {
		t.Fatalf("rejections = %+v, want [%+v]", got, r)
	}
	// Deleting the member drops their rejections.
	if err := s.Delete(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ListWaiverPINRejections(ctx); len(got) != 0 {
		t.Errorf("rejections after delete = %+v", got)
	}
}

// TestSQLite_ConnectionPragmas pins the per-connection settings OpenSQLite
// passes in its DSN: losing busy_timeout would make the service's writes fail
// with SQLITE_BUSY whenever deploy/sqlite-shell.sh or the backup sidecar
// briefly holds a lock.
func TestSQLite_ConnectionPragmas(t *testing.T) {
	s := newTestStore(t)
	for pragma, want := range map[string]string{
		"busy_timeout": "5000",
		"journal_mode": "wal",
		"foreign_keys": "1",
	} {
		var got string
		if err := s.db.QueryRow("PRAGMA " + pragma).Scan(&got); err != nil {
			t.Fatalf("PRAGMA %s: %v", pragma, err)
		}
		if got != want {
			t.Errorf("PRAGMA %s = %q, want %q", pragma, got, want)
		}
	}
}

// TestDismissedEntries covers dismiss/restore and the SaveSnapshot pruning of
// dismissals whose entry is gone or has a new problem code, for both stores.
func TestDismissedEntries(t *testing.T) {
	for name, s := range map[string]Store{"sqlite": newTestStore(t), "memory": NewMemory()} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			canceled := domain.UnmatchedEntry{Source: "wix", Problem: "wix_canceled_unlinked",
				ExternalID: "wix-1", Label: "Old Member"}
			other := domain.UnmatchedEntry{Source: "wix", Problem: "wix_canceled_unlinked",
				ExternalID: "wix-2", Label: "Other Member"}
			snapshot := func(entries ...domain.UnmatchedEntry) {
				t.Helper()
				if err := s.SaveSnapshot(ctx, nil, entries); err != nil {
					t.Fatalf("SaveSnapshot: %v", err)
				}
			}
			dismissed := func() map[string]bool {
				t.Helper()
				got, err := s.ListUnmatched(ctx)
				if err != nil {
					t.Fatalf("ListUnmatched: %v", err)
				}
				out := map[string]bool{}
				for _, u := range got {
					if u.Dismissed {
						out[u.ExternalID] = true
					}
				}
				return out
			}

			snapshot(canceled, other)
			if err := s.DismissUnmatched(ctx, "wix", "wix-1", "wix_canceled_unlinked"); err != nil {
				t.Fatalf("DismissUnmatched: %v", err)
			}
			if err := s.DismissUnmatched(ctx, "wix", "wix-1", "wix_canceled_unlinked"); err != nil {
				t.Fatalf("DismissUnmatched twice: %v", err)
			}
			if got := dismissed(); !got["wix-1"] || got["wix-2"] {
				t.Fatalf("dismissed = %v, want only wix-1", got)
			}

			// The next pass rebuilds the same entry: the dismissal survives.
			snapshot(canceled, other)
			if got := dismissed(); !got["wix-1"] {
				t.Fatalf("dismissal lost on an unchanged snapshot: %v", got)
			}

			// Re-subscribed: same id, new problem. The dismissal doesn't match
			// and is pruned, so a later cancellation shows up again.
			resub := canceled
			resub.Problem = "entitled_not_provisioned"
			snapshot(resub, other)
			if got := dismissed(); len(got) != 0 {
				t.Fatalf("dismissed after re-subscribe = %v, want none", got)
			}
			snapshot(canceled, other)
			if got := dismissed(); len(got) != 0 {
				t.Fatalf("pruned dismissal came back: %v", got)
			}

			// Restore removes a dismissal.
			if err := s.DismissUnmatched(ctx, "wix", "wix-2", "wix_canceled_unlinked"); err != nil {
				t.Fatal(err)
			}
			if err := s.RestoreUnmatched(ctx, "wix", "wix-2", "wix_canceled_unlinked"); err != nil {
				t.Fatalf("RestoreUnmatched: %v", err)
			}
			if got := dismissed(); len(got) != 0 {
				t.Fatalf("dismissed after restore = %v, want none", got)
			}
		})
	}
}

// ClearStaleUnifiID empties the id and drops only stale_unifi_id from the
// cached problems, on both stores; an unknown id is ErrNotFound.
func TestClearStaleUnifiID(t *testing.T) {
	for name, s := range map[string]Store{"sqlite": newTestStore(t), "memory": NewMemory()} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			m := &domain.Member{WixMemberID: "wix-1", PersonalEmail: "j@example.com", UnifiUserID: "uid-old",
				FirstName: "Jane", LastName: "Smith", ManagedBy: domain.ManagedByWix, Status: domain.StatusMemberActive}
			if err := s.Upsert(ctx, m); err != nil {
				t.Fatal(err)
			}
			if err := s.SaveSnapshot(ctx, []domain.MemberStatus{{MemberID: m.ID,
				Problems: []string{"no_access_method", "stale_unifi_id", "wix_ending_soon"}}}, nil); err != nil {
				t.Fatal(err)
			}
			if err := s.ClearStaleUnifiID(ctx, m.ID); err != nil {
				t.Fatalf("ClearStaleUnifiID: %v", err)
			}
			if got, _ := s.GetByID(ctx, m.ID); got.UnifiUserID != "" {
				t.Errorf("unifi id = %q, want cleared", got.UnifiUserID)
			}
			statuses, _ := s.ListMemberStatus(ctx)
			if got := statuses[m.ID].Problems; len(got) != 2 || got[0] != "no_access_method" || got[1] != "wix_ending_soon" {
				t.Errorf("problems = %v, want [no_access_method wix_ending_soon]", got)
			}
			if err := s.ClearStaleUnifiID(ctx, "no-such-id"); !errors.Is(err, ErrNotFound) {
				t.Errorf("unknown id: err = %v, want ErrNotFound", err)
			}
		})
	}
}

func TestSQLite_WaiversRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	snap, err := s.LoadWaivers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.PulledAt.IsZero() || len(snap.Waivers) != 0 {
		t.Fatalf("fresh store snapshot = %+v, want never pulled", snap)
	}

	now := time.Now().UTC().Truncate(time.Second)
	want := domain.WaiverSnapshot{PulledAt: now, Waivers: []domain.Waiver{
		{ID: "w1", TrackingID: "t1", SignedAt: now.Add(-48 * time.Hour), FirstName: "Ana", LastName: "Diaz",
			Email: "ana@example.com", Age: domain.WaiverAgeAdult, PINOK: true,
			Minors: []domain.WaiverMinor{{Name: "Leo Diaz"}, {Name: "Mia Diaz", Adult: true}}},
		{ID: "w2", SignedAt: now.Add(-24 * time.Hour), FirstName: "Ben", Email: "ben@example.com", Age: domain.WaiverAgeUnknown},
	}}
	if err := s.SaveWaivers(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadWaivers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// An empty minors list reads back as nil-or-empty; compare loosely.
	if len(got.Waivers[1].Minors) == 0 {
		got.Waivers[1].Minors = nil
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", got, want)
	}

	// A later pull replaces the whole set, even with nothing in it.
	later := domain.WaiverSnapshot{PulledAt: now.Add(time.Hour)}
	if err := s.SaveWaivers(ctx, later); err != nil {
		t.Fatal(err)
	}
	got, err = s.LoadWaivers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !got.PulledAt.Equal(later.PulledAt) || len(got.Waivers) != 0 {
		t.Fatalf("after empty pull = %+v", got)
	}
}

func TestSQLite_MemberStatusWaiverFields(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	m := &domain.Member{FirstName: "Jane", LastName: "Smith", ManagedBy: domain.ManagedByManual}
	if err := s.Upsert(ctx, m); err != nil {
		t.Fatal(err)
	}
	signed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	st := domain.MemberStatus{MemberID: m.ID, SnapshotAt: signed, WaiverState: domain.WaiverStateValid,
		WaiverID: "w1", WaiverSignedAt: &signed, WaiverVia: "jane@example.com"}
	if err := s.SaveSnapshot(ctx, []domain.MemberStatus{st}, nil); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListMemberStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	g := got[m.ID]
	if g.WaiverState != st.WaiverState || g.WaiverID != "w1" || g.WaiverVia != st.WaiverVia ||
		g.WaiverSignedAt == nil || !g.WaiverSignedAt.Equal(signed) {
		t.Fatalf("waiver fields = %+v", g)
	}
}

func TestSQLite_WaiverLinksExemptionsSuggestions(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	m := &domain.Member{FirstName: "Jane", LastName: "Smith", ManagedBy: domain.ManagedByManual}
	if err := s.Upsert(ctx, m); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 27, 1, 2, 3, 0, time.UTC)

	l := domain.WaiverLink{MemberID: m.ID, WaiverID: "w1", LinkedBy: "admin", LinkedAt: at}
	if err := s.LinkWaiver(ctx, l); err != nil {
		t.Fatal(err)
	}
	l.MinorName = "Kid Smith" // relinking replaces
	if err := s.LinkWaiver(ctx, l); err != nil {
		t.Fatal(err)
	}
	links, err := s.ListWaiverLinks(ctx)
	if err != nil || len(links) != 1 || !reflect.DeepEqual(links[0], l) {
		t.Fatalf("links = %+v, %v", links, err)
	}

	e := domain.WaiverExemption{MemberID: m.ID, Reason: "staff", ExemptedBy: "admin", ExemptedAt: at}
	if err := s.ExemptFromWaiver(ctx, e); err != nil {
		t.Fatal(err)
	}
	ex, err := s.ListWaiverExemptions(ctx)
	if err != nil || len(ex) != 1 || !reflect.DeepEqual(ex[0], e) {
		t.Fatalf("exemptions = %+v, %v", ex, err)
	}

	ss := []domain.WaiverSuggestion{
		{WaiverID: "w2", Kind: domain.WaiverSuggestUnmatched},
		{WaiverID: "w2", MemberID: m.ID, Kind: domain.WaiverSuggestName, Score: 1},
	}
	if err := s.SaveWaiverSuggestions(ctx, ss); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListWaiverSuggestions(ctx)
	if err != nil || len(got) != 2 {
		t.Fatalf("suggestions = %+v, %v", got, err)
	}

	// Deleting the member drops its link and exemption.
	if err := s.Delete(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	if links, _ := s.ListWaiverLinks(ctx); len(links) != 0 {
		t.Errorf("links after delete = %+v", links)
	}
	if ex, _ := s.ListWaiverExemptions(ctx); len(ex) != 0 {
		t.Errorf("exemptions after delete = %+v", ex)
	}

	if err := s.UnlinkWaiver(ctx, "nobody", "w1"); err != nil {
		t.Error(err)
	}
	if err := s.RemoveWaiverExemption(ctx, "nobody"); err != nil {
		t.Error(err)
	}
}

func TestListAuditEntriesForTargets(t *testing.T) {
	ctx := context.Background()
	for name, s := range map[string]Store{"sqlite": newTestStore(t), "memory": NewMemory()} {
		t.Run(name, func(t *testing.T) {
			for _, e := range []domain.AuditEntry{
				{Actor: "reconcile", Action: "member.create", TargetID: "m-1", Detail: "first"},
				{Actor: "admin", Action: "link.apply", TargetID: "wix-1", Detail: "second"},
				{Actor: "admin", Action: "member.edit", TargetID: "m-2", Detail: "someone else"},
				{Actor: "admin", Action: "plan.reconcile", Detail: "no target"},
				{Actor: "admin", Action: "unmatched.dismiss", TargetID: "unifi-1", Detail: "third"},
				{Actor: "reconcile", Action: "member.deprovision", TargetID: "m-1", Detail: "fourth"},
			} {
				if err := s.RecordAuditEntry(ctx, e); err != nil {
					t.Fatalf("RecordAuditEntry: %v", err)
				}
			}
			details := func(es []domain.AuditEntry) []string {
				var out []string
				for _, e := range es {
					out = append(out, e.Detail)
				}
				return out
			}

			ids := []string{"m-1", "wix-1", "", "unifi-1"}
			got, err := s.ListAuditEntriesForTargets(ctx, ids, 10)
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"fourth", "third", "second", "first"}; !reflect.DeepEqual(details(got), want) {
				t.Errorf("details = %q, want %q (newest first, only these targets)", details(got), want)
			}
			if got[0].ID == 0 || got[0].At.IsZero() || got[0].Actor != "reconcile" {
				t.Errorf("got[0] = %+v, want ID/At/Actor populated", got[0])
			}

			got, err = s.ListAuditEntriesForTargets(ctx, ids, 2)
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"fourth", "third"}; !reflect.DeepEqual(details(got), want) {
				t.Errorf("limit 2: details = %q, want %q", details(got), want)
			}

			// No ids, or only empty ones, must not match the untargeted row.
			for _, ids := range [][]string{nil, {""}} {
				if got, err := s.ListAuditEntriesForTargets(ctx, ids, 10); err != nil || len(got) != 0 {
					t.Errorf("ids %q = %+v, %v; want none", ids, got, err)
				}
			}
		})
	}
}

// TestSQLite_Migration023DropGoogle verifies upgrading a pre-023 database with
// Google columns, unmatched/dismissed Google entries, historical audit/plan
// rows, and foreign-keyed child rows (member_status, waiver_links,
// waiver_exemptions, waiver_pin_rejections).
func TestSQLite_Migration023DropGoogle(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pre023.db")

	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	var pre023 []string
	for _, e := range entries {
		if !e.IsDir() && e.Name() < "023_" {
			pre023 = append(pre023, e.Name())
		}
	}
	s, err := openUnmigrated(t, path, migrationSubset(t, pre023...))
	if err != nil {
		t.Fatalf("migrate pre-023: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO members (id, wix_member_id, google_email, google_user_id, unifi_user_id,
			first_name, last_name, personal_email, plan_name, managed_by, sponsor_id, google_from_role,
			status, welcome_sent, created_at, updated_at)
		VALUES ('m-1', 'wix-1', 'ada@cfmakers.com', 'g-1', 'u-1',
			'Ada', 'Lovelace', 'ada@example.org', 'Maker', 'wix', '', 1,
			'active', 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
		INSERT INTO member_status (member_id, wix_order_status, google_exists, google_suspended, unifi_exists, snapshot_at)
		VALUES ('m-1', 'ACTIVE', 1, 0, 1, '2026-01-01T00:00:00Z');
		INSERT INTO unmatched_entries (source, problem, label, email, detail, external_id, first_name, last_name, snapshot_at)
		VALUES
			('google', 'orphan_account', 'Old Google', 'old@cfmakers.com', '', 'g-old', 'Old', 'Google', '2026-01-01T00:00:00Z'),
			('unifi', 'orphan_active_door', 'Door User', 'door@example.org', '', 'u-old', 'Door', 'User', '2026-01-01T00:00:00Z');
		INSERT INTO dismissed_entries (source, external_id, problem, dismissed_at)
		VALUES
			('google', 'g-old', 'orphan_account', '2026-01-01T00:00:00Z'),
			('wix', 'wix-old', 'wix_canceled_unlinked', '2026-01-01T00:00:00Z');
		INSERT INTO reconcile_runs (started_at, duration_ms, entitled, provisioned, reactivated, suspended, welcome_sent, errors, dry_run)
		VALUES ('2026-01-01T00:00:00Z', 100, 10, 1, 0, 0, 1, 0, 0);
		INSERT INTO planned_actions (reconcile_run_id, type, member_id, label, email, reason)
		VALUES (1, 'resend_welcome', 'm-1', 'Ada Lovelace', 'ada@cfmakers.com', 'historical');
		INSERT INTO audit_log (at, actor, action, target_id, detail)
		VALUES ('2026-01-01T00:00:00Z', 'admin', 'member.resend_welcome', 'm-1', 'historical');
		INSERT INTO waiver_links (member_id, waiver_id, minor_name, linked_by, linked_at)
		VALUES ('m-1', 'w-1', '', 'admin', '2026-01-01T00:00:00Z');
		INSERT INTO waiver_exemptions (member_id, reason, exempted_by, exempted_at)
		VALUES ('m-1', 'staff', 'admin', '2026-01-01T00:00:00Z');
		INSERT INTO waiver_pin_rejections (member_id, waiver_id, rejected_at, detail)
		VALUES ('m-1', 'w-1', '2026-01-01T00:00:00Z', 'duplicate');
	`); err != nil {
		t.Fatalf("seed pre-023: %v", err)
	}
	s.Close()

	s, err = OpenSQLite(path)
	if err != nil {
		t.Fatalf("OpenSQLite (runs 023): %v", err)
	}
	defer s.Close()

	m, err := s.GetByID(ctx, "m-1")
	if err != nil {
		t.Fatalf("member lost: %v", err)
	}
	if m.FirstName != "Ada" || m.UnifiUserID != "u-1" || m.PersonalEmail != "ada@example.org" {
		t.Errorf("member corrupted: %+v", m)
	}
	statuses, err := s.ListMemberStatus(ctx)
	if err != nil || !statuses["m-1"].UnifiExists || statuses["m-1"].WixOrderStatus != "ACTIVE" {
		t.Errorf("member_status = %+v, err=%v", statuses, err)
	}
	unmatched, err := s.ListUnmatched(ctx)
	if err != nil || len(unmatched) != 1 || unmatched[0].Source != "unifi" {
		t.Errorf("unmatched = %+v, err=%v; want only unifi entry", unmatched, err)
	}
	var dismissedGoogle, dismissedWix int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dismissed_entries WHERE source = 'google'`).Scan(&dismissedGoogle); err != nil || dismissedGoogle != 0 {
		t.Errorf("dismissed google = %d (err=%v), want 0", dismissedGoogle, err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dismissed_entries WHERE source = 'wix'`).Scan(&dismissedWix); err != nil || dismissedWix != 1 {
		t.Errorf("dismissed wix = %d (err=%v), want 1", dismissedWix, err)
	}
	runs, err := s.ListReconcileRuns(ctx, 10)
	if err != nil || len(runs) != 1 || runs[0].Entitled != 10 {
		t.Errorf("runs = %+v, err=%v", runs, err)
	}
	actions, err := s.ListPlanActions(ctx, runs[0].ID)
	if err != nil || len(actions) != 1 || actions[0].Type != "resend_welcome" {
		t.Errorf("historical planned_actions = %+v, err=%v", actions, err)
	}
	audits, err := s.ListAuditEntries(ctx, 10)
	if err != nil || len(audits) != 1 || audits[0].Action != "member.resend_welcome" {
		t.Errorf("historical audit_log = %+v, err=%v", audits, err)
	}
	if links, err := s.ListWaiverLinks(ctx); err != nil || len(links) != 1 {
		t.Errorf("waiver_links = %+v, err=%v", links, err)
	}
	if ex, err := s.ListWaiverExemptions(ctx); err != nil || len(ex) != 1 {
		t.Errorf("waiver_exemptions = %+v, err=%v", ex, err)
	}
	if rej, err := s.ListWaiverPINRejections(ctx); err != nil || len(rej) != 1 {
		t.Errorf("waiver_pin_rejections = %+v, err=%v", rej, err)
	}
}

func TestSQLite_TempStoreIsMemory(t *testing.T) {
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer s.Close()

	var tempStore int
	if err := s.db.QueryRowContext(context.Background(), `PRAGMA temp_store`).Scan(&tempStore); err != nil {
		t.Fatalf("PRAGMA temp_store: %v", err)
	}
	if tempStore != 2 { // 2 = MEMORY
		t.Errorf("PRAGMA temp_store = %d, want 2 (MEMORY)", tempStore)
	}
}

func TestSQLite_WaiverPromptsRoundTripAndPreserve(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	p := domain.WaiverPrompt{
		WaiverID:          "w-1",
		Status:            domain.WaiverPromptNotified,
		DiscordChannelID:  "ch-1",
		DiscordMessageID:  "msg-1",
		SuggestedMemberID: "m-sponsor",
		MatchKind:         domain.WaiverSuggestFamilyAddress,
		CreatedAt:         now,
	}
	if err := s.UpsertWaiverPrompt(ctx, p); err != nil {
		t.Fatalf("UpsertWaiverPrompt: %v", err)
	}

	// Updating status to dismissed preserves message/suggested ids when left empty.
	actedAt := now.Add(5 * time.Minute)
	if err := s.UpsertWaiverPrompt(ctx, domain.WaiverPrompt{
		WaiverID: "w-1",
		Status:   domain.WaiverPromptDismissed,
		ActedBy:  "discord:alice (1)",
		ActedAt:  actedAt,
	}); err != nil {
		t.Fatalf("UpsertWaiverPrompt update: %v", err)
	}

	got, err := s.ListWaiverPrompts(ctx)
	if err != nil {
		t.Fatalf("ListWaiverPrompts: %v", err)
	}
	wp, ok := got["w-1"]
	if !ok {
		t.Fatalf("missing w-1 in %+v", got)
	}
	if wp.Status != domain.WaiverPromptDismissed || wp.DiscordChannelID != "ch-1" ||
		wp.DiscordMessageID != "msg-1" || wp.SuggestedMemberID != "m-sponsor" ||
		wp.MatchKind != domain.WaiverSuggestFamilyAddress || wp.ActedBy != "discord:alice (1)" ||
		!wp.ActedAt.Equal(actedAt) {
		t.Errorf("round-trip mismatch: %+v", wp)
	}
}

func TestSQLite_Migration024BaselinesExistingWaivers(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pre024.db")
	// Apply all migrations up through 023, insert an existing waiver, then re-open
	// via OpenSQLite to verify 024 baselines it.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	sub := fstest.MapFS{}
	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() >= "024_" {
			continue
		}
		b, err := fs.ReadFile(migrationFS, "migrations/"+e.Name())
		if err != nil {
			t.Fatal(err)
		}
		sub["migrations/"+e.Name()] = &fstest.MapFile{Data: b}
	}
	pre := &SQLite{db: db}
	if err := pre.migrate(ctx, sub); err != nil {
		t.Fatalf("pre-024 migrate: %v", err)
	}
	if err := pre.SaveWaivers(ctx, domain.WaiverSnapshot{
		PulledAt: time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC),
		Waivers:  []domain.Waiver{{ID: "w-old", SignedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), FirstName: "Old", LastName: "Guest", Age: domain.WaiverAgeAdult}},
	}); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s, err := OpenSQLite(path)
	if err != nil {
		t.Fatalf("OpenSQLite (runs 024): %v", err)
	}
	defer s.Close()
	prompts, err := s.ListWaiverPrompts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if prompts["w-old"].Status != domain.WaiverPromptBaselined {
		t.Errorf("w-old prompt = %+v, want baselined", prompts["w-old"])
	}
}
