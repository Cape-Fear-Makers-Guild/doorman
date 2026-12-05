-- role_only is how many people a pass found entitled only by a UniFi role
-- (interns, mentors, and other user-group members with no Wix order or
-- sponsor), so the overview can show them beside the Wix-entitled count.
ALTER TABLE reconcile_runs ADD COLUMN role_only INTEGER NOT NULL DEFAULT 0;
