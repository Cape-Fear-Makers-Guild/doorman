-- failed marks a pass that couldn't run at all (e.g. the Wix read failed). Such
-- passes used to leave no row, so a Wix outage was invisible in run history and
-- couldn't be compared against by the next pass's Discord report (issue #118).
ALTER TABLE reconcile_runs ADD COLUMN failed INTEGER NOT NULL DEFAULT 0;
-- wix_subscription_id lets a recorded action deep-link to the member's Wix
-- subscription (see domain.WixSubscriptionURL), including actions reported as
-- "no longer pending" from an earlier pass's plan.
ALTER TABLE planned_actions ADD COLUMN wix_subscription_id TEXT NOT NULL DEFAULT '';
