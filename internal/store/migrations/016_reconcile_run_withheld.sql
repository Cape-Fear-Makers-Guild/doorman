-- withheld_creations and withheld_suspensions are how many creations and
-- suspensions a safety guard withheld in the pass (0 when it didn't fire), so
-- the dashboard can offer a person the override for exactly that many
-- (issue #114).
ALTER TABLE reconcile_runs ADD COLUMN withheld_creations INTEGER NOT NULL DEFAULT 0;
ALTER TABLE reconcile_runs ADD COLUMN withheld_suspensions INTEGER NOT NULL DEFAULT 0;
