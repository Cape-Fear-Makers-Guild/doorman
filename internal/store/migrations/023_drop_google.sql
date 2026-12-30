-- Strip Google Workspace account management and welcome email columns/rows.
-- Historical audit_log and planned_actions rows are left intact.

DROP INDEX IF EXISTS idx_members_google_email;
ALTER TABLE members DROP COLUMN google_email;
ALTER TABLE members DROP COLUMN google_user_id;
ALTER TABLE members DROP COLUMN google_from_role;
ALTER TABLE members DROP COLUMN welcome_sent;

ALTER TABLE member_status DROP COLUMN google_exists;
ALTER TABLE member_status DROP COLUMN google_suspended;

ALTER TABLE reconcile_runs DROP COLUMN welcome_sent;

DELETE FROM unmatched_entries WHERE source = 'google';
DELETE FROM dismissed_entries WHERE source = 'google';
