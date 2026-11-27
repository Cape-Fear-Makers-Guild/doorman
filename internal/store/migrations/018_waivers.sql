-- Signed waivers from WaiverForever (issue #4; docs/plans/waivers.md).
--
-- waivers is the last good pull of approved waivers, replaced wholesale by a
-- pass whose pull succeeded (and wasn't withheld as suspiciously short). It
-- keeps only what matching and the dashboard need: the PIN, date of birth,
-- and address are never stored. age is decided at pull time from the DOB:
-- 'adult' (18 or older when signed), 'minor', or 'unknown' (no readable DOB).
-- minors is a JSON array of {"name": "<first last>", "adult": bool}, where
-- adult means the minor has turned 18 since (as of the pull).
CREATE TABLE IF NOT EXISTS waivers (
    id          TEXT PRIMARY KEY,
    tracking_id TEXT NOT NULL DEFAULT '',
    signed_at   TEXT NOT NULL,
    first_name  TEXT NOT NULL DEFAULT '',
    last_name   TEXT NOT NULL DEFAULT '',
    email       TEXT NOT NULL DEFAULT '', -- trimmed, lowercased
    minors      TEXT NOT NULL DEFAULT '[]',
    age         TEXT NOT NULL,
    pin_ok      INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_waivers_email ON waivers (email);

-- waiver_pull records the last good pull, so "no waivers" and "never pulled"
-- (first boot, bad key) can be told apart. One row at most.
CREATE TABLE IF NOT EXISTS waiver_pull (
    id         INTEGER PRIMARY KEY CHECK (id = 1),
    pulled_at  TEXT NOT NULL,
    count      INTEGER NOT NULL
);

-- waiver_links ties a member to a waiver by hand, as its signer (minor_name
-- '') or as a minor listed on it. A manual link wins over email matching.
CREATE TABLE IF NOT EXISTS waiver_links (
    member_id  TEXT NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    waiver_id  TEXT NOT NULL,
    minor_name TEXT NOT NULL DEFAULT '',
    linked_by  TEXT NOT NULL DEFAULT '',
    linked_at  TEXT NOT NULL,
    PRIMARY KEY (member_id, waiver_id)
);

-- waiver_exemptions excuses a member from the waiver requirement.
CREATE TABLE IF NOT EXISTS waiver_exemptions (
    member_id   TEXT PRIMARY KEY REFERENCES members(id) ON DELETE CASCADE,
    reason      TEXT NOT NULL,
    exempted_by TEXT NOT NULL DEFAULT '',
    exempted_at TEXT NOT NULL
);

-- waiver_suggestions are the last pass's name and address matches for the
-- Links page, rebuilt every pass: ids and a score only, never an address.
-- kind is 'name' (signer or minor_name looks like member_id) or 'family'
-- (the signer's address matches member_id's, a sponsor).
CREATE TABLE IF NOT EXISTS waiver_suggestions (
    waiver_id  TEXT NOT NULL,
    minor_name TEXT NOT NULL DEFAULT '',
    member_id  TEXT NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    kind       TEXT NOT NULL,
    score      REAL NOT NULL DEFAULT 0,
    PRIMARY KEY (waiver_id, minor_name, member_id, kind)
);

-- Each member's waiver match, refreshed every pass with the rest of the
-- cached status. waiver_state is '' when waivers aren't configured or have
-- never been pulled; otherwise see domain.WaiverState*.
ALTER TABLE member_status ADD COLUMN waiver_state     TEXT NOT NULL DEFAULT '';
ALTER TABLE member_status ADD COLUMN waiver_id        TEXT NOT NULL DEFAULT '';
ALTER TABLE member_status ADD COLUMN waiver_signed_at TEXT;
ALTER TABLE member_status ADD COLUMN waiver_via       TEXT NOT NULL DEFAULT '';
