-- Give unmatched entries an identity of their own, so an operator can link a
-- pre-existing Google/UniFi account into a member row instead of having doorman
-- create a duplicate. external_id is the id in the entry's own system (Wix member
-- id, Google Directory user id, UniFi user id); the names let a link build the
-- member row without a fresh Wix/Google lookup.
--
-- No backfill: unmatched_entries is deleted and reinserted wholesale by every
-- reconcile pass, so the next snapshot populates these.
ALTER TABLE unmatched_entries ADD COLUMN external_id TEXT NOT NULL DEFAULT '';
ALTER TABLE unmatched_entries ADD COLUMN first_name  TEXT NOT NULL DEFAULT '';
ALTER TABLE unmatched_entries ADD COLUMN last_name   TEXT NOT NULL DEFAULT '';
