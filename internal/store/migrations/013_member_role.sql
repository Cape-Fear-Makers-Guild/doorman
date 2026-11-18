-- role is an operator-set free-text label for a manual or family member
-- (e.g. "Intern", "Wired Wizard mentor"), so out-of-band members can be told
-- apart and grouped on the dashboard. It's display-only: nothing in a sync
-- pass reads it. Empty ('') when unset, same convention as sponsor_id.
ALTER TABLE members ADD COLUMN role TEXT NOT NULL DEFAULT '';
