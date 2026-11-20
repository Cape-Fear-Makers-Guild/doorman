-- outcome and error record what an applied pass did with each planned action
-- (issue #148): outcome is applied, failed, or not_attempted, and error the
-- error text it recorded. Both are '' on a read-only pass, and on rows saved
-- before this migration, whose outcome is unknown.
ALTER TABLE planned_actions ADD COLUMN outcome TEXT NOT NULL DEFAULT '';
ALTER TABLE planned_actions ADD COLUMN error TEXT NOT NULL DEFAULT '';
