-- 0022_admin_foundation.down.sql — 回滚 0022（开发和测试环境使用）
-- Drafted by agent a1 and proven on a scratch schema (#309); moved here unchanged by the owner (contract 50).

-- config_versions is append-only (trg_config_versions_append_only rejects DELETE, note 1 of #303), so the trigger is
-- disabled around the delete, as 0002's down migration does. Removed: the back-filled version-1 rows of 0022 (by id)
-- and every version of the parameter 0022 adds (a version > 1 may exist once FR-AD-7 is built).
ALTER TABLE config_versions DISABLE TRIGGER trg_config_versions_append_only;
DELETE FROM config_versions
 WHERE id IN ('01CFV000000000000000000086','01CFV000000000000000000087','01CFV000000000000000000088',
              '01CFV000000000000000000089','01CFV000000000000000000090','01CFV000000000000000000091',
              '01CFV000000000000000000092','01CFV000000000000000000093','01CFV000000000000000000094',
              '01CFV000000000000000000095')
    OR key = 'auth.admin_refresh_ttl_hours';
ALTER TABLE config_versions ENABLE TRIGGER trg_config_versions_append_only;
ALTER TABLE config_versions DROP COLUMN IF EXISTS reason;

DELETE FROM config_params WHERE id = '01CFG000000000000000000095';
UPDATE config_params SET description = '[PROPOSED] 后台受信任设备有效期；规格未写'
 WHERE id = '01CFG000000000000000000079';

ALTER TABLE approval_requests DROP COLUMN IF EXISTS decision_note;

DROP TABLE IF EXISTS ledger_freezes;
DROP TABLE IF EXISTS ledger_adjustments;
DROP TABLE IF EXISTS admin_devices;
DROP TABLE IF EXISTS admin_second_factors;
DROP TABLE IF EXISTS admin_roles;
