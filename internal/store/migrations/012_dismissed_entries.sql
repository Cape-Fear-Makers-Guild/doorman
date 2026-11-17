-- dismissed_entries hides an unmatched entry from the Problems page and the
-- Overview/Discord counts without touching Wix, Google, UniFi, or members.
-- unmatched_entries is rebuilt wholesale every pass, so the dismissal lives
-- here, keyed the same way an entry is identified. Keying on problem means a
-- dismissal stops matching once the entry's problem changes (e.g. a canceled
-- subscriber re-subscribes). SaveSnapshot prunes rows that no longer match any
-- current entry. Only some problem codes may be dismissed; see
-- domain.CanDismissUnmatched.
CREATE TABLE IF NOT EXISTS dismissed_entries (
    source       TEXT NOT NULL,
    external_id  TEXT NOT NULL,
    problem      TEXT NOT NULL,
    dismissed_at TEXT NOT NULL,
    PRIMARY KEY (source, external_id, problem)
);
