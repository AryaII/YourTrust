-- schema_invariants.sql — 契约验收：用 psql 跑，任何一条断言不成立会直接报错退出。
-- 用法：psql -v ON_ERROR_STOP=1 -d <库> -f db/tests/schema_invariants.sql   （库需已执行 0001/0002，跑完会回滚，不留数据）
\o /dev/null
BEGIN;

CREATE TEMP TABLE _expect_fail(name text, ok boolean);
CREATE FUNCTION pg_temp.expect_error(label text, stmt text) RETURNS void LANGUAGE plpgsql AS $$
BEGIN
  BEGIN
    EXECUTE stmt;
  EXCEPTION WHEN OTHERS THEN
    IF SQLSTATE NOT LIKE '23%' THEN RAISE; END IF;   -- 只接受完整性约束类错误（23xxx），语法/列名写错会直接暴露
    INSERT INTO _expect_fail VALUES (label, true);
    RETURN;
  END;
  RAISE EXCEPTION 'expected an error but statement succeeded: %', label;
END $$;

INSERT INTO users (id, nickname, email) VALUES
  ('01HZZZZZZZZZZZZZZZZZZZ0001','alice','a@example.com'),
  ('01HZZZZZZZZZZZZZZZZZZZ0002','bob','b@example.com');
INSERT INTO users (id, nickname, kind) VALUES ('01HZZZZZZZZZZZZZZZZZZZ0003','utrust-ai','ai');

-- 1 用户约束
SELECT pg_temp.expect_error('duplicate nickname ignoring case', $$INSERT INTO users (id,nickname,email) VALUES ('01HZZZZZZZZZZZZZZZZZZZ0009','ALICE','z@example.com')$$);
SELECT pg_temp.expect_error('human without contact', $$INSERT INTO users (id,nickname) VALUES ('01HZZZZZZZZZZZZZZZZZZZ0008','nobody')$$);
SELECT pg_temp.expect_error('ai cannot be reviewer', $$UPDATE users SET is_reviewer = true WHERE id = '01HZZZZZZZZZZZZZZZZZZZ0003'$$);
SELECT pg_temp.expect_error('arbitrator must be reviewer', $$UPDATE users SET is_arbitrator = true WHERE id = '01HZZZZZZZZZZZZZZZZZZZ0001'$$);

-- 2 说法、绑定、投票
INSERT INTO claims (id,title,domain,creator_id) VALUES ('01HZZZZZZZZZZZZZZZZZZC0001','某某说法的标题','health','01HZZZZZZZZZZZZZZZZZZZ0001');
SELECT pg_temp.expect_error('claim title too short', $$INSERT INTO claims (id,title,domain,creator_id) VALUES ('01HZZZZZZZZZZZZZZZZZZC0002','短','health','01HZZZZZZZZZZZZZZZZZZZ0001')$$);
SELECT pg_temp.expect_error('claim bad domain', $$INSERT INTO claims (id,title,domain,creator_id) VALUES ('01HZZZZZZZZZZZZZZZZZZC0003','合法长度的标题','sports','01HZZZZZZZZZZZZZZZZZZZ0001')$$);
SELECT pg_temp.expect_error('provisional without verdict', $$UPDATE claims SET verdict_state='provisional' WHERE id='01HZZZZZZZZZZZZZZZZZZC0001'$$);
INSERT INTO claim_sources (id,claim_id,url_hash,url,bound_by) VALUES ('01HZZZZZZZZZZZZZZZZZZS0001','01HZZZZZZZZZZZZZZZZZZC0001',repeat('a',64),'https://example.com/x','01HZZZZZZZZZZZZZZZZZZZ0001');
SELECT pg_temp.expect_error('duplicate (url_hash, claim)', $$INSERT INTO claim_sources (id,claim_id,url_hash,url,bound_by) VALUES ('01HZZZZZZZZZZZZZZZZZZS0002','01HZZZZZZZZZZZZZZZZZZC0001',repeat('a',64),'https://example.com/x','01HZZZZZZZZZZZZZZZZZZZ0001')$$);
INSERT INTO votes (id,claim_id,user_id,kind,value) VALUES ('01HZZZZZZZZZZZZZZZZZZV0001','01HZZZZZZZZZZZZZZZZZZC0001','01HZZZZZZZZZZZZZZZZZZZ0002','credibility','credible');
SELECT pg_temp.expect_error('one credibility vote per user', $$INSERT INTO votes (id,claim_id,user_id,kind,value) VALUES ('01HZZZZZZZZZZZZZZZZZZV0002','01HZZZZZZZZZZZZZZZZZZC0001','01HZZZZZZZZZZZZZZZZZZZ0002','credibility','not_credible')$$);
SELECT pg_temp.expect_error('like with wrong value', $$INSERT INTO votes (id,claim_id,user_id,kind,value) VALUES ('01HZZZZZZZZZZZZZZZZZZV0003','01HZZZZZZZZZZZZZZZZZZC0001','01HZZZZZZZZZZZZZZZZZZZ0001','like','credible')$$);

-- 3 证据必须有来源或材料；不能打赏自己
SELECT pg_temp.expect_error('evidence without source or material', $$INSERT INTO evidences (id,claim_id,author_id,stance,body) VALUES ('01HZZZZZZZZZZZZZZZZZZE0001','01HZZZZZZZZZZZZZZZZZZC0001','01HZZZZZZZZZZZZZZZZZZZ0001','support','只有文字没有来源')$$);
INSERT INTO evidences (id,claim_id,author_id,stance,body,source_url) VALUES ('01HZZZZZZZZZZZZZZZZZZE0002','01HZZZZZZZZZZZZZZZZZZC0001','01HZZZZZZZZZZZZZZZZZZZ0001','support','有来源','https://example.com/e');
SELECT pg_temp.expect_error('tip own evidence', $$INSERT INTO tips (id,evidence_id,from_user,amount,idem_key) VALUES ('01HZZZZZZZZZZZZZZZZZZT0001','01HZZZZZZZZZZZZZZZZZZE0002','01HZZZZZZZZZZZZZZZZZZZ0001',5,'idem-tip-0001')$$);
INSERT INTO tips (id,evidence_id,from_user,amount,idem_key) VALUES ('01HZZZZZZZZZZZZZZZZZZT0002','01HZZZZZZZZZZZZZZZZZZE0002','01HZZZZZZZZZZZZZZZZZZZ0002',5,'idem-tip-0002');
SELECT pg_temp.expect_error('tip idempotency key unique', $$INSERT INTO tips (id,evidence_id,from_user,amount,idem_key) VALUES ('01HZZZZZZZZZZZZZZZZZZT0003','01HZZZZZZZZZZZZZZZZZZE0002','01HZZZZZZZZZZZZZZZZZZZ0002',5,'idem-tip-0002')$$);

-- 4 账本：借贷平衡（延迟约束，COMMIT 时检查，这里用 SET CONSTRAINTS IMMEDIATE 触发）
INSERT INTO ledger_accounts (id,owner_type,owner_id,kind,balance) VALUES
  ('01HZZZZZZZZZZZZZZZZZZL0001','user','01HZZZZZZZZZZZZZZZZZZZ0001','available',1000),
  ('01HZZZZZZZZZZZZZZZZZZL0002','user','01HZZZZZZZZZZZZZZZZZZZ0001','frozen',0);
-- 平台账户由 0002 种子创建；这里验证平台账户不能重复建
SELECT pg_temp.expect_error('duplicate platform_income account', $$INSERT INTO ledger_accounts (id,owner_type,owner_id,kind) VALUES ('01HZZZZZZZZZZZZZZZZZZL0007','platform',NULL,'platform_income')$$);
SELECT pg_temp.expect_error('user balance cannot go negative', $$UPDATE ledger_accounts SET balance = -1 WHERE id='01HZZZZZZZZZZZZZZZZZZL0001'$$);
SELECT pg_temp.expect_error('duplicate account for same owner and kind', $$INSERT INTO ledger_accounts (id,owner_type,owner_id,kind) VALUES ('01HZZZZZZZZZZZZZZZZZZL0009','user','01HZZZZZZZZZZZZZZZZZZZ0001','available')$$);
SELECT pg_temp.expect_error('user account with platform kind', $$INSERT INTO ledger_accounts (id,owner_type,owner_id,kind) VALUES ('01HZZZZZZZZZZZZZZZZZZL0008','user','01HZZZZZZZZZZZZZZZZZZZ0002','platform_income')$$);

INSERT INTO ledger_txns (id,biz_key,biz_type,ref_type,ref_id) VALUES ('01HZZZZZZZZZZZZZZZZZZX0001','bounty:B1:publish','publish','bounty','01HZZZZZZZZZZZZZZZZZZB0001');
SELECT pg_temp.expect_error('duplicate biz_key', $$INSERT INTO ledger_txns (id,biz_key,biz_type,ref_type,ref_id) VALUES ('01HZZZZZZZZZZZZZZZZZZX0002','bounty:B1:publish','publish','bounty','01HZZZZZZZZZZZZZZZZZZB0001')$$);
-- 只有借方没有贷方：提交时（这里用 SET CONSTRAINTS IMMEDIATE 模拟提交）必须被拒绝
DO $$
BEGIN
  BEGIN
    INSERT INTO ledger_entries (id,txn_id,account_id,direction,amount,ref_type,ref_id) VALUES
      ('01HZZZZZZZZZZZZZZZZZZN0001','01HZZZZZZZZZZZZZZZZZZX0001','01HZZZZZZZZZZZZZZZZZZL0001','debit',100,'bounty','01HZZZZZZZZZZZZZZZZZZB0001');
    SET CONSTRAINTS ALL IMMEDIATE;
    RAISE EXCEPTION 'unbalanced txn was accepted';
  EXCEPTION WHEN check_violation THEN
    NULL;   -- 期望：借贷不平衡被拒
  END;
END $$;
ROLLBACK;

-- 另起一个事务验证平衡的 txn 能成功，且追加表不能改
BEGIN;
INSERT INTO users (id, nickname, email) VALUES ('01HZZZZZZZZZZZZZZZZZZZ0001','alice','a@example.com');
INSERT INTO ledger_accounts (id,owner_type,owner_id,kind,balance) VALUES
  ('01HZZZZZZZZZZZZZZZZZZL0001','user','01HZZZZZZZZZZZZZZZZZZZ0001','available',900),
  ('01HZZZZZZZZZZZZZZZZZZL0002','user','01HZZZZZZZZZZZZZZZZZZZ0001','frozen',100);
INSERT INTO ledger_txns (id,biz_key,biz_type,ref_type,ref_id) VALUES ('01HZZZZZZZZZZZZZZZZZZX0001','bounty:B1:publish','publish','bounty','01HZZZZZZZZZZZZZZZZZZB0001');
INSERT INTO ledger_entries (id,txn_id,account_id,direction,amount,ref_type,ref_id) VALUES
  ('01HZZZZZZZZZZZZZZZZZZN0001','01HZZZZZZZZZZZZZZZZZZX0001','01HZZZZZZZZZZZZZZZZZZL0001','debit',100,'bounty','01HZZZZZZZZZZZZZZZZZZB0001'),
  ('01HZZZZZZZZZZZZZZZZZZN0002','01HZZZZZZZZZZZZZZZZZZX0001','01HZZZZZZZZZZZZZZZZZZL0002','credit',100,'bounty','01HZZZZZZZZZZZZZZZZZZB0001');
SET CONSTRAINTS ALL IMMEDIATE;   -- 平衡，应通过
DO $$
BEGIN
  BEGIN
    UPDATE ledger_entries SET amount = 1 WHERE id = '01HZZZZZZZZZZZZZZZZZZN0001';
    RAISE EXCEPTION 'ledger_entries update was accepted';
  EXCEPTION WHEN restrict_violation THEN NULL;
  END;
  BEGIN
    DELETE FROM ledger_entries;
    RAISE EXCEPTION 'ledger_entries delete was accepted';
  EXCEPTION WHEN restrict_violation THEN NULL;
  END;
  BEGIN
    INSERT INTO audit_logs (id, action) VALUES ('01HZZZZZZZZZZZZZZZZZZA0001','test');
    UPDATE audit_logs SET action = 'x';
    RAISE EXCEPTION 'audit_logs update was accepted';
  EXCEPTION WHEN restrict_violation THEN NULL;
  END;
END $$;
ROLLBACK;

-- 5 悬赏、仲裁、审批、工单
BEGIN;
INSERT INTO users (id, nickname, email) VALUES ('01HZZZZZZZZZZZZZZZZZZZ0001','alice','a@example.com'),('01HZZZZZZZZZZZZZZZZZZZ0002','bob','b@example.com');
INSERT INTO claims (id,title,domain,creator_id) VALUES ('01HZZZZZZZZZZZZZZZZZZC0001','某某说法的标题','health','01HZZZZZZZZZZZZZZZZZZZ0001');
CREATE FUNCTION pg_temp.expect_error(label text, stmt text) RETURNS void LANGUAGE plpgsql AS $$
BEGIN
  BEGIN EXECUTE stmt; EXCEPTION WHEN OTHERS THEN IF SQLSTATE NOT LIKE '23%' THEN RAISE; END IF; RETURN; END;
  RAISE EXCEPTION 'expected an error but statement succeeded: %', label;
END $$;
INSERT INTO bounties (id,claim_id,poster_id,reward,compensation_hold,hold_state,acceptance_criteria,deadline)
  VALUES ('01HZZZZZZZZZZZZZZZZZZB0001','01HZZZZZZZZZZZZZZZZZZC0001','01HZZZZZZZZZZZZZZZZZZZ0001',100,20,'held','需要给出权威来源的链接和截图',now()+interval '3 days');
-- 仲裁补偿金（发布时冻结 20%，CI-022）
SELECT pg_temp.expect_error('human bounty without compensation hold', $$INSERT INTO bounties (id,claim_id,poster_id,reward,acceptance_criteria,deadline) VALUES ('01HZZZZZZZZZZZZZZZZZZB0002','01HZZZZZZZZZZZZZZZZZZC0001','01HZZZZZZZZZZZZZZZZZZZ0001',100,'需要给出权威来源的链接和截图',now()+interval '3 days')$$);
SELECT pg_temp.expect_error('ai bounty with a compensation hold', $$INSERT INTO bounties (id,claim_id,poster_id,mode,reward,compensation_hold,hold_state,acceptance_criteria,deadline) VALUES ('01HZZZZZZZZZZZZZZZZZZB0003','01HZZZZZZZZZZZZZZZZZZC0001','01HZZZZZZZZZZZZZZZZZZZ0001','ai',100,20,'held','需要给出权威来源的链接和截图',now()+interval '3 days')$$);
SELECT pg_temp.expect_error('terminal bounty still holding points', $$UPDATE bounties SET status='cancelled' WHERE id='01HZZZZZZZZZZZZZZZZZZB0001'$$);
SELECT pg_temp.expect_error('open bounty with a released hold', $$UPDATE bounties SET hold_state='released' WHERE id='01HZZZZZZZZZZZZZZZZZZB0001'$$);
SELECT pg_temp.expect_error('taker equals poster', $$UPDATE bounties SET taker_id = poster_id, status='in_progress' WHERE id='01HZZZZZZZZZZZZZZZZZZB0001'$$);
SELECT pg_temp.expect_error('bad status code', $$UPDATE bounties SET status='待接单' WHERE id='01HZZZZZZZZZZZZZZZZZZB0001'$$);
SELECT pg_temp.expect_error('in_progress without taker', $$UPDATE bounties SET status='in_progress' WHERE id='01HZZZZZZZZZZZZZZZZZZB0001'$$);
SELECT pg_temp.expect_error('4th submission', $$INSERT INTO bounty_submissions (id,bounty_id,taker_id,seq,evidence_refs) VALUES ('01HZZZZZZZZZZZZZZZZZZU0004','01HZZZZZZZZZZZZZZZZZZB0001','01HZZZZZZZZZZZZZZZZZZZ0002',4,'[{"a":1}]')$$);
INSERT INTO arbitrations (id,bounty_id) VALUES ('01HZZZZZZZZZZZZZZZZZZR0001','01HZZZZZZZZZZZZZZZZZZB0001');
SELECT pg_temp.expect_error('second arbitration for one bounty', $$INSERT INTO arbitrations (id,bounty_id) VALUES ('01HZZZZZZZZZZZZZZZZZZR0002','01HZZZZZZZZZZZZZZZZZZB0001')$$);
SELECT pg_temp.expect_error('closed without outcome', $$UPDATE arbitrations SET status='closed' WHERE id='01HZZZZZZZZZZZZZZZZZZR0001'$$);
INSERT INTO review_panels (id,claim_id) VALUES ('01HZZZZZZZZZZZZZZZZZZP0001','01HZZZZZZZZZZZZZZZZZZC0001');
SELECT pg_temp.expect_error('two open panels for one claim', $$INSERT INTO review_panels (id,claim_id) VALUES ('01HZZZZZZZZZZZZZZZZZZP0002','01HZZZZZZZZZZZZZZZZZZC0001')$$);
-- 评审异议仲裁（FR-RV-8）和仲裁陈述
SELECT pg_temp.expect_error('dissent reviewer without deadline', $$UPDATE review_panels SET dissent_reviewer_id='01HZZZZZZZZZZZZZZZZZZZ0002' WHERE id='01HZZZZZZZZZZZZZZZZZZP0001'$$);
SELECT pg_temp.expect_error('dissent reviewer without decision', $$UPDATE review_panels SET dissent_reviewer_id='01HZZZZZZZZZZZZZZZZZZZ0002', dissent_until=now()+interval '24 hours' WHERE id='01HZZZZZZZZZZZZZZZZZZP0001'$$);
SELECT pg_temp.expect_error('dissent decision insufficient', $$UPDATE review_panels SET dissent_reviewer_id='01HZZZZZZZZZZZZZZZZZZZ0002', dissent_until=now()+interval '24 hours', dissent_decision='insufficient' WHERE id='01HZZZZZZZZZZZZZZZZZZP0001'$$);
UPDATE review_panels SET status='closed', dissent_reviewer_id='01HZZZZZZZZZZZZZZZZZZZ0002', dissent_until=now()+interval '24 hours', dissent_decision='supported' WHERE id='01HZZZZZZZZZZZZZZZZZZP0001';   -- 2 个 refuted、1 个 supported：落单的是属实方（镜像入口）
SELECT pg_temp.expect_error('review arbitration without panel', $$INSERT INTO arbitrations (id,kind,claim_id,requested_by) VALUES ('01HZZZZZZZZZZZZZZZZZZR0003','review','01HZZZZZZZZZZZZZZZZZZC0001','01HZZZZZZZZZZZZZZZZZZZ0002')$$);
SELECT pg_temp.expect_error('bounty arbitration carrying a claim id', $$UPDATE arbitrations SET claim_id='01HZZZZZZZZZZZZZZZZZZC0001' WHERE id='01HZZZZZZZZZZZZZZZZZZR0001'$$);
SELECT pg_temp.expect_error('review arbitration holding points', $$INSERT INTO arbitrations (id,kind,claim_id,panel_id,requested_by,compensation_hold) VALUES ('01HZZZZZZZZZZZZZZZZZZR0005','review','01HZZZZZZZZZZZZZZZZZZC0001','01HZZZZZZZZZZZZZZZZZZP0001','01HZZZZZZZZZZZZZZZZZZZ0002',20)$$);
INSERT INTO arbitrations (id,kind,claim_id,panel_id,requested_by) VALUES ('01HZZZZZZZZZZZZZZZZZZR0006','review','01HZZZZZZZZZZZZZZZZZZC0001','01HZZZZZZZZZZZZZZZZZZP0001','01HZZZZZZZZZZZZZZZZZZZ0002');
SELECT pg_temp.expect_error('second review arbitration for one panel', $$INSERT INTO arbitrations (id,kind,claim_id,panel_id,requested_by) VALUES ('01HZZZZZZZZZZZZZZZZZZR0007','review','01HZZZZZZZZZZZZZZZZZZC0001','01HZZZZZZZZZZZZZZZZZZP0001','01HZZZZZZZZZZZZZZZZZZZ0002')$$);
SELECT pg_temp.expect_error('review arbitration cannot mediate', $$UPDATE arbitrations SET status='mediating' WHERE id='01HZZZZZZZZZZZZZZZZZZR0006'$$);
SELECT pg_temp.expect_error('review arbitration with a bounty outcome', $$UPDATE arbitrations SET status='closed', outcome='taker', closed_by='vote' WHERE id='01HZZZZZZZZZZZZZZZZZZR0006'$$);
SELECT pg_temp.expect_error('closed without closed_by', $$UPDATE arbitrations SET status='closed', outcome='dismissed' WHERE id='01HZZZZZZZZZZZZZZZZZZR0006'$$);
UPDATE arbitrations SET status='closed', outcome='dismissed', closed_by='default' WHERE id='01HZZZZZZZZZZZZZZZZZZR0006';
SELECT pg_temp.expect_error('compensation above the frozen hold', $$UPDATE arbitrations SET compensation=5 WHERE id='01HZZZZZZZZZZZZZZZZZZR0001'$$);
UPDATE arbitrations SET compensation_hold=40, compensation=40 WHERE id='01HZZZZZZZZZZZZZZZZZZR0001';   -- 发起人败诉：冻结额全部划出
INSERT INTO arbitration_statements (id,arbitration_id,user_id,body) VALUES ('01HZZZZZZZZZZZZZZZZZZT0001','01HZZZZZZZZZZZZZZZZZZR0001','01HZZZZZZZZZZZZZZZZZZZ0002','这是一份足够长的陈述内容');
SELECT pg_temp.expect_error('one statement per party', $$INSERT INTO arbitration_statements (id,arbitration_id,user_id,body) VALUES ('01HZZZZZZZZZZZZZZZZZZT0002','01HZZZZZZZZZZZZZZZZZZR0001','01HZZZZZZZZZZZZZZZZZZZ0002','第二份陈述内容也足够长')$$);
SELECT pg_temp.expect_error('statement too short', $$INSERT INTO arbitration_statements (id,arbitration_id,user_id,body) VALUES ('01HZZZZZZZZZZZZZZZZZZT0003','01HZZZZZZZZZZZZZZZZZZR0001','01HZZZZZZZZZZZZZZZZZZZ0001','太短')$$);
INSERT INTO approval_requests (id,type,target_type,target_id,applicant_id,reason,expires_at)
  VALUES ('01HZZZZZZZZZZZZZZZZZZQ0001','force_end','bounty','01HZZZZZZZZZZZZZZZZZZB0001','01HZZZZZZZZZZZZZZZZZZZ0001','超过十个字的申请理由',now()+interval '3 days');
SELECT pg_temp.expect_error('second pending approval for same target', $$INSERT INTO approval_requests (id,type,target_type,target_id,applicant_id,reason,expires_at) VALUES ('01HZZZZZZZZZZZZZZZZZZQ0002','force_end','bounty','01HZZZZZZZZZZZZZZZZZZB0001','01HZZZZZZZZZZZZZZZZZZZ0002','超过十个字的申请理由',now()+interval '3 days')$$);
SELECT pg_temp.expect_error('approver equals applicant', $$UPDATE approval_requests SET approver_id = applicant_id WHERE id='01HZZZZZZZZZZZZZZZZZZQ0001'$$);
INSERT INTO tickets (id,kind,target_type,target_id,creator_id,due_at) VALUES ('01HZZZZZZZZZZZZZZZZZZK0001','report','claim','01HZZZZZZZZZZZZZZZZZZC0001','01HZZZZZZZZZZZZZZZZZZZ0002',now()+interval '2 days');
SELECT pg_temp.expect_error('second open report ticket on same target', $$INSERT INTO tickets (id,kind,target_type,target_id,creator_id,due_at) VALUES ('01HZZZZZZZZZZZZZZZZZZK0002','report','claim','01HZZZZZZZZZZZZZZZZZZC0001','01HZZZZZZZZZZZZZZZZZZZ0001',now()+interval '2 days')$$);
SELECT pg_temp.expect_error('processing ticket without owner', $$UPDATE tickets SET status='processing' WHERE id='01HZZZZZZZZZZZZZZZZZZK0001'$$);
UPDATE tickets SET status='processing', owner_id='01HZZZZZZZZZZZZZZZZZZZ0001' WHERE id='01HZZZZZZZZZZZZZZZZZZK0001';
UPDATE tickets SET status='done' WHERE id='01HZZZZZZZZZZZZZZZZZZK0001';   -- 处理完成后保留 owner
UPDATE bounties SET status='cancelled', hold_state='released' WHERE id='01HZZZZZZZZZZZZZZZZZZB0001';   -- 终态必须同时退回保证金

-- 6 幂等键、outbox、消费者幂等
INSERT INTO idempotency_keys (id,user_id,key,request_hash) VALUES ('01HZZZZZZZZZZZZZZZZZZI0001','01HZZZZZZZZZZZZZZZZZZZ0001','key-12345678',repeat('b',64));
SELECT pg_temp.expect_error('same user same key', $$INSERT INTO idempotency_keys (id,user_id,key,request_hash) VALUES ('01HZZZZZZZZZZZZZZZZZZI0002','01HZZZZZZZZZZZZZZZZZZZ0001','key-12345678',repeat('c',64))$$);
INSERT INTO processed_events (consumer_group,event_id) VALUES ('g1','11111111-1111-4111-8111-111111111111');
SELECT pg_temp.expect_error('event processed twice by one group', $$INSERT INTO processed_events (consumer_group,event_id) VALUES ('g1','11111111-1111-4111-8111-111111111111')$$);
INSERT INTO processed_events (consumer_group,event_id) VALUES ('g2','11111111-1111-4111-8111-111111111111');   -- 不同消费组各处理一次

-- 7 埋点分区表能写入
INSERT INTO telemetry_events (event_id,event_name,event_time,client) VALUES ('22222222-2222-4222-8222-222222222222','page_view',now(),'web');
INSERT INTO telemetry_events (event_id,event_name,event_time,client) VALUES ('22222222-2222-4222-8222-222222222222','page_view',now(),'web') ON CONFLICT DO NOTHING;

-- 8 updated_at 触发器生效
UPDATE users SET updated_at = '2000-01-01' WHERE id = '01HZZZZZZZZZZZZZZZZZZZ0001';
DO $$ BEGIN
  IF (SELECT updated_at FROM users WHERE id='01HZZZZZZZZZZZZZZZZZZZ0001') < now() - interval '1 minute' THEN
    RAISE EXCEPTION 'touch_updated_at trigger did not fire';
  END IF;
END $$;
ROLLBACK;
\o
\echo schema_invariants: all assertions passed
