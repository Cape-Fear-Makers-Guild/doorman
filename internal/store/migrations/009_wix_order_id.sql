-- wix_order_id caches the Wix Pricing Plans order id backing a member's
-- wix_order_status (own order, or a family row's sponsor's order), so the web
-- dashboard can deep-link a member's Wix subscription (issue #64) without a
-- live Wix API call. Empty for manual members and anyone with no order.
ALTER TABLE member_status ADD COLUMN wix_order_id TEXT NOT NULL DEFAULT '';
