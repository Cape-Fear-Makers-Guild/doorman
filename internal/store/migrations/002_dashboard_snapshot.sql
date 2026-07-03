-- Dashboard snapshot cache: read-only cross-system status, rebuilt wholesale on
-- every reconcile pass. The web dashboard reads only these tables (plus members)
-- and never calls Wix/Google/UniFi itself.

-- member_status is 1:1 with members: the latest known live status for each
-- correlated person. Replaced (INSERT OR REPLACE) per member every pass.
CREATE TABLE IF NOT EXISTS member_status (
    member_id           TEXT PRIMARY KEY REFERENCES members(id) ON DELETE CASCADE,
    wix_order_status     TEXT NOT NULL DEFAULT '',
    wix_plan_name        TEXT NOT NULL DEFAULT '',
    wix_end_date         TEXT,
    wix_entitled         INTEGER NOT NULL DEFAULT 0,
    google_exists        INTEGER NOT NULL DEFAULT 0,
    google_suspended     INTEGER NOT NULL DEFAULT 0,
    unifi_exists         INTEGER NOT NULL DEFAULT 0,
    unifi_status          TEXT NOT NULL DEFAULT '',
    unifi_has_pin         INTEGER NOT NULL DEFAULT 0,
    unifi_has_nfc         INTEGER NOT NULL DEFAULT 0,
    unifi_has_touchpass   INTEGER NOT NULL DEFAULT 0,
    unifi_has_policy      INTEGER NOT NULL DEFAULT 0,
    problems              TEXT NOT NULL DEFAULT '', -- comma-separated problem codes
    snapshot_at            TEXT NOT NULL
);

-- unmatched_entries holds entries found on the Wix/Google/UniFi side that have no
-- corresponding members row at all (orphans, or not-yet-provisioned entitlements).
-- Fully replaced (delete + reinsert) every pass.
CREATE TABLE IF NOT EXISTS unmatched_entries (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    source       TEXT NOT NULL,  -- 'wix' | 'google' | 'unifi'
    problem      TEXT NOT NULL,  -- e.g. 'entitled_not_provisioned', 'orphan_active_door'
    label        TEXT NOT NULL,
    email        TEXT NOT NULL DEFAULT '',
    detail       TEXT NOT NULL DEFAULT '',
    snapshot_at  TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_unmatched_entries_snapshot_at ON unmatched_entries(snapshot_at);

-- reconcile_runs is an append-only history of each reconcile pass, driving the
-- dashboard's health/history view.
CREATE TABLE IF NOT EXISTS reconcile_runs (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    started_at   TEXT NOT NULL,
    duration_ms  INTEGER NOT NULL,
    entitled     INTEGER NOT NULL,
    provisioned  INTEGER NOT NULL,
    reactivated  INTEGER NOT NULL,
    suspended    INTEGER NOT NULL,
    welcome_sent INTEGER NOT NULL,
    errors       INTEGER NOT NULL,
    dry_run      INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_reconcile_runs_started_at ON reconcile_runs(started_at);
