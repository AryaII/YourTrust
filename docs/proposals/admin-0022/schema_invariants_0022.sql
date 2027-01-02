-- schema_invariants_0022.sql — PROPOSAL by agent a1: assertions for migration 0022, in the style of
-- db/tests/schema_invariants.sql (the owner may append them there). Run after all migrations; rolls back, leaves no data.
-- Usage: psql -v ON_ERROR_STOP=1 -d <db> -f docs/proposals/admin-0022/schema_invariants_0022.sql
\o /dev/null
BEGIN;

CREATE FUNCTION pg_temp.expect_error(label text, stmt text) RETURNS void LANGUAGE plpgsql AS $$
BEGIN
  BEGIN
    EXECUTE stmt;
  EXCEPTION WHEN OTHERS THEN
    IF SQLSTATE NOT LIKE '23%' THEN RAISE; END IF;   -- integrity errors only (23xxx); a typo surfaces as itself
    RETURN;
  END;
  RAISE EXCEPTION 'expected an error but statement succeeded: %', label;
END $$;
CREATE FUNCTION pg_temp.expect(ok boolean, label text) RETURNS void LANGUAGE plpgsql AS $$
BEGIN
  IF ok IS NOT TRUE THEN RAISE EXCEPTION 'assertion failed: %', label; END IF;
END $$;

INSERT INTO users (id, nickname, email) VALUES
  ('01HZZZZZZZZZZZZZZZZZZZA001','root-admin','root@example.com'),
  ('01HZZZZZZZZZZZZZZZZZZZA002','finance-1','fin1@example.com'),
  ('01HZZZZZZZZZZZZZZZZZZZA003','finance-2','fin2@example.com'),
  ('01HZZZZZZZZZZZZZZZZZZZA004','customer','cust@example.com');

-- 1 admin_roles
INSERT INTO admin_roles (user_id, role) VALUES ('01HZZZZZZZZZZZZZZZZZZZA001','superadmin');
INSERT INTO admin_roles (user_id, role, granted_by) VALUES
  ('01HZZZZZZZZZZZZZZZZZZZA002','finance','01HZZZZZZZZZZZZZZZZZZZA001'),
  ('01HZZZZZZZZZZZZZZZZZZZA002','ops','01HZZZZZZZZZZZZZZZZZZZA001'),
  ('01HZZZZZZZZZZZZZZZZZZZA003','finance','01HZZZZZZZZZZZZZZZZZZZA001');
SELECT pg_temp.expect_error('unknown admin role', $$INSERT INTO admin_roles (user_id, role) VALUES ('01HZZZZZZZZZZZZZZZZZZZA004','auditor')$$);
SELECT pg_temp.expect_error('same role twice', $$INSERT INTO admin_roles (user_id, role) VALUES ('01HZZZZZZZZZZZZZZZZZZZA002','finance')$$);
SELECT pg_temp.expect_error('role for a missing user', $$INSERT INTO admin_roles (user_id, role) VALUES ('01HZZZZZZZZZZZZZZZZZZZA999','ops')$$);

-- 2 admin_second_factors
-- updated_at a day back on insert (BEFORE UPDATE triggers do not fire on INSERT), so the touch below is visible
INSERT INTO admin_second_factors (user_id, secret_enc, updated_at) VALUES ('01HZZZZZZZZZZZZZZZZZZZA001', decode(repeat('00', 49), 'hex'), now() - interval '1 day');
SELECT pg_temp.expect_error('sealed secret too short', $$INSERT INTO admin_second_factors (user_id, secret_enc) VALUES ('01HZZZZZZZZZZZZZZZZZZZA002', decode(repeat('00', 20), 'hex'))$$);
SELECT pg_temp.expect_error('negative step', $$UPDATE admin_second_factors SET last_used_step = -1 WHERE user_id = '01HZZZZZZZZZZZZZZZZZZZA001'$$);
SELECT pg_temp.expect_error('second TOTP secret for one admin', $$INSERT INTO admin_second_factors (user_id, secret_enc) VALUES ('01HZZZZZZZZZZZZZZZZZZZA001', decode(repeat('01', 49), 'hex'))$$);
UPDATE admin_second_factors SET last_used_step = 56000000 WHERE user_id = '01HZZZZZZZZZZZZZZZZZZZA001';
SELECT pg_temp.expect((SELECT updated_at > now() - interval '1 hour' FROM admin_second_factors WHERE user_id = '01HZZZZZZZZZZZZZZZZZZZA001'), 'admin_second_factors touch trigger');

-- 3 admin_devices
INSERT INTO admin_devices (id, user_id, token_hash, expires_at) VALUES
  ('01HZZZZZZZZZZZZZZZZZZZD001','01HZZZZZZZZZZZZZZZZZZZA001', sha256('device-one'::bytea), now() + interval '30 days');
SELECT pg_temp.expect_error('hash is not 32 bytes', $$INSERT INTO admin_devices (id, user_id, token_hash, expires_at) VALUES ('01HZZZZZZZZZZZZZZZZZZZD002','01HZZZZZZZZZZZZZZZZZZZA001', '\x00'::bytea, now() + interval '1 day')$$);
SELECT pg_temp.expect_error('same device token twice', $$INSERT INTO admin_devices (id, user_id, token_hash, expires_at) VALUES ('01HZZZZZZZZZZZZZZZZZZZD003','01HZZZZZZZZZZZZZZZZZZZA002', sha256('device-one'::bytea), now() + interval '1 day')$$);
SELECT pg_temp.expect_error('expiry not after creation', $$INSERT INTO admin_devices (id, user_id, token_hash, created_at, expires_at) VALUES ('01HZZZZZZZZZZZZZZZZZZZD004','01HZZZZZZZZZZZZZZZZZZZA001', sha256('device-two'::bytea), now(), now())$$);
SELECT pg_temp.expect_error('revoked before created', $$UPDATE admin_devices SET revoked_at = created_at - interval '1 second' WHERE id = '01HZZZZZZZZZZZZZZZZZZZD001'$$);
UPDATE admin_devices SET revoked_at = now() WHERE id = '01HZZZZZZZZZZZZZZZZZZZD001';

-- 4 ledger_adjustments
INSERT INTO ledger_accounts (id, owner_type, owner_id, kind, balance) VALUES
  ('01HZZZZZZZZZZZZZZZZZZZL101','user','01HZZZZZZZZZZZZZZZZZZZA004','available',0);
INSERT INTO ledger_txns (id, biz_key, biz_type, ref_type, ref_id) VALUES
  ('01HZZZZZZZZZZZZZZZZZZZX101','adjust:01HZZZZZZZZZZZZZZZZZZZJ001:post','adjust','adjustment','01HZZZZZZZZZZZZZZZZZZZJ001'),
  ('01HZZZZZZZZZZZZZZZZZZZX102','adjust:01HZZZZZZZZZZZZZZZZZZZJ002:post','adjust','adjustment','01HZZZZZZZZZZZZZZZZZZZJ002'),
  ('01HZZZZZZZZZZZZZZZZZZZX103','adjust:01HZZZZZZZZZZZZZZZZZZZJ003:post','adjust','adjustment','01HZZZZZZZZZZZZZZZZZZZJ003');   -- unused: the negative cases below
INSERT INTO approval_requests (id, type, target_type, target_id, applicant_id, approver_id, status, reason, expires_at, decided_at) VALUES
  ('01HZZZZZZZZZZZZZZZZZZZP101','adjust','ledger_account','01HZZZZZZZZZZZZZZZZZZZL101','01HZZZZZZZZZZZZZZZZZZZA002',
   '01HZZZZZZZZZZZZZZZZZZZA003','approved','退款单重复扣款，补回 800 积分', now() + interval '72 hours', now());
-- at once (<= threshold): no approval; above it: with the approved approval
INSERT INTO ledger_adjustments (id, account_id, direction, amount, reason, ref_order_kind, ref_order_id, applicant_id, txn_id) VALUES
  ('01HZZZZZZZZZZZZZZZZZZZJ001','01HZZZZZZZZZZZZZZZZZZZL101','credit',300,'充值回调丢失，人工补入 300 积分','topup','01HZZZZZZZZZZZZZZZZZZZO001',
   '01HZZZZZZZZZZZZZZZZZZZA002','01HZZZZZZZZZZZZZZZZZZZX101');
INSERT INTO ledger_adjustments (id, account_id, direction, amount, reason, ref_order_kind, ref_order_id, applicant_id, approval_id, txn_id) VALUES
  ('01HZZZZZZZZZZZZZZZZZZZJ002','01HZZZZZZZZZZZZZZZZZZZL101','credit',800,'退款单重复扣款，补回 800 积分','shop','01HZZZZZZZZZZZZZZZZZZZO002',
   '01HZZZZZZZZZZZZZZZZZZZA002','01HZZZZZZZZZZZZZZZZZZZP101','01HZZZZZZZZZZZZZZZZZZZX102');
SELECT pg_temp.expect_error('amount zero', $$INSERT INTO ledger_adjustments (id, account_id, direction, amount, reason, ref_order_kind, ref_order_id, applicant_id, txn_id) VALUES ('01HZZZZZZZZZZZZZZZZZZZJ003','01HZZZZZZZZZZZZZZZZZZZL101','credit',0,'金额为零的调账不允许','topup','01HZZZZZZZZZZZZZZZZZZZO001','01HZZZZZZZZZZZZZZZZZZZA002','01HZZZZZZZZZZZZZZZZZZZX103')$$);
SELECT pg_temp.expect_error('unknown direction', $$INSERT INTO ledger_adjustments (id, account_id, direction, amount, reason, ref_order_kind, ref_order_id, applicant_id, txn_id) VALUES ('01HZZZZZZZZZZZZZZZZZZZJ003','01HZZZZZZZZZZZZZZZZZZZL101','refund',5,'方向不在枚举里面的调账','topup','01HZZZZZZZZZZZZZZZZZZZO001','01HZZZZZZZZZZZZZZZZZZZA002','01HZZZZZZZZZZZZZZZZZZZX103')$$);
SELECT pg_temp.expect_error('reason under 10 characters', $$INSERT INTO ledger_adjustments (id, account_id, direction, amount, reason, ref_order_kind, ref_order_id, applicant_id, txn_id) VALUES ('01HZZZZZZZZZZZZZZZZZZZJ003','01HZZZZZZZZZZZZZZZZZZZL101','credit',5,'太短','topup','01HZZZZZZZZZZZZZZZZZZZO001','01HZZZZZZZZZZZZZZZZZZZA002','01HZZZZZZZZZZZZZZZZZZZX103')$$);
SELECT pg_temp.expect_error('reason over 500 characters', $$INSERT INTO ledger_adjustments (id, account_id, direction, amount, reason, ref_order_kind, ref_order_id, applicant_id, txn_id) VALUES ('01HZZZZZZZZZZZZZZZZZZZJ003','01HZZZZZZZZZZZZZZZZZZZL101','credit',5,repeat('长',501),'topup','01HZZZZZZZZZZZZZZZZZZZO001','01HZZZZZZZZZZZZZZZZZZZA002','01HZZZZZZZZZZZZZZZZZZZX103')$$);
SELECT pg_temp.expect_error('ticket that does not exist', $$INSERT INTO ledger_adjustments (id, account_id, direction, amount, reason, ref_ticket_id, applicant_id, txn_id) VALUES ('01HZZZZZZZZZZZZZZZZZZZJ003','01HZZZZZZZZZZZZZZZZZZZL101','credit',5,'工单号在工单表里不存在','01HZZZZZZZZZZZZZZZZZZZK999','01HZZZZZZZZZZZZZZZZZZZA002','01HZZZZZZZZZZZZZZZZZZZX103')$$);
SELECT pg_temp.expect_error('no order and no ticket', $$INSERT INTO ledger_adjustments (id, account_id, direction, amount, reason, applicant_id, txn_id) VALUES ('01HZZZZZZZZZZZZZZZZZZZJ003','01HZZZZZZZZZZZZZZZZZZZL101','credit',5,'没有任何订单或工单引用','01HZZZZZZZZZZZZZZZZZZZA002','01HZZZZZZZZZZZZZZZZZZZX103')$$);
SELECT pg_temp.expect_error('order id without its kind', $$INSERT INTO ledger_adjustments (id, account_id, direction, amount, reason, ref_order_id, applicant_id, txn_id) VALUES ('01HZZZZZZZZZZZZZZZZZZZJ003','01HZZZZZZZZZZZZZZZZZZZL101','credit',5,'订单号没有说明是哪种订单','01HZZZZZZZZZZZZZZZZZZZO001','01HZZZZZZZZZZZZZZZZZZZA002','01HZZZZZZZZZZZZZZZZZZZX103')$$);
SELECT pg_temp.expect_error('unknown order kind', $$INSERT INTO ledger_adjustments (id, account_id, direction, amount, reason, ref_order_kind, ref_order_id, applicant_id, txn_id) VALUES ('01HZZZZZZZZZZZZZZZZZZZJ003','01HZZZZZZZZZZZZZZZZZZZL101','credit',5,'订单种类不在枚举里面','bounty','01HZZZZZZZZZZZZZZZZZZZO001','01HZZZZZZZZZZZZZZZZZZZA002','01HZZZZZZZZZZZZZZZZZZZX103')$$);
SELECT pg_temp.expect_error('one txn, two adjustments', $$INSERT INTO ledger_adjustments (id, account_id, direction, amount, reason, ref_order_kind, ref_order_id, applicant_id, txn_id) VALUES ('01HZZZZZZZZZZZZZZZZZZZJ003','01HZZZZZZZZZZZZZZZZZZZL101','credit',5,'同一笔流水第二次登记调账','topup','01HZZZZZZZZZZZZZZZZZZZO001','01HZZZZZZZZZZZZZZZZZZZA002','01HZZZZZZZZZZZZZZZZZZZX101')$$);
SELECT pg_temp.expect_error('one approval posts twice', $$INSERT INTO ledger_adjustments (id, account_id, direction, amount, reason, ref_order_kind, ref_order_id, applicant_id, approval_id, txn_id) VALUES ('01HZZZZZZZZZZZZZZZZZZZJ003','01HZZZZZZZZZZZZZZZZZZZL101','credit',800,'同一个审批第二次入账调账','shop','01HZZZZZZZZZZZZZZZZZZZO002','01HZZZZZZZZZZZZZZZZZZZA002','01HZZZZZZZZZZZZZZZZZZZP101','01HZZZZZZZZZZZZZZZZZZZX103')$$);
SELECT pg_temp.expect_error('missing txn', $$INSERT INTO ledger_adjustments (id, account_id, direction, amount, reason, ref_order_kind, ref_order_id, applicant_id, txn_id) VALUES ('01HZZZZZZZZZZZZZZZZZZZJ003','01HZZZZZZZZZZZZZZZZZZZL101','credit',5,'流水不存在的调账记录','topup','01HZZZZZZZZZZZZZZZZZZZO001','01HZZZZZZZZZZZZZZZZZZZA002','01HZZZZZZZZZZZZZZZZZZZX199')$$);
SELECT pg_temp.expect_error('adjustments are append-only (update)', $$UPDATE ledger_adjustments SET amount = 1 WHERE id = '01HZZZZZZZZZZZZZZZZZZZJ001'$$);
SELECT pg_temp.expect_error('adjustments are append-only (delete)', $$DELETE FROM ledger_adjustments WHERE id = '01HZZZZZZZZZZZZZZZZZZZJ001'$$);

UPDATE approval_requests SET decision_note = 'target_state_changed' WHERE id = '01HZZZZZZZZZZZZZZZZZZZP101';
SELECT pg_temp.expect_error('decision note over 500 characters', $$UPDATE approval_requests SET decision_note = repeat('x', 501) WHERE id = '01HZZZZZZZZZZZZZZZZZZZP101'$$);

-- 5 ledger_freezes
INSERT INTO ledger_freezes (id, user_id, diff_kind, diff_ref, updated_at) VALUES
  ('01HZZZZZZZZZZZZZZZZZZZF001','01HZZZZZZZZZZZZZZZZZZZA004','balance_available','01HZZZZZZZZZZZZZZZZZZZA004', now() - interval '1 day');
SELECT pg_temp.expect_error('second active freeze for one user', $$INSERT INTO ledger_freezes (id, user_id, diff_kind, diff_ref) VALUES ('01HZZZZZZZZZZZZZZZZZZZF002','01HZZZZZZZZZZZZZZZZZZZA004','tip','01HZZZZZZZZZZZZZZZZZZZT001')$$);
SELECT pg_temp.expect_error('global kind is never a freeze', $$INSERT INTO ledger_freezes (id, user_id, diff_kind, diff_ref) VALUES ('01HZZZZZZZZZZZZZZZZZZZF003','01HZZZZZZZZZZZZZZZZZZZA003','total_balance_sum','all')$$);
SELECT pg_temp.expect_error('platform-only kind is never a freeze', $$INSERT INTO ledger_freezes (id, user_id, diff_kind, diff_ref) VALUES ('01HZZZZZZZZZZZZZZZZZZZF003','01HZZZZZZZZZZZZZZZZZZZA003','income_source','01HZZZZZZZZZZZZZZZZZZZX101')$$);
SELECT pg_temp.expect_error('lifted without who and why', $$UPDATE ledger_freezes SET status = 'lifted' WHERE id = '01HZZZZZZZZZZZZZZZZZZZF001'$$);
SELECT pg_temp.expect_error('active with a lifter', $$UPDATE ledger_freezes SET lifted_by = '01HZZZZZZZZZZZZZZZZZZZA002' WHERE id = '01HZZZZZZZZZZZZZZZZZZZF001'$$);
SELECT pg_temp.expect_error('forced while active', $$UPDATE ledger_freezes SET forced = true WHERE id = '01HZZZZZZZZZZZZZZZZZZZF001'$$);
SELECT pg_temp.expect_error('lift reason under 10 characters', $$UPDATE ledger_freezes SET status='lifted', lifted_by='01HZZZZZZZZZZZZZZZZZZZA002', lifted_at=now(), lift_reason='已核对' WHERE id = '01HZZZZZZZZZZZZZZZZZZZF001'$$);
UPDATE ledger_freezes SET status = 'lifted', lifted_by = '01HZZZZZZZZZZZZZZZZZZZA002', lifted_at = now(),
       lift_reason = '已重新对账，差异来自重复回调，已调账修复', version = version + 1
 WHERE id = '01HZZZZZZZZZZZZZZZZZZZF001';
SELECT pg_temp.expect((SELECT updated_at > now() - interval '1 hour' AND version = 2 FROM ledger_freezes WHERE id = '01HZZZZZZZZZZZZZZZZZZZF001'), 'ledger_freezes touch trigger on the lift');
-- after the lift a new difference may freeze the same user again
INSERT INTO ledger_freezes (id, user_id, diff_kind, diff_ref) VALUES
  ('01HZZZZZZZZZZZZZZZZZZZF004','01HZZZZZZZZZZZZZZZZZZZA004','tip_receiver','01HZZZZZZZZZZZZZZZZZZZT001');

-- 6 parameter history
SELECT pg_temp.expect((SELECT count(*) FROM config_params) = 95, 'config_params has 95 rows');
SELECT pg_temp.expect((SELECT value FROM config_params WHERE key = 'auth.admin_refresh_ttl_hours') = '8'::jsonb, 'admin refresh ttl is 8 hours');
SELECT pg_temp.expect(NOT EXISTS (
  SELECT 1 FROM config_params p
   WHERE NOT EXISTS (SELECT 1 FROM config_versions v WHERE v.key = p.key AND v.version = p.version AND v.value = p.value)),
  'every parameter has a history row for its current version and value');
SELECT pg_temp.expect((SELECT count(*) FROM config_versions WHERE id LIKE '01CFV%') = 95, '95 seeded history rows');
SELECT pg_temp.expect(NOT EXISTS (SELECT 1 FROM config_params WHERE description LIKE '%[PROPOSED]%' AND key LIKE 'auth.admin%'), 'admin parameters are decided');
INSERT INTO config_versions (id, key, value, version, reason) VALUES
  ('01HZZZZZZZZZZZZZZZZZZZV101','auth.admin_refresh_ttl_hours','10'::jsonb, 2, '夜班延长到十小时');
SELECT pg_temp.expect_error('reason under 5 characters', $$INSERT INTO config_versions (id, key, value, version, reason) VALUES ('01HZZZZZZZZZZZZZZZZZZZV102','auth.admin_refresh_ttl_hours','9'::jsonb, 3, '改')$$);
SELECT pg_temp.expect_error('history stays append-only', $$DELETE FROM config_versions WHERE id = '01CFV000000000000000000095'$$);
SELECT pg_temp.expect_error('history stays append-only (update)', $$UPDATE config_versions SET reason = '事后补写的原因' WHERE id = '01CFV000000000000000000086'$$);

ROLLBACK;
\o
\echo schema_invariants_0022: all assertions passed
