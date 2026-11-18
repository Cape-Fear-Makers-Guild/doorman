-- A member's role ("Wired Wizards Mentor", "Intern") now comes from their
-- UniFi Access user groups, refreshed every sync pass with the rest of the
-- cached cross-system status, rather than being typed in on the dashboard.
-- members.role (013) is dropped; member_status.unifi_role replaces it.
ALTER TABLE members DROP COLUMN role;
ALTER TABLE member_status ADD COLUMN unifi_role TEXT NOT NULL DEFAULT '';
