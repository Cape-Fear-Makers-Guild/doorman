-- Some deployments' members table predates this migration set and still
-- carries a legacy UNIQUE on google_email (and wix_member_id) from before
-- doorman tracked schema changes here. google_email is NOT NULL with no
-- NULL sentinel for "no Google account" -- a name-match /links proposal
-- with only a UniFi side (see internal/link) leaves it "" -- so that
-- legacy UNIQUE rejects the second such member with
-- "UNIQUE constraint failed: members.google_email" the moment two of them
-- are linked. SQLite has no ALTER TABLE ... DROP CONSTRAINT, so dropping it
-- means rebuilding the table: recreate it exactly as 001_initial.sql
-- defines it (no UNIQUE, same plain indexes), copy every row across, then
-- swap it in.
--
-- Child tables reference members(id) with ON DELETE CASCADE
-- (member_status here; waivers and more were added later). With foreign
-- keys on, the DROP TABLE members below would cascade and empty them. The
-- swap is safe only because the migration runner (SQLite.migrate) turns
-- foreign keys OFF for every migration and runs PRAGMA foreign_key_check
-- before committing. Don't add PRAGMA foreign_keys here or to any other
-- table rebuild: SQLite ignores it inside the runner's transaction.
--
-- A freshly-created database never had the legacy UNIQUE in the first
-- place, so this is a no-op rebuild for it: same columns, same indexes,
-- same rows.

CREATE TABLE members_new (
    id             TEXT PRIMARY KEY,
    wix_member_id  TEXT,
    google_email   TEXT NOT NULL,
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

INSERT INTO members_new (
    id, wix_member_id, google_email, google_user_id, unifi_user_id,
    first_name, last_name, personal_email, plan_name, managed_by, status,
    welcome_sent, created_at, updated_at
)
SELECT
    id, wix_member_id, google_email, google_user_id, unifi_user_id,
    first_name, last_name, personal_email, plan_name, managed_by, status,
    welcome_sent, created_at, updated_at
FROM members;

DROP TABLE members;
ALTER TABLE members_new RENAME TO members;

CREATE INDEX IF NOT EXISTS idx_members_wix_member_id ON members (wix_member_id);
CREATE INDEX IF NOT EXISTS idx_members_google_email  ON members (google_email);
CREATE INDEX IF NOT EXISTS idx_members_managed_by    ON members (managed_by, status);
