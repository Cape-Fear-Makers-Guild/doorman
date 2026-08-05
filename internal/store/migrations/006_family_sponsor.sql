-- Family-plan dependents (issue #57): a member row with managed_by='family' has
-- no wix_member_id of its own — its entitlement rides on sponsor_id, the
-- Member.ID of the ManagedByWix sponsor whose Wix order actually pays for
-- access. Empty ('') for every other member, same nullable-as-empty-string
-- convention as wix_member_id.
ALTER TABLE members ADD COLUMN sponsor_id TEXT NOT NULL DEFAULT '';
