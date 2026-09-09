-- Supersedes 009_wix_order_id.sql's wix_order_id column: that column was
-- populated from a Wix order's own "id", but manage.wix.com's per-member Wix
-- deep link (issue #64) turns out to be keyed on the order's separate
-- "subscriptionId" instead (an order's own id never resolves there). Rather
-- than rewrite 009 in place — which would silently no-op on any database that
-- already recorded it as applied — this adds the correctly-sourced column
-- alongside it. wix_order_id is no longer read or written by the app; it's
-- left in place rather than dropped (SQLite's column-drop support is a poor
-- fit for a one-off cleanup like this).
ALTER TABLE member_status ADD COLUMN wix_subscription_id TEXT NOT NULL DEFAULT '';
