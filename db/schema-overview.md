# db/schema-overview.md — database overview

Generated from `db/migrations/0001_init.up.sql` + `0002_seed_config.up.sql` after running them on PostgreSQL 16 (see `db/tests/schema_invariants.sql`).
**The SQL is the source of truth**; this page is the map. Tables: 50 (+ the daily partitions of `telemetry_events`). Naming, ids, money and time rules: `docs/conventions.md`. State codes: `docs/state-machines.md`.

## How to read the SQL

- Every table has `id char(26)` (ULID) except `outbox_events.id` (uuid = event id), `processed_events` (composite key), `telemetry_events` (event_id + event_time). Stateful tables carry `version integer` for optimistic locking; every ordinary table has `created_at`/`updated_at` (`updated_at` is maintained by a trigger, never set by application code).
- Enumerations are `text` + `CHECK` with English codes; the Chinese meaning of each code is in `docs/state-machines.md`. Domain (领域) is the Postgres domain type `yt_domain`.
- Append-only tables (UPDATE/DELETE raise `restrict_violation`): `ledger_txns`, `ledger_entries`, `reputation_events`, `bounty_events`, `ticket_logs`, `config_versions`, `audit_logs`, `ledger_adjustments`.
- Ledger: `ledger_accounts.balance` is credit-normal and never negative for user accounts (CHECK); `ledger_entries` are checked at commit by a deferred constraint trigger — every `txn_id` must have debits = credits; `ledger_txns.biz_key` is unique, so a repeated business action cannot post twice.
- Integrity enforced by the database (so agents cannot get it wrong by accident): taker ≠ poster; `arbitrations.bounty_id` unique (one arbitration per bounty) and `arbitrations.panel_id` unique (one review arbitration per panel, `kind` consistent with the columns it fills); compensation never exceeds the hold frozen at request; one open review panel per claim; one pending approval per (type, target); approver ≠ applicant; one open report ticket per target; one vote per (claim, user, kind); `(url_hash, claim_id)` unique; evidence needs a source URL or material; user cannot tip their own evidence; `UTrust AI` users (`kind='ai'`) can never be reviewers or arbitrators.
- Partial indexes serve the timeout scans (`bounties` deadline / due_at, `arbitrations.due_at`, `tickets.due_at`, `claims.due_at`, `topup_orders.expires_at`) and the outbox relay (`outbox_events` where `status='pending'`).
- `telemetry_events` is range-partitioned by `event_time`; a default partition exists, the daily-partition job creates tomorrow's partition and drops partitions older than 90 days.

## Tables

| Table | Priority | Primary writer | Columns | Purpose |
|---|---|---|---|---|
| `admin_devices` | P1 | A 账本与悬赏（adminauth） | 6 | 后台受信任设备：只存令牌的哈希，每人最多 5 台（代码里限制），可撤销、会过期 |
| `admin_roles` | P1 | A 账本与悬赏（adminauth） | 4 | 后台角色：一个用户一行一个角色；有至少一行才是后台账号 |
| `admin_second_factors` | P1 | A 账本与悬赏（adminauth） | 6 | 后台二次验证（TOTP）：密钥加密保存，`last_used_step` 防同一个验证码用两次 |
| `ai_summary_tasks` | P0 | B 内容（claim） | 12 | AI 总结任务与结果，按说法和证据哈希 |
| `ai_traces` | P0 | D AI 服务（经 A 的消费者落库） | 11 | AI 核实完整轨迹与成本，仅后台可读 |
| `approval_requests` | P1 | B 内容与社区 | 16 | 二人审批：定论重算、强制结束、调账 |
| `arbitration_members` | P1 | A 账本与悬赏 | 11 | 仲裁员及其投票、回避 |
| `arbitration_rounds` | P1 | A 账本与悬赏 | 9 | 调解轮次（最多 3 轮，接单人比例 70/60/50） |
| `arbitration_statements` | P1 | A 账本与悬赏 | 6 | 仲裁陈述，每方一份 |
| `arbitrations` | P1 | A 账本与悬赏 | 19 | 仲裁：悬赏仲裁每单一次，评审异议仲裁每个评审团一次（`kind`）；状态机见 §2 |
| `audit_logs` | P2 | B 内容与社区 | 8 | 审计日志，只追加，仅超管可读 |
| `bounties` | P0 | A 账本与悬赏 | 24 | 悬赏；状态机见 state-machines.md §1；`compensation_hold` / `hold_state` 记录发布时冻结的 20% 仲裁补偿金，终态必须已退回或划转 |
| `bounty_events` | P0 | A 账本与悬赏 | 9 | 悬赏状态转换日志，只追加 |
| `bounty_submissions` | P0 | A 账本与悬赏 | 12 | 接单人每次提交（每个接单人最多 3 次）、AI 初审结果和初审任务号 |
| `certifications` | P2 | B 内容与社区 | 11 | 认证申请（实名、领域、媒体），材料加密，仅审核员可读 |
| `claim_sources` | P0 | B 内容与社区 | 7 | 网址与说法的绑定，(url_hash, claim_id) 唯一 |
| `claims` | P0 | B 内容与社区 | 17 | 说法；verdict_state 见 state-machines.md §3；hot_score 可重建 |
| `comments` | P0 | B 内容与社区 | 7 | 评论（与证据分表） |
| `config_params` | P0 | A 账本与悬赏 | 8 | 规则参数（可回滚） |
| `config_versions` | P0 | A 账本与悬赏 | 7 | 参数历史版本（每版带修改原因），只追加 |
| `evidence_materials` | P0 | B 内容与社区 | 7 | 证据上传材料（MinIO），最多 5 个，每个 ≤ 10 MB |
| `evidences` | P0 | B 内容与社区 | 10 | 证据，必须有来源链接或材料 |
| `favourites` | P2 | B 内容与社区 | 6 | 收藏说法/悬赏 |
| `idempotency_keys` | P0 | A 账本与悬赏 | 9 | API 幂等键，保留 ≥ 7 天 |
| `ledger_accounts` | P0 | A 账本与悬赏 | 8 | 积分账户（credit-normal，用户账户余额不能为负） |
| `ledger_adjustments` | P1 | A 账本与悬赏 | 12 | 调账记录，只追加：每笔 `P-ADJUST` 一行，超过门槛的带已通过的审批 |
| `ledger_entries` | P0 | A 账本与悬赏 | 8 | 复式分录，只追加，同 txn 借贷平衡 |
| `ledger_freezes` | P1 | A 账本与悬赏 | 12 | 对账冻结：差异能追到一个用户时冻结他花积分；每人最多一条 `active` |
| `ledger_txns` | P0 | A 账本与悬赏 | 6 | 一笔业务记账，biz_key 唯一保证重复请求不重复入账 |
| `notifications` | P2 | B 内容与社区 | 7 | 站内通知 |
| `outbox_events` | P0 | A 账本与悬赏 | 14 | 事务发件箱，worker 中继到 Kafka |
| `penalties` | P1 | B 内容与社区 | 7 | 处罚执行记录（处罚表 FR-MD-4） |
| `processed_events` | P0 | A 账本与悬赏 | 3 | 消费者幂等表 |
| `reports` | P1 | B 内容与社区 | 10 | 举报明细（对被举报方匿名），同对象合并到同一工单 |
| `reputation_events` | P1 | B 内容与社区 | 9 | 信誉流水，只追加；重算写新事件 |
| `review_panels` | P1 | B 内容与社区 | 14 | 评审团（3 人），同一说法同时只有一个进行中；2:1（属实对不实）时记录落单评审员及其投票作为异议资格 |
| `review_votes` | P1 | B 内容与社区 | 9 | 评审员投票和署名理由 |
| `service_ratings` | P1 | A 账本与悬赏 | 8 | 悬赏验收后互评的服务评分，不影响信誉 |
| `shop_items` | P2 | A 账本与悬赏 | 7 | 积分商城虚拟商品（不限量） |
| `shop_orders` | P2 | A 账本与悬赏 | 8 | 商城订单，idem_key 唯一 |
| `telemetry_daily_summary` | P1 | B 内容与社区 | 6 | 埋点每日汇总 |
| `telemetry_events` | P1 | B 内容与社区 | 11 | 埋点明细，按日分区，保留 90 天 |
| `ticket_logs` | P1 | B 内容与社区 | 8 | 工单操作日志，只追加 |
| `tickets` | P1 | B 内容与社区 | 18 | 后台工单（举报、申诉、咨询、认证、仲裁申请）；领取用 version 乐观锁 |
| `tips` | P1 | A 账本与悬赏 | 7 | 打赏证据，idem_key 唯一 |
| `topup_orders` | P0 | A 账本与悬赏 | 11 | 模拟充值订单，30 分钟未回调关闭 |
| `user_domain_reputation` | P0 | B 内容与社区 | 7 | 用户按领域的信誉分（由 reputation_events 累加得到） |
| `user_settings` | P2 | B 内容与社区 | 7 | 插件隐私设置（FR-PL-4） |
| `users` | P0 | B 内容与社区 | 13 | 用户（kind=ai 为 UTrust AI 代理用户） |
| `votes` | P0 | B 内容与社区 | 7 | 点赞（喜爱度）和可信度投票，一人每类一票 |

Priority is the first milestone in which the table is written by application code; all tables exist from migration 0001 so that the contracts never change shape between phases.

## Seed data (0002)

- `config_params` / `config_versions`: 95 parameters (hot-score weights, bounty limits, arbitration ratios and deadlines, reputation deltas, ticket SLAs, lookup threshold, AI model names, rate limits). Descriptions starting with `[PROPOSED]` are values the spec does not define; see `docs/contract-issues.md`.
- `ledger_accounts`: platform income, platform payable, external top-up source.
- `shop_items`: three virtual items (P2).

## Rules for changing the schema

1. Never edit 0001/0002 after Phase 0 is merged. Add `0003_<topic>.up.sql` / `.down.sql`; one concern per migration; the down file must run.
2. A migration that changes a table owned by another agent needs a `docs/contract-issues.md` entry first and the owner's sign-off.
3. After any change run `make db-test` (migrate up, invariants, migrate down, up again).
