-- Door PINs from waivers (docs/plans/waivers.md, step 4).
--
-- waiver_pin_rejections remembers each waiver whose PIN UniFi refused for a
-- member (on our console, that's what a PIN another user already has gets),
-- so the pass flags it (waiver_pin_unusable) instead of trying it again
-- every pass. A newer waiver's PIN is tried as usual. detail is the
-- console's error code and message: never the PIN.
CREATE TABLE IF NOT EXISTS waiver_pin_rejections (
    member_id   TEXT NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    waiver_id   TEXT NOT NULL,
    rejected_at TEXT NOT NULL,
    detail      TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (member_id, waiver_id)
);

-- withheld_pins is how many PINs the PIN guard withheld on a pass, like
-- withheld_creations and withheld_suspensions.
ALTER TABLE reconcile_runs ADD COLUMN withheld_pins INTEGER NOT NULL DEFAULT 0;
