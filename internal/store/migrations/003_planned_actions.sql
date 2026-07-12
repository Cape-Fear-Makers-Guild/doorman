-- planned_actions records the pending actions a reconcile pass computed: what a
-- full (mutating) reconcile would do, or — for a pass that actually applied — what
-- it did. Rows hang off the reconcile_runs row that produced them, so plan history
-- comes for free: each past pass keeps both its planned actions and whether it was
-- applied (reconcile_runs.dry_run = 0 means applied). Append-only, cascades if a
-- run is ever pruned.
CREATE TABLE IF NOT EXISTS planned_actions (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    reconcile_run_id  INTEGER NOT NULL REFERENCES reconcile_runs(id) ON DELETE CASCADE,
    type              TEXT NOT NULL,  -- provision | reactivate | complete_unifi | deprovision | resend_welcome
    member_id         TEXT NOT NULL DEFAULT '',  -- internal member id ('' for provision, no row yet)
    wix_member_id     TEXT NOT NULL DEFAULT '',  -- set for provision
    label             TEXT NOT NULL DEFAULT '',  -- display name
    email             TEXT NOT NULL DEFAULT '',
    reason            TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_planned_actions_run ON planned_actions(reconcile_run_id);
