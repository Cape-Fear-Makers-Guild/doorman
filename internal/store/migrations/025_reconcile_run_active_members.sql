-- active_members is the total number of active/entitled people a pass saw:
-- Wix subscribers, family dependents of entitled sponsors, UniFi role members,
-- and active manual members (including entitled Wix buyers / unclaimed role
-- users not yet provisioned, with no double-counting).
ALTER TABLE reconcile_runs ADD COLUMN active_members INTEGER NOT NULL DEFAULT 0;
