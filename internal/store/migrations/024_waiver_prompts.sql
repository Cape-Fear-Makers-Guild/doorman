-- Tracks Discord prompts and dismissals for unmatched waivers (both family-link
-- suggestions and existing-member name/email mismatch alerts).
-- Waivers already present when this migration runs are baselined so first deploy
-- never floods the ops channel with historical visitor/guest waivers.
CREATE TABLE waiver_prompts (
    waiver_id           TEXT PRIMARY KEY,
    status              TEXT NOT NULL, -- 'baselined' | 'notified' | 'dismissed' | 'linked'
    discord_channel_id  TEXT NOT NULL DEFAULT '',
    discord_message_id  TEXT NOT NULL DEFAULT '',
    suggested_member_id TEXT NOT NULL DEFAULT '',
    match_kind          TEXT NOT NULL DEFAULT '',
    acted_by            TEXT NOT NULL DEFAULT '',
    acted_at            TEXT NOT NULL DEFAULT '',
    created_at          TEXT NOT NULL
);

INSERT OR IGNORE INTO waiver_prompts (waiver_id, status, created_at)
SELECT id, 'baselined', COALESCE(NULLIF(signed_at, ''), datetime('now'))
FROM waivers;
