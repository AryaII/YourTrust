-- 0002_seed_config.down.sql — 删除种子数据（只删本文件插入的行；运行时新增的参数和账户不动）
DELETE FROM ledger_accounts WHERE id IN ('01ACC000000000000000000001','01ACC000000000000000000002','01ACC000000000000000000003');
DELETE FROM shop_items WHERE id IN ('01SHP000000000000000000001','01SHP000000000000000000002','01SHP000000000000000000003');
-- config_versions 是只追加表（触发器禁止 DELETE），回滚时临时关闭触发器
ALTER TABLE config_versions DISABLE TRIGGER trg_config_versions_append_only;
DELETE FROM config_versions WHERE id LIKE '01CFV%';
ALTER TABLE config_versions ENABLE TRIGGER trg_config_versions_append_only;
DELETE FROM config_params WHERE id LIKE '01CFG%';
