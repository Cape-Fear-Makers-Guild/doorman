-- audit_log records who performed a web-dashboard mutation, what it was, and
-- when. One row per successful mutation (create/edit/deprovision/reactivate/
-- delete/resend-welcome, link apply, reconcile trigger) — see internal/web's
-- recordAudit. Append-only; unlike planned_actions this is never pruned, since
-- it's a sparse, human-triggered trail meant to persist rather than a
-- per-pass cache.
CREATE TABLE IF NOT EXISTS audit_log (
    id        INTEGER PRIMARY KEY AUTOINCREMENT,
    at        TEXT NOT NULL,
    actor     TEXT NOT NULL DEFAULT '',
    action    TEXT NOT NULL,
    target_id TEXT NOT NULL DEFAULT '',
    detail    TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_audit_log_at ON audit_log(at);
