-- 0001_init.up.sql  —  YourTrust 有据：全部表结构（契约文件，仅 owner 可改）
-- 约定见 docs/conventions.md：主键 ULID char(26)；事件 id 用 uuid；积分一律 bigint；时间一律 timestamptz(UTC)。
-- 有状态的表带 version（乐观锁）；枚举字段用 text + CHECK，取值与 docs/state-machines.md 一致。
-- 只追加的表（账本、各类事件和日志、审计）不带 updated_at，并由触发器禁止 UPDATE/DELETE。
-- 迁移工具：golang-migrate（整文件一次执行），对应回滚见 0001_init.down.sql。

CREATE EXTENSION IF NOT EXISTS pg_trgm;

-- ───────────────────────── 公共函数 ─────────────────────────
CREATE FUNCTION touch_updated_at() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  NEW.updated_at := now();
  RETURN NEW;
END $$;

CREATE FUNCTION forbid_update_delete() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'table % is append-only (% not allowed)', TG_TABLE_NAME, TG_OP USING ERRCODE = 'restrict_violation';
END $$;

-- 领域（规格 13.2：9 选 1）：民生、健康、科技、财经、教育、文体、政治、法治、其他
CREATE DOMAIN yt_domain AS text
  CHECK (VALUE IN ('livelihood','health','technology','finance','education','culture_sports','politics','rule_of_law','other'));

-- ───────────────────────── 7.1 用户与信誉 ─────────────────────────
CREATE TABLE users (
  id             char(26) PRIMARY KEY,
  nickname       text NOT NULL CHECK (char_length(nickname) BETWEEN 2 AND 20),
  email          text CHECK (email IS NULL OR (email = lower(email) AND char_length(email) <= 254)),
  phone          text CHECK (phone IS NULL OR phone ~ '^1[0-9]{10}$'),
  password_hash  text,                                   -- argon2id；kind=ai 的账号可为空
  kind           text NOT NULL DEFAULT 'human' CHECK (kind IN ('human','ai')),
  status         text NOT NULL DEFAULT 'normal' CHECK (status IN ('normal','banned','restricted','muted')),
  is_reviewer    boolean NOT NULL DEFAULT false,
  is_arbitrator  boolean NOT NULL DEFAULT false,
  banned_reason  text,
  version        integer NOT NULL DEFAULT 1,
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT ck_users_contact CHECK (kind = 'ai' OR email IS NOT NULL OR phone IS NOT NULL),
  CONSTRAINT ck_users_ai_roles CHECK (kind <> 'ai' OR (NOT is_reviewer AND NOT is_arbitrator)),   -- UTrust AI 永不评审、仲裁
  CONSTRAINT ck_users_arbitrator_is_reviewer CHECK (NOT is_arbitrator OR is_reviewer)              -- 仲裁员必须是评审员
);
CREATE UNIQUE INDEX uq_users_email ON users (email) WHERE email IS NOT NULL;
CREATE UNIQUE INDEX uq_users_phone ON users (phone) WHERE phone IS NOT NULL;
CREATE UNIQUE INDEX uq_users_nickname_lower ON users (lower(nickname));

CREATE TABLE user_settings (
  id                 char(26) PRIMARY KEY,
  user_id            char(26) NOT NULL UNIQUE REFERENCES users(id),
  full_url_lookup    boolean NOT NULL DEFAULT true,       -- 关闭后插件只发 domain_hash（FR-PL-4）
  auto_hint          boolean NOT NULL DEFAULT true,
  skip_domains       text[] NOT NULL DEFAULT '{}' CHECK (cardinality(skip_domains) <= 200),
  created_at         timestamptz NOT NULL DEFAULT now(),
  updated_at         timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE certifications (
  id            char(26) PRIMARY KEY,
  user_id       char(26) NOT NULL REFERENCES users(id),
  type          text NOT NULL CHECK (type IN ('real_name','domain','media')),
  domain        yt_domain,
  status        text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','approved','rejected')),
  material_ref  text,                                     -- MinIO 对象键（服务端加密，仅审核员可读）
  detail_enc    bytea,                                    -- 加密后的实名等字段
  ticket_id     char(26),                                 -- 外键见文件末尾
  version       integer NOT NULL DEFAULT 1,
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_certifications_user ON certifications (user_id, status);

CREATE TABLE user_domain_reputation (
  id         char(26) PRIMARY KEY,
  user_id    char(26) NOT NULL REFERENCES users(id),
  domain     yt_domain NOT NULL,
  score      integer NOT NULL DEFAULT 0 CHECK (score >= 0),
  version    integer NOT NULL DEFAULT 1,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT uq_user_domain_reputation UNIQUE (user_id, domain)
);

CREATE TABLE reputation_events (                          -- 只追加；重算写新事件
  id          char(26) PRIMARY KEY,
  user_id     char(26) NOT NULL REFERENCES users(id),
  domain      yt_domain NOT NULL,
  delta       integer NOT NULL,
  reason      text NOT NULL,                              -- 取值见 docs/state-machines.md §8
  ref_type    text NOT NULL,
  ref_id      char(26) NOT NULL,
  verdict_seq integer,                                    -- 定论重算的幂等维度
  created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX uq_reputation_events_dedupe
  ON reputation_events (user_id, domain, reason, ref_type, ref_id, (COALESCE(verdict_seq, 0)));
CREATE INDEX idx_reputation_events_user ON reputation_events (user_id, created_at DESC);

CREATE TABLE service_ratings (
  id          char(26) PRIMARY KEY,
  bounty_id   char(26) NOT NULL,                          -- 外键见 bounties 之后
  from_user   char(26) NOT NULL REFERENCES users(id),
  to_user     char(26) NOT NULL REFERENCES users(id),
  stars       smallint NOT NULL CHECK (stars BETWEEN 1 AND 5),
  comment     text CHECK (comment IS NULL OR char_length(comment) <= 500),
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT uq_service_ratings UNIQUE (bounty_id, from_user),
  CONSTRAINT ck_service_ratings_parties CHECK (from_user <> to_user)
);

CREATE TABLE penalties (                                  -- 处罚表执行记录（FR-MD-4）
  id         char(26) PRIMARY KEY,
  user_id    char(26) NOT NULL REFERENCES users(id),
  kind       text NOT NULL CHECK (kind IN ('fake_evidence','privacy_leak','vote_manipulation','malicious_report','violence_incitement','ad_spam','other')),
  delta      integer NOT NULL,
  ticket_id  char(26),
  note       text,
  created_at timestamptz NOT NULL DEFAULT now()
);

-- ───────────────────────── 7.2 说法、证据与评审 ─────────────────────────
CREATE TABLE claims (
  id               char(26) PRIMARY KEY,
  title            text NOT NULL CHECK (char_length(title) BETWEEN 5 AND 120),
  domain           yt_domain NOT NULL,
  creator_id       char(26) NOT NULL REFERENCES users(id),
  status           text NOT NULL DEFAULT 'normal' CHECK (status IN ('normal','folded')),
  verdict          text CHECK (verdict IN ('supported','refuted')),
  verdict_state    text NOT NULL DEFAULT 'no_verdict' CHECK (verdict_state IN ('no_verdict','in_review','provisional','final')),
  verdict_seq      integer NOT NULL DEFAULT 0,            -- 每次重新进入评审后+1，用于信誉重算幂等
  due_at           timestamptz,                           -- provisional 的 48 小时观察期截止
  hot_score        double precision NOT NULL DEFAULT 0,   -- 可由 PG 重建；Redis ZSET 是它的投影
  vote_count       integer NOT NULL DEFAULT 0,            -- 以下三个计数是派生值，可重建
  evidence_count   integer NOT NULL DEFAULT 0,
  comment_count    integer NOT NULL DEFAULT 0,
  last_activity_at timestamptz NOT NULL DEFAULT now(),
  version          integer NOT NULL DEFAULT 1,
  created_at       timestamptz NOT NULL DEFAULT now(),
  updated_at       timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT ck_claims_verdict_state CHECK (
    (verdict_state IN ('provisional','final') AND verdict IS NOT NULL) OR verdict_state IN ('no_verdict','in_review'))
);
CREATE INDEX idx_claims_hot ON claims (hot_score DESC, created_at DESC) WHERE status = 'normal';
CREATE INDEX idx_claims_title_trgm ON claims USING gin (title gin_trgm_ops);       -- P0 关键词检索（pg_trgm）
CREATE INDEX idx_claims_domain ON claims (domain, created_at DESC);
CREATE INDEX idx_claims_provisional_due ON claims (due_at) WHERE verdict_state = 'provisional';

CREATE TABLE claim_sources (
  id         char(26) PRIMARY KEY,
  claim_id   char(26) NOT NULL REFERENCES claims(id),
  url_hash   char(64) NOT NULL CHECK (url_hash ~ '^[0-9a-f]{64}$'),
  url        text NOT NULL CHECK (char_length(url) <= 2048),
  bound_by   char(26) NOT NULL REFERENCES users(id),
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT uq_claim_sources UNIQUE (url_hash, claim_id)       -- 绑定幂等：ON CONFLICT DO NOTHING（E27）
);
CREATE INDEX idx_claim_sources_url_hash ON claim_sources (url_hash);
CREATE INDEX idx_claim_sources_claim ON claim_sources (claim_id);

CREATE TABLE evidences (
  id            char(26) PRIMARY KEY,
  claim_id      char(26) NOT NULL REFERENCES claims(id),
  author_id     char(26) NOT NULL REFERENCES users(id),
  stance        text NOT NULL CHECK (stance IN ('support','refute')),
  body          text NOT NULL CHECK (char_length(body) BETWEEN 1 AND 1000),
  source_url    text CHECK (source_url IS NULL OR (char_length(source_url) <= 2048 AND source_url ~ '^https?://')),
  has_material  boolean NOT NULL DEFAULT false,
  status        text NOT NULL DEFAULT 'active' CHECK (status IN ('active','folded')),
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT ck_evidences_source CHECK (source_url IS NOT NULL OR has_material)     -- 必须有来源或材料（FR-CL-5）
);
CREATE INDEX idx_evidences_claim ON evidences (claim_id, created_at DESC);
CREATE INDEX idx_evidences_author ON evidences (author_id);

CREATE TABLE evidence_materials (                          -- 每条证据最多 5 个材料，每个 ≤ 10 MB，图片或 PDF
  id           char(26) PRIMARY KEY,
  evidence_id  char(26) NOT NULL REFERENCES evidences(id),
  object_key   text NOT NULL,                              -- MinIO
  mime         text NOT NULL CHECK (mime IN ('image/jpeg','image/png','image/webp','application/pdf')),
  size_bytes   bigint NOT NULL CHECK (size_bytes BETWEEN 1 AND 10485760),
  created_at   timestamptz NOT NULL DEFAULT now(),
  updated_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_evidence_materials_evidence ON evidence_materials (evidence_id);

CREATE TABLE votes (
  id         char(26) PRIMARY KEY,
  claim_id   char(26) NOT NULL REFERENCES claims(id),
  user_id    char(26) NOT NULL REFERENCES users(id),
  kind       text NOT NULL CHECK (kind IN ('like','credibility')),
  value      text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT uq_votes UNIQUE (claim_id, user_id, kind),     -- 一人一票（FR-CL-4、E33）；取消喜欢 = 删除该行
  CONSTRAINT ck_votes_value CHECK (
    (kind = 'like' AND value = 'like') OR (kind = 'credibility' AND value IN ('credible','not_credible')))
);
CREATE INDEX idx_votes_user ON votes (user_id, claim_id);

CREATE TABLE comments (
  id         char(26) PRIMARY KEY,
  claim_id   char(26) NOT NULL REFERENCES claims(id),
  user_id    char(26) NOT NULL REFERENCES users(id),
  body       text NOT NULL CHECK (char_length(body) BETWEEN 1 AND 500),
  status     text NOT NULL DEFAULT 'visible' CHECK (status IN ('visible','folded')),
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_comments_claim ON comments (claim_id, created_at DESC);

CREATE TABLE tips (
  id           char(26) PRIMARY KEY,
  evidence_id  char(26) NOT NULL REFERENCES evidences(id),
  from_user    char(26) NOT NULL REFERENCES users(id),
  amount       bigint NOT NULL CHECK (amount > 0),
  idem_key     text NOT NULL,
  created_at   timestamptz NOT NULL DEFAULT now(),
  updated_at   timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT uq_tips_idem UNIQUE (idem_key)
);
CREATE INDEX idx_tips_evidence ON tips (evidence_id);

CREATE TABLE review_panels (
  id         char(26) PRIMARY KEY,
  claim_id   char(26) NOT NULL REFERENCES claims(id),
  status     text NOT NULL DEFAULT 'open' CHECK (status IN ('open','closed')),
  round      integer NOT NULL DEFAULT 1,
  due_at     timestamptz,
  dissent_reviewer_id char(26) REFERENCES users(id),     -- 评审 2:1 且两边是 supported 与 refuted 时记录落单的评审员（FR-RV-8，两个方向都有，CI-020）；必须是本评审团成员（应用层校验）
  dissent_decision    text CHECK (dissent_decision IN ('supported','refuted')),   -- 落单评审员当时的投票；异议成立（upheld）时说法定论改为这个值
  dissent_until       timestamptz,                         -- 异议申请截止 = 评审结束时间 + arbitration.dissent_window_hours
  version    integer NOT NULL DEFAULT 1,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT ck_review_panels_dissent CHECK ((dissent_reviewer_id IS NULL) = (dissent_until IS NULL) AND (dissent_reviewer_id IS NULL) = (dissent_decision IS NULL))
);
CREATE UNIQUE INDEX uq_review_panels_open ON review_panels (claim_id) WHERE status = 'open';  -- 同一说法同一时刻只有一个进行中的评审

CREATE TABLE review_votes (
  id          char(26) PRIMARY KEY,
  panel_id    char(26) NOT NULL REFERENCES review_panels(id),
  reviewer_id char(26) NOT NULL REFERENCES users(id),
  status      text NOT NULL DEFAULT 'assigned' CHECK (status IN ('assigned','voted','recused')),
  decision    text CHECK (decision IN ('supported','refuted','insufficient')),
  reason      text CHECK (reason IS NULL OR char_length(reason) <= 500),    -- 理由署名公开
  voted_at    timestamptz,
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT uq_review_votes UNIQUE (panel_id, reviewer_id),
  CONSTRAINT ck_review_votes_voted CHECK ((status = 'voted') = (decision IS NOT NULL AND voted_at IS NOT NULL))
);
CREATE INDEX idx_review_votes_reviewer ON review_votes (reviewer_id, status);

CREATE TABLE favourites (
  id          char(26) PRIMARY KEY,
  user_id     char(26) NOT NULL REFERENCES users(id),
  target_type text NOT NULL CHECK (target_type IN ('claim','bounty')),
  target_id   char(26) NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT uq_favourites UNIQUE (user_id, target_type, target_id)
);

-- ───────────────────────── 7.4 积分账本、幂等、outbox ─────────────────────────
CREATE TABLE ledger_accounts (
  id          char(26) PRIMARY KEY,
  owner_type  text NOT NULL CHECK (owner_type IN ('user','platform','external')),
  owner_id    char(26),                                   -- user 账户必填；platform/external 为空
  kind        text NOT NULL CHECK (kind IN ('available','frozen','platform_income','platform_payable','source')),
  balance     bigint NOT NULL DEFAULT 0,                  -- credit-normal：贷方合计 − 借方合计
  version     integer NOT NULL DEFAULT 1,
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT ck_ledger_accounts_owner CHECK ((owner_type = 'user') = (owner_id IS NOT NULL)),
  CONSTRAINT ck_ledger_accounts_user_kind CHECK (owner_type <> 'user' OR kind IN ('available','frozen')),
  CONSTRAINT ck_ledger_accounts_user_nonneg CHECK (owner_type <> 'user' OR balance >= 0)    -- 用户可用/冻结不能为负
);
CREATE UNIQUE INDEX uq_ledger_accounts_owner ON ledger_accounts (owner_type, COALESCE(owner_id, ''), kind);

CREATE TABLE ledger_txns (                                 -- 一笔业务 = 一个 txn，biz_key 唯一 → 重复入账是空操作
  id          char(26) PRIMARY KEY,
  biz_key     text NOT NULL UNIQUE,                        -- {biz_type}:{biz_id}:{action}
  biz_type    text NOT NULL,
  ref_type    text NOT NULL,
  ref_id      char(26) NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE ledger_entries (                              -- 只追加；同 txn 借贷合计必须相等（见末尾延迟约束触发器）
  id          char(26) PRIMARY KEY,
  txn_id      char(26) NOT NULL REFERENCES ledger_txns(id),
  account_id  char(26) NOT NULL REFERENCES ledger_accounts(id),
  direction   text NOT NULL CHECK (direction IN ('debit','credit')),
  amount      bigint NOT NULL CHECK (amount > 0),
  ref_type    text NOT NULL,
  ref_id      char(26) NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_ledger_entries_txn ON ledger_entries (txn_id);
CREATE INDEX idx_ledger_entries_account ON ledger_entries (account_id, created_at DESC);
CREATE INDEX idx_ledger_entries_ref ON ledger_entries (ref_type, ref_id);

CREATE TABLE idempotency_keys (
  id               char(26) PRIMARY KEY,
  user_id          char(26),                               -- 回调类请求可为空，此时 key 用业务单号
  key              text NOT NULL CHECK (char_length(key) BETWEEN 8 AND 64),
  request_hash     char(64) NOT NULL,
  state            text NOT NULL DEFAULT 'in_progress' CHECK (state IN ('in_progress','done')),
  response_status  integer,
  response_body    jsonb,
  created_at       timestamptz NOT NULL DEFAULT now(),
  expires_at       timestamptz NOT NULL DEFAULT (now() + interval '7 days')   -- 保留 ≥ 7 天
);
CREATE UNIQUE INDEX uq_idempotency_keys ON idempotency_keys (COALESCE(user_id, ''), key);
CREATE INDEX idx_idempotency_keys_expires ON idempotency_keys (expires_at);

CREATE TABLE outbox_events (                               -- 与业务同事务写入；worker 用 SKIP LOCKED 批量中继到 Kafka
  id             uuid PRIMARY KEY,                         -- = 事件 event_id
  aggregate_type text NOT NULL,
  aggregate_id   char(26) NOT NULL,
  event_type     text NOT NULL,
  event_version  integer NOT NULL DEFAULT 1,
  topic          text NOT NULL,
  partition_key  text NOT NULL,
  payload        jsonb NOT NULL,
  headers        jsonb NOT NULL DEFAULT '{}',
  status         text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','sent')),
  attempts       integer NOT NULL DEFAULT 0,
  created_at     timestamptz NOT NULL DEFAULT now(),
  sent_at        timestamptz
);
CREATE INDEX idx_outbox_pending ON outbox_events (created_at) WHERE status = 'pending';
CREATE INDEX idx_outbox_sent_cleanup ON outbox_events (sent_at) WHERE status = 'sent';

CREATE TABLE processed_events (                            -- 消费者幂等：与业务写入同事务
  consumer_group text NOT NULL,
  event_id       uuid NOT NULL,
  processed_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (consumer_group, event_id)
);
CREATE INDEX idx_processed_events_time ON processed_events (processed_at);

-- ───────────────────────── 7.3 悬赏与仲裁 ─────────────────────────
CREATE TABLE bounties (
  id                    char(26) PRIMARY KEY,
  claim_id              char(26) NOT NULL REFERENCES claims(id),
  poster_id             char(26) NOT NULL REFERENCES users(id),
  taker_id              char(26) REFERENCES users(id),
  mode                  text NOT NULL DEFAULT 'human' CHECK (mode IN ('human','ai')),
  reward                bigint NOT NULL CHECK (reward > 0),             -- 范围 10–10000 由应用和 config_params 控制
  fee                   bigint NOT NULL DEFAULT 1 CHECK (fee >= 0),
  compensation_hold     bigint NOT NULL DEFAULT 0 CHECK (compensation_hold >= 0),   -- 发布时额外冻结的仲裁补偿金 floor(reward×20/100)（P-PUBLISH）；悬赏结束时退回（P-RELEASE）或划转（P-COMPENSATE）；mode=ai 恒为 0
  hold_state            text NOT NULL DEFAULT 'none' CHECK (hold_state IN ('none','held','released','consumed')),   -- none=无保证金（mode=ai）；held=冻结中；released=已退回；consumed=已划转给接单人、仲裁员和平台
  acceptance_criteria   text NOT NULL CHECK (char_length(acceptance_criteria) BETWEEN 10 AND 500),
  min_reputation        smallint NOT NULL DEFAULT 0 CHECK (min_reputation BETWEEN 0 AND 100),   -- 发布时已按赏金分档解析
  status                text NOT NULL DEFAULT 'open' CHECK (status IN
                          ('open','in_progress','ai_precheck','pending_acceptance','rejected','arbitrating','completed','refunded','cancelled')),
  deadline              timestamptz NOT NULL,
  due_at                timestamptz,                                    -- pending_acceptance / rejected 的 48 小时超时点
  pre_check_count       smallint NOT NULL DEFAULT 0 CHECK (pre_check_count BETWEEN 0 AND 3),
  submission_count      smallint NOT NULL DEFAULT 0 CHECK (submission_count BETWEEN 0 AND 3),
  reject_reason         text CHECK (reject_reason IS NULL OR char_length(reject_reason) BETWEEN 10 AND 500),
  excluded_taker_ids    char(26)[] NOT NULL DEFAULT '{}',               -- 初审第 3 次不合格重新开放后，原接单人不能再接
  ai_precheck_skipped   boolean NOT NULL DEFAULT false,
  result_public_at      timestamptz,
  version               integer NOT NULL DEFAULT 1,
  created_at            timestamptz NOT NULL DEFAULT now(),
  updated_at            timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT ck_bounties_parties CHECK (taker_id IS NULL OR taker_id <> poster_id),     -- E59 的数据库兜底
  CONSTRAINT ck_bounties_taker_state CHECK (
    status IN ('open','cancelled') OR taker_id IS NOT NULL OR status = 'refunded'),
  CONSTRAINT ck_bounties_hold_mode CHECK (          -- 真人悬赏必须有保证金，UTrust AI 悬赏没有（CI-022 / CI-024）
    (mode = 'ai' AND compensation_hold = 0 AND hold_state = 'none')
    OR (mode = 'human' AND compensation_hold > 0 AND hold_state <> 'none')),
  CONSTRAINT ck_bounties_hold_terminal CHECK (      -- 进入终态时必须已经退回或划转；数据库层面保证保证金不会被遗忘
    (status IN ('completed','refunded','cancelled') AND hold_state IN ('none','released','consumed'))
    OR (status NOT IN ('completed','refunded','cancelled') AND hold_state IN ('none','held')))
);
CREATE INDEX idx_bounties_list ON bounties (status, created_at DESC);
CREATE INDEX idx_bounties_domain_list ON bounties (claim_id);
CREATE INDEX idx_bounties_poster ON bounties (poster_id, created_at DESC);
CREATE INDEX idx_bounties_taker_active ON bounties (taker_id) WHERE status IN ('in_progress','ai_precheck','pending_acceptance','rejected','arbitrating');
CREATE INDEX idx_bounties_scan_deadline ON bounties (deadline) WHERE status IN ('open','in_progress');
CREATE INDEX idx_bounties_scan_due ON bounties (due_at) WHERE status IN ('pending_acceptance','rejected');

ALTER TABLE service_ratings ADD CONSTRAINT fk_service_ratings_bounty FOREIGN KEY (bounty_id) REFERENCES bounties(id);

CREATE TABLE bounty_events (                               -- 只追加；状态转换必须同事务写入
  id           char(26) PRIMARY KEY,
  bounty_id    char(26) NOT NULL REFERENCES bounties(id),
  from_status  text,
  to_status    text NOT NULL,
  actor_type   text NOT NULL CHECK (actor_type IN ('user','system','admin')),
  actor_id     char(26),
  reason       text NOT NULL,                              -- 取值见 docs/state-machines.md §1
  note         text,
  created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_bounty_events_bounty ON bounty_events (bounty_id, created_at);

CREATE TABLE bounty_submissions (
  id                 char(26) PRIMARY KEY,
  bounty_id          char(26) NOT NULL REFERENCES bounties(id),
  taker_id           char(26) NOT NULL REFERENCES users(id),
  seq                smallint NOT NULL CHECK (seq BETWEEN 1 AND 3),
  evidence_refs      jsonb NOT NULL CHECK (jsonb_typeof(evidence_refs) = 'array' AND jsonb_array_length(evidence_refs) BETWEEN 1 AND 10),
  note               text CHECK (note IS NULL OR char_length(note) <= 1000),
  precheck_status    text NOT NULL DEFAULT 'pending' CHECK (precheck_status IN ('pending','pass','fail','skipped')),
  ai_precheck_result jsonb,
  created_at         timestamptz NOT NULL DEFAULT now(),
  updated_at         timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT uq_bounty_submissions UNIQUE (bounty_id, seq)
);

CREATE TABLE arbitrations (
  id                  char(26) PRIMARY KEY,
  kind                text NOT NULL DEFAULT 'bounty' CHECK (kind IN ('bounty','review')),   -- bounty = 悬赏仲裁；review = 评审异议仲裁（FR-RV-8）
  bounty_id           char(26) UNIQUE REFERENCES bounties(id),            -- 悬赏仲裁：每单只能申请一次
  claim_id            char(26) REFERENCES claims(id),                     -- 评审异议仲裁
  panel_id            char(26) UNIQUE REFERENCES review_panels(id),       -- 评审异议仲裁：每个评审团只能申请一次
  requested_by        char(26) REFERENCES users(id),                      -- 申请人：接单人（悬赏）或少数方评审员（评审异议）
  status              text NOT NULL DEFAULT 'accepted' CHECK (status IN ('accepted','awaiting_statements','mediating','deciding','closed')),
  round               smallint NOT NULL DEFAULT 0 CHECK (round BETWEEN 0 AND 3),
  outcome             text CHECK (outcome IN ('taker','poster','mediated','upheld','dismissed')),
  closed_by           text CHECK (closed_by IN ('mediation','vote','default')),     -- default = 陈述超时「视为败诉」自动结案
  ruling              text,
  compensation_hold   bigint NOT NULL DEFAULT 0 CHECK (compensation_hold >= 0),   -- 受理时从 bounties.compensation_hold 复制的快照（发布悬赏时已冻结的 20%）；评审异议仲裁恒为 0
  compensation        bigint NOT NULL DEFAULT 0 CHECK (compensation >= 0),        -- 实际划出的补偿：发起人败诉 = 冻结额，否则 0
  applicant_defaulted  boolean NOT NULL DEFAULT false,                    -- 申请人未在期限内陈述（悬赏仲裁：接单人；评审异议：少数方评审员）
  respondent_defaulted boolean NOT NULL DEFAULT false,                    -- 被申请人未在期限内陈述（悬赏仲裁：发起人；评审异议：无）
  due_at              timestamptz,
  version             integer NOT NULL DEFAULT 1,
  created_at          timestamptz NOT NULL DEFAULT now(),
  updated_at          timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT ck_arbitrations_closed CHECK ((status = 'closed') = (outcome IS NOT NULL)),
  CONSTRAINT ck_arbitrations_closed_by CHECK ((status = 'closed') = (closed_by IS NOT NULL)),
  CONSTRAINT ck_arbitrations_kind CHECK (
    (kind = 'bounty' AND bounty_id IS NOT NULL AND claim_id IS NULL AND panel_id IS NULL
       AND (outcome IS NULL OR outcome IN ('taker','poster','mediated'))
       AND (closed_by IS NULL OR closed_by IN ('mediation','vote','default')))
    OR
    (kind = 'review' AND bounty_id IS NULL AND claim_id IS NOT NULL AND panel_id IS NOT NULL AND requested_by IS NOT NULL
       AND compensation_hold = 0 AND compensation = 0 AND round = 0 AND respondent_defaulted = false
       AND (outcome IS NULL OR outcome IN ('upheld','dismissed'))
       AND (closed_by IS NULL OR closed_by IN ('vote','default')))
  ),
  CONSTRAINT ck_arbitrations_comp CHECK (compensation <= compensation_hold),
  CONSTRAINT ck_arbitrations_review_no_mediation CHECK (kind = 'bounty' OR status <> 'mediating')
);
CREATE INDEX idx_arbitrations_claim ON arbitrations (claim_id) WHERE claim_id IS NOT NULL;   -- 「该说法有没有进行中的评审异议仲裁」
CREATE INDEX idx_arbitrations_scan_due ON arbitrations (due_at) WHERE status <> 'closed';

CREATE TABLE arbitration_statements (                           -- 陈述（此前契约漏掉了存放处）
  id             char(26) PRIMARY KEY,
  arbitration_id char(26) NOT NULL REFERENCES arbitrations(id),
  user_id        char(26) NOT NULL REFERENCES users(id),
  body           text NOT NULL CHECK (char_length(body) BETWEEN 10 AND 2000),
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT uq_arbitration_statements UNIQUE (arbitration_id, user_id)      -- 每方只能提交一次
);

CREATE TABLE arbitration_members (
  id             char(26) PRIMARY KEY,
  arbitration_id char(26) NOT NULL REFERENCES arbitrations(id),
  arbitrator_id  char(26) NOT NULL REFERENCES users(id),
  status         text NOT NULL DEFAULT 'active' CHECK (status IN ('active','recused')),
  vote           text CHECK (vote IN ('taker','poster','uphold','dismiss')),   -- 悬赏仲裁 taker|poster；评审异议仲裁 uphold（支持异议）|dismiss（驳回异议），与 arbitrations.kind 一致由应用层保证
  reason         text CHECK (reason IS NULL OR char_length(reason) <= 1000),
  recuse_reason  text,
  voted_at       timestamptz,
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT uq_arbitration_members UNIQUE (arbitration_id, arbitrator_id),
  CONSTRAINT ck_arbitration_members_vote CHECK (status = 'active' OR vote IS NULL)
);
CREATE INDEX idx_arbitration_members_arbitrator ON arbitration_members (arbitrator_id, status);

CREATE TABLE arbitration_rounds (
  id             char(26) PRIMARY KEY,
  arbitration_id char(26) NOT NULL REFERENCES arbitrations(id),
  n              smallint NOT NULL CHECK (n BETWEEN 1 AND 3),
  ratio          smallint NOT NULL CHECK (ratio IN (70,60,50)),     -- 接单人分得比例（%）
  poster_resp    text CHECK (poster_resp IN ('accept','reject')),
  taker_resp     text CHECK (taker_resp IN ('accept','reject')),
  deadline       timestamptz NOT NULL,
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT uq_arbitration_rounds UNIQUE (arbitration_id, n)
);

-- ───────────────────────── 7.4 工单与后台 ─────────────────────────
CREATE TABLE tickets (
  id                char(26) PRIMARY KEY,
  kind              text NOT NULL CHECK (kind IN ('report','appeal','inquiry','certification','arbitration_request')),
  target_type       text CHECK (target_type IN ('claim','comment','bounty','user','ticket','certification','arbitration')),
  target_id         char(26),
  subject_user_id   char(26) REFERENCES users(id),             -- 被举报/被处理的用户
  creator_id        char(26) REFERENCES users(id),
  parent_ticket_id  char(26) REFERENCES tickets(id),           -- 申诉指向被申诉的工单
  status            text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','processing','done')),
  stage             text NOT NULL DEFAULT 'submitted' CHECK (stage IN ('submitted','ai_screening','human_review','resolved','closed')),
  owner_id          char(26) REFERENCES users(id),
  original_handler_id char(26) REFERENCES users(id),           -- 申诉：原处理人不能领取、复核
  ai_screening      jsonb,                                     -- AI 初筛结果，仅供参考
  resolution        jsonb,                                     -- {action, basis}
  due_at            timestamptz NOT NULL,                      -- SLA 截止
  resolved_at       timestamptz,
  version           integer NOT NULL DEFAULT 1,
  created_at        timestamptz NOT NULL DEFAULT now(),
  updated_at        timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT ck_tickets_owner CHECK (
    (status = 'pending' AND owner_id IS NULL) OR (status = 'processing' AND owner_id IS NOT NULL) OR status = 'done')   -- 处理完成后保留处理人
);
CREATE INDEX idx_tickets_queue ON tickets (kind, status, due_at);
CREATE INDEX idx_tickets_owner ON tickets (owner_id) WHERE status = 'processing';
CREATE INDEX idx_tickets_scan_due ON tickets (due_at) WHERE status IN ('pending','processing');
CREATE UNIQUE INDEX uq_tickets_open_report_target ON tickets (target_type, target_id) WHERE kind = 'report' AND status <> 'done';   -- 重复举报合并

ALTER TABLE certifications ADD CONSTRAINT fk_certifications_ticket FOREIGN KEY (ticket_id) REFERENCES tickets(id);
ALTER TABLE penalties ADD CONSTRAINT fk_penalties_ticket FOREIGN KEY (ticket_id) REFERENCES tickets(id);

CREATE TABLE ticket_logs (                                 -- 只追加
  id          char(26) PRIMARY KEY,
  ticket_id   char(26) NOT NULL REFERENCES tickets(id),
  actor_id    char(26),
  action      text NOT NULL,                                -- created, ai_screened, claimed, transferred, escalated, released, resolved, timed_out, appealed …
  from_status text,
  to_status   text,
  basis       text,
  created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_ticket_logs_ticket ON ticket_logs (ticket_id, created_at);

CREATE TABLE reports (
  id           char(26) PRIMARY KEY,
  target_type  text NOT NULL CHECK (target_type IN ('claim','comment','bounty','user')),
  target_id    char(26) NOT NULL,
  reporter_id  char(26) NOT NULL REFERENCES users(id),        -- 对被举报方匿名；查看举报人写审计
  category     text NOT NULL,
  detail       text CHECK (detail IS NULL OR char_length(detail) <= 1000),
  ticket_id    char(26) NOT NULL REFERENCES tickets(id),
  merged_into  char(26) REFERENCES reports(id),
  created_at   timestamptz NOT NULL DEFAULT now(),
  updated_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_reports_target ON reports (target_type, target_id);
CREATE INDEX idx_reports_reporter ON reports (reporter_id, created_at DESC);

CREATE TABLE approval_requests (
  id           char(26) PRIMARY KEY,
  type         text NOT NULL CHECK (type IN ('recompute','force_end','adjust')),
  target_type  text NOT NULL CHECK (target_type IN ('claim','bounty','ledger_account')),
  target_id    char(26) NOT NULL,
  applicant_id char(26) NOT NULL REFERENCES users(id),
  approver_id  char(26) REFERENCES users(id),
  status       text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','approved','rejected','expired')),
  payload      jsonb NOT NULL DEFAULT '{}',
  reason       text NOT NULL CHECK (char_length(reason) >= 10),
  ref_ticket_id char(26) REFERENCES tickets(id),
  expires_at   timestamptz NOT NULL,
  decided_at   timestamptz,
  version      integer NOT NULL DEFAULT 1,
  created_at   timestamptz NOT NULL DEFAULT now(),
  updated_at   timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT ck_approval_requests_distinct CHECK (approver_id IS NULL OR approver_id <> applicant_id)
);
CREATE UNIQUE INDEX uq_approval_requests_pending ON approval_requests (type, target_type, target_id) WHERE status = 'pending';

CREATE TABLE config_params (
  id          char(26) PRIMARY KEY,
  key         text NOT NULL UNIQUE,
  value       jsonb NOT NULL,
  description text,
  version     integer NOT NULL DEFAULT 1,
  changed_by  char(26),
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE config_versions (                             -- 每次修改写新版本，可回滚；只追加
  id          char(26) PRIMARY KEY,
  key         text NOT NULL,
  value       jsonb NOT NULL,
  version     integer NOT NULL,
  changed_by  char(26),
  created_at  timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT uq_config_versions UNIQUE (key, version)
);

CREATE TABLE shop_items (
  id          char(26) PRIMARY KEY,
  name        text NOT NULL,
  description text,
  price       bigint NOT NULL CHECK (price > 0),
  is_active   boolean NOT NULL DEFAULT true,
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE shop_orders (
  id          char(26) PRIMARY KEY,
  user_id     char(26) NOT NULL REFERENCES users(id),
  item_id     char(26) NOT NULL REFERENCES shop_items(id),
  price       bigint NOT NULL CHECK (price > 0),
  idem_key    text NOT NULL UNIQUE,
  txn_id      char(26) REFERENCES ledger_txns(id),
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE topup_orders (
  id          char(26) PRIMARY KEY,
  user_id     char(26) NOT NULL REFERENCES users(id),
  amount_cny  integer NOT NULL CHECK (amount_cny BETWEEN 10 AND 5000),
  points      bigint NOT NULL CHECK (points = amount_cny::bigint * 10),     -- 1 元 = 10 积分
  status      text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','paid','closed')),
  gateway_ref text UNIQUE,
  expires_at  timestamptz NOT NULL,                                          -- 30 分钟未回调则关闭
  paid_at     timestamptz,
  txn_id      char(26) REFERENCES ledger_txns(id),
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_topup_orders_scan ON topup_orders (expires_at) WHERE status = 'pending';

CREATE TABLE notifications (
  id         char(26) PRIMARY KEY,
  user_id    char(26) NOT NULL REFERENCES users(id),
  type       text NOT NULL,
  payload    jsonb NOT NULL DEFAULT '{}',
  read_at    timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_notifications_user_read ON notifications (user_id, read_at);

CREATE TABLE ai_traces (                                   -- 完整轨迹仅后台可读
  id          char(26) PRIMARY KEY,
  task        text NOT NULL CHECK (task IN ('precheck','summary','verify','report_screen','cert_screen','judge_same_claim','format_repair')),
  bounty_id   char(26) REFERENCES bounties(id),
  claim_id    char(26) REFERENCES claims(id),
  model       text NOT NULL,
  steps       jsonb NOT NULL DEFAULT '[]',
  tokens_in   integer NOT NULL DEFAULT 0,
  tokens_out  integer NOT NULL DEFAULT 0,
  cost_micro_cny bigint NOT NULL DEFAULT 0,                  -- 成本以「百万分之一元」整数记录，避免浮点
  error       text,
  created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_ai_traces_bounty ON ai_traces (bounty_id);
CREATE INDEX idx_ai_traces_time ON ai_traces (created_at DESC);

CREATE TABLE audit_logs (                                  -- 只追加；应用层和数据库权限都禁止 update/delete
  id          char(26) PRIMARY KEY,
  actor_id    char(26),
  action      text NOT NULL,
  target_type text,
  target_id   char(26),
  detail      jsonb NOT NULL DEFAULT '{}',
  ip          inet,
  created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_audit_logs_actor ON audit_logs (actor_id, created_at DESC);
CREATE INDEX idx_audit_logs_target ON audit_logs (target_type, target_id);

-- ───────────────────────── 12 埋点（按日分区，明细保留 90 天） ─────────────────────────
CREATE TABLE telemetry_events (
  event_id     uuid NOT NULL,
  event_name   text NOT NULL,
  event_time   timestamptz NOT NULL,
  received_at  timestamptz NOT NULL DEFAULT now(),
  user_id      char(26),
  anon_id      text,
  session_id   text,
  client       text NOT NULL CHECK (client IN ('plugin','web','admin','server')),
  app_version  text,
  request_id   text,
  props        jsonb NOT NULL DEFAULT '{}',
  PRIMARY KEY (event_id, event_time)                       -- 分区键必须在主键内；消费者 INSERT … ON CONFLICT DO NOTHING
) PARTITION BY RANGE (event_time);
CREATE TABLE telemetry_events_default PARTITION OF telemetry_events DEFAULT;   -- worker 每天提前创建次日分区，旧分区按 90 天 DROP
CREATE INDEX idx_telemetry_events_name_time ON telemetry_events (event_name, event_time);

CREATE TABLE telemetry_daily_summary (
  day         date NOT NULL,
  event_name  text NOT NULL,
  client      text NOT NULL,
  cnt         bigint NOT NULL,
  uniq_users  bigint NOT NULL DEFAULT 0,
  uniq_anon   bigint NOT NULL DEFAULT 0,
  PRIMARY KEY (day, event_name, client)
);

-- ───────────────────────── 触发器：只追加、借贷平衡、updated_at ─────────────────────────
CREATE TRIGGER trg_ledger_entries_append_only BEFORE UPDATE OR DELETE ON ledger_entries FOR EACH ROW EXECUTE FUNCTION forbid_update_delete();
CREATE TRIGGER trg_ledger_txns_append_only BEFORE UPDATE OR DELETE ON ledger_txns FOR EACH ROW EXECUTE FUNCTION forbid_update_delete();
CREATE TRIGGER trg_reputation_events_append_only BEFORE UPDATE OR DELETE ON reputation_events FOR EACH ROW EXECUTE FUNCTION forbid_update_delete();
CREATE TRIGGER trg_bounty_events_append_only BEFORE UPDATE OR DELETE ON bounty_events FOR EACH ROW EXECUTE FUNCTION forbid_update_delete();
CREATE TRIGGER trg_ticket_logs_append_only BEFORE UPDATE OR DELETE ON ticket_logs FOR EACH ROW EXECUTE FUNCTION forbid_update_delete();
CREATE TRIGGER trg_config_versions_append_only BEFORE UPDATE OR DELETE ON config_versions FOR EACH ROW EXECUTE FUNCTION forbid_update_delete();
CREATE TRIGGER trg_audit_logs_append_only BEFORE UPDATE OR DELETE ON audit_logs FOR EACH ROW EXECUTE FUNCTION forbid_update_delete();

-- 同一 txn 的借方合计必须等于贷方合计；在事务提交时检查（延迟约束触发器）
CREATE FUNCTION ledger_assert_txn_balanced() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE diff bigint;
BEGIN
  SELECT COALESCE(SUM(CASE direction WHEN 'debit' THEN amount ELSE -amount END), 0)
    INTO diff FROM ledger_entries WHERE txn_id = NEW.txn_id;
  IF diff <> 0 THEN
    RAISE EXCEPTION 'ledger txn % is not balanced (debit - credit = %)', NEW.txn_id, diff USING ERRCODE = 'check_violation';
  END IF;
  RETURN NULL;
END $$;
CREATE CONSTRAINT TRIGGER trg_ledger_entries_balanced AFTER INSERT ON ledger_entries
  DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION ledger_assert_txn_balanced();

-- 不能打赏自己的证据（FR-CL-6）
CREATE FUNCTION tips_assert_not_self() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF EXISTS (SELECT 1 FROM evidences e WHERE e.id = NEW.evidence_id AND e.author_id = NEW.from_user) THEN
    RAISE EXCEPTION 'cannot tip own evidence' USING ERRCODE = 'check_violation';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER trg_tips_not_self BEFORE INSERT ON tips FOR EACH ROW EXECUTE FUNCTION tips_assert_not_self();

-- 申诉复核人不能是原处理人（FR-MD-5）在应用层 + tickets 领取 SQL 条件里校验；此处不重复。

-- 给所有带 updated_at 的普通表挂 updated_at 触发器
DO $$
DECLARE r record;
BEGIN
  FOR r IN
    SELECT c.table_name
      FROM information_schema.columns c
      JOIN information_schema.tables t ON t.table_schema = c.table_schema AND t.table_name = c.table_name
     -- current_schema(), not 'public': the same on a real database (the migrations run in public), and a run in a
     -- throwaway schema (TestNfrSkel_MigrationsRoundTrip) touches only its own tables. With 'public' it also listed the
     -- tables a later migration had added to public (0022: admin_second_factors, ledger_freezes) and failed on them.
     WHERE c.table_schema = current_schema() AND c.column_name = 'updated_at' AND t.table_type = 'BASE TABLE'
  LOOP
    EXECUTE format('CREATE TRIGGER trg_%I_touch BEFORE UPDATE ON %I FOR EACH ROW EXECUTE FUNCTION touch_updated_at()', r.table_name, r.table_name);
  END LOOP;
END $$;

-- ───────────────────────── 中文注释（给人和 agent 对照规格） ─────────────────────────
COMMENT ON TABLE users IS '用户（kind=ai 为 UTrust AI 代理用户）';
COMMENT ON TABLE user_settings IS '插件隐私设置（FR-PL-4）';
COMMENT ON TABLE certifications IS '认证申请（实名、领域、媒体），材料加密，仅审核员可读';
COMMENT ON TABLE user_domain_reputation IS '用户按领域的信誉分（由 reputation_events 累加得到）';
COMMENT ON TABLE reputation_events IS '信誉流水，只追加；重算写新事件';
COMMENT ON TABLE service_ratings IS '悬赏验收后互评的服务评分，不影响信誉';
COMMENT ON TABLE penalties IS '处罚执行记录（处罚表 FR-MD-4）';
COMMENT ON TABLE claims IS '说法；verdict_state 见 state-machines.md §3；hot_score 可重建';
COMMENT ON TABLE claim_sources IS '网址与说法的绑定，(url_hash, claim_id) 唯一';
COMMENT ON TABLE evidences IS '证据，必须有来源链接或材料';
COMMENT ON TABLE evidence_materials IS '证据上传材料（MinIO），最多 5 个，每个 ≤ 10 MB';
COMMENT ON TABLE votes IS '点赞（喜爱度）和可信度投票，一人每类一票';
COMMENT ON TABLE comments IS '评论（与证据分表）';
COMMENT ON TABLE tips IS '打赏证据，idem_key 唯一';
COMMENT ON TABLE review_panels IS '评审团（3 人），同一说法同时只有一个进行中；2:1（属实对不实）时记录落单评审员的异议资格';
COMMENT ON TABLE review_votes IS '评审员投票和署名理由';
COMMENT ON TABLE favourites IS '收藏说法/悬赏';
COMMENT ON TABLE ledger_accounts IS '积分账户（credit-normal，用户账户余额不能为负）';
COMMENT ON TABLE ledger_txns IS '一笔业务记账，biz_key 唯一保证重复请求不重复入账';
COMMENT ON TABLE ledger_entries IS '复式分录，只追加，同 txn 借贷平衡';
COMMENT ON TABLE idempotency_keys IS 'API 幂等键，保留 ≥ 7 天';
COMMENT ON TABLE outbox_events IS '事务发件箱，worker 中继到 Kafka';
COMMENT ON TABLE processed_events IS '消费者幂等表';
COMMENT ON TABLE bounties IS '悬赏；状态机见 state-machines.md §1';
COMMENT ON TABLE bounty_events IS '悬赏状态转换日志，只追加';
COMMENT ON TABLE bounty_submissions IS '接单人每次提交（最多 3 次）和 AI 初审结果';
COMMENT ON TABLE arbitrations IS '仲裁：悬赏仲裁每单一次，评审异议仲裁每个评审团一次；状态机见 §2';
COMMENT ON TABLE arbitration_statements IS '仲裁陈述，每方一份，不可修改';
COMMENT ON TABLE arbitration_members IS '仲裁员及其投票、回避';
COMMENT ON TABLE arbitration_rounds IS '调解轮次（最多 3 轮，接单人比例 70/60/50）';
COMMENT ON TABLE tickets IS '后台工单（举报、申诉、咨询、认证、仲裁申请）；领取用 version 乐观锁';
COMMENT ON TABLE ticket_logs IS '工单操作日志，只追加';
COMMENT ON TABLE reports IS '举报明细（对被举报方匿名），同对象合并到同一工单';
COMMENT ON TABLE approval_requests IS '二人审批：定论重算、强制结束、调账';
COMMENT ON TABLE config_params IS '规则参数（可回滚）';
COMMENT ON TABLE config_versions IS '参数历史版本，只追加';
COMMENT ON TABLE shop_items IS '积分商城虚拟商品（不限量）';
COMMENT ON TABLE shop_orders IS '商城订单，idem_key 唯一';
COMMENT ON TABLE topup_orders IS '模拟充值订单，30 分钟未回调关闭';
COMMENT ON TABLE notifications IS '站内通知';
COMMENT ON TABLE ai_traces IS 'AI 核实完整轨迹与成本，仅后台可读';
COMMENT ON TABLE audit_logs IS '审计日志，只追加，仅超管可读';
COMMENT ON TABLE telemetry_events IS '埋点明细，按日分区，保留 90 天';
COMMENT ON TABLE telemetry_daily_summary IS '埋点每日汇总';
