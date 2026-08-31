-- error_detail carries the human-readable error messages a pass recorded
-- (newline-separated), alongside the count already in reconcile_runs.errors —
-- without this, the only place an error's actual text ever went was slog, which
-- isn't visible from the dashboard (issue #51).
ALTER TABLE reconcile_runs ADD COLUMN error_detail TEXT NOT NULL DEFAULT '';
