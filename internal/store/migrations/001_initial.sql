CREATE TABLE IF NOT EXISTS members (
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

CREATE INDEX IF NOT EXISTS idx_members_wix_member_id ON members (wix_member_id);
CREATE INDEX IF NOT EXISTS idx_members_google_email  ON members (google_email);
CREATE INDEX IF NOT EXISTS idx_members_managed_by    ON members (managed_by, status);
