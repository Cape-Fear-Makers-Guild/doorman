-- waiver_suggestions becomes the last pass's list of unmatched waiver entries
-- for the Links page: a waiver whose signer matched no member (minor_name
-- ''), or a minor listed on a valid waiver who covers no member. Each entry
-- has one row with member_id '' and kind 'unmatched', plus one row per
-- suggested member (kind 'name': a near match on the name, score = edit
-- distance). Rebuilt every pass: ids, names already on the waiver, and a
-- score only, never an address. member_id isn't a foreign key, so a
-- suggestion for a since-deleted member just stops being shown. 018's
-- version of the table was never written to.
DROP TABLE IF EXISTS waiver_suggestions;
CREATE TABLE waiver_suggestions (
    waiver_id  TEXT NOT NULL,
    minor_name TEXT NOT NULL DEFAULT '',
    member_id  TEXT NOT NULL DEFAULT '',
    kind       TEXT NOT NULL,
    score      REAL NOT NULL DEFAULT 0,
    PRIMARY KEY (waiver_id, minor_name, member_id, kind)
);
