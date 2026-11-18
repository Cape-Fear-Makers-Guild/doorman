-- google_from_role marks a role member (managed_by='unifi', created from a
-- UniFi user group carrying the base access policy) whose Google account is
-- held open by a role listed in UNIFI_GOOGLE_ROLES. Losing every such role
-- suspends the account and clears the flag. 0 for everyone else.
ALTER TABLE members ADD COLUMN google_from_role INTEGER NOT NULL DEFAULT 0;
