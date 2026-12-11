-- The member detail page's Activity section lists a member's audit_log rows
-- (ListAuditEntriesForTargets: target_id IN (member id, Wix/Google/UniFi
-- ids), newest first). (target_id, id) serves both the filter and the order.
CREATE INDEX IF NOT EXISTS idx_audit_log_target ON audit_log(target_id, id);
