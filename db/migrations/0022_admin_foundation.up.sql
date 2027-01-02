-- 0022_admin_foundation.up.sql — 后台地基：后台角色、二次验证、受信任设备、调账记录、对账冻结、参数历史补全
-- Drafted by agent a1 and proven on a scratch schema (up, down, up; #309); moved here unchanged by the owner (contract 50).
-- Decisions: CI-A-035 (admin accounts, TOTP, trusted devices, refresh tokens), CI-A-036 (config history and reason),
-- CI-A-037 (ledger_adjustments, ledger_freezes), notes 1 to 10 of the #303 report.
-- Nothing here moves points. New tables: 5 (45 -> 50). New config_params rows: 1 (94 -> 95).

-- ───────────────────────── admin accounts (CI-A-035 (1)) ─────────────────────────
-- An admin account is an ordinary users row with at least one row here. Created by `api admin-create` (the first
-- superadmin, granted_by NULL) or granted by a superadmin (granted_by set). Revoking a role deletes its row; both are
-- audited in audit_logs. The application refuses kind=ai users; a CHECK cannot read users.kind.
CREATE TABLE admin_roles (
  user_id    char(26) NOT NULL REFERENCES users(id),
  role       text NOT NULL CHECK (role IN ('moderator','superadmin','finance','ops')),
  granted_by char(26) REFERENCES users(id),
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, role)
);

-- ───────────────────────── second factor: TOTP (CI-A-035 (2), note 6) ─────────────────────────
-- One TOTP secret per admin (RFC 6238: 6 digits, 30 s steps, HMAC-SHA1). Only the sealed secret is stored, in the
-- format of the certification details (server/internal/account/certcrypt.go): one version byte that names the key,
-- a 12-byte random nonce, then the AES-256-GCM ciphertext with its 16-byte tag; the 20-byte secret (RFC 4226's
-- recommended length, always 20 here) seals to 1 + 12 + 20 + 16 = 49 bytes. user_id is bound as additional data, so a
-- sealed secret copied to another admin's row does not open. The key is an environment variable of its own (not
-- YT_CERT_DETAIL_KEY), never in the database. last_used_step is the 30 s step of the last accepted
-- code: a code whose step is not greater is refused, so one code signs in once.
CREATE TABLE admin_second_factors (
  user_id        char(26) PRIMARY KEY REFERENCES users(id),
  secret_enc     bytea NOT NULL CHECK (octet_length(secret_enc) >= 49),
  last_used_step bigint NOT NULL DEFAULT 0 CHECK (last_used_step >= 0),
  version        integer NOT NULL DEFAULT 1,
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now()
);

-- ───────────────────────── trusted devices (CI-A-035 (2) (a), note 7) ─────────────────────────
-- A device is trusted once it was enrolled with a correct code and trust_device=true. The device token (32 random
-- bytes) lives in the cookie yt_admin_device or in the body (body mode); only its SHA-256 is stored. Valid until
-- expires_at = enrolment + auth.admin_trusted_device_days; revoking sets revoked_at. At most 5 live devices per admin
-- (revoked_at IS NULL AND expires_at > now()): checked in code after locking the admin's admin_second_factors row.
CREATE TABLE admin_devices (
  id         char(26) PRIMARY KEY,
  user_id    char(26) NOT NULL REFERENCES users(id),
  token_hash bytea NOT NULL CHECK (octet_length(token_hash) = 32),
  created_at timestamptz NOT NULL DEFAULT now(),
  expires_at timestamptz NOT NULL,
  revoked_at timestamptz,
  CONSTRAINT uq_admin_devices_token UNIQUE (token_hash),
  CONSTRAINT ck_admin_devices_expiry CHECK (expires_at > created_at),
  CONSTRAINT ck_admin_devices_revoked CHECK (revoked_at IS NULL OR revoked_at >= created_at)
);
CREATE INDEX idx_admin_devices_user_live ON admin_devices (user_id) WHERE revoked_at IS NULL;

-- ───────────────────────── adjustments (CI-A-037 (1)-(3), (6), notes 3 and 4) ─────────────────────────
-- One row per POSTED adjustment, both paths (<= approval.adjust_threshold_points at once; above it when the approval
-- is approved). Append-only. The posting P-ADJUST has biz_key adjust:{id}:post and txn_id is its ledger_txns row.
-- account_id is a user's available account (checked in code: ledger_accounts.kind is another table). credit = points
-- to the user (platform_payable -> user.available); debit = points from the user (user.available -> platform_payable).
-- The reference: ref_order_id (a topup_orders or shop_orders id, so no foreign key; ref_order_kind says which) or
-- ref_ticket_id; until tickets are restored the API requires the order. approval_id is UNIQUE: one approval posts
-- at most once. The threshold is not repeated here (one fact, one place, docs/conventions.md §14): the reconciliation
-- checks that every row above it has an approved approval.
CREATE TABLE ledger_adjustments (
  id             char(26) PRIMARY KEY,
  account_id     char(26) NOT NULL REFERENCES ledger_accounts(id),
  direction      text NOT NULL CHECK (direction IN ('credit','debit')),
  amount         bigint NOT NULL CHECK (amount > 0),
  reason         text NOT NULL CHECK (char_length(reason) BETWEEN 10 AND 500),
  ref_ticket_id  char(26) REFERENCES tickets(id),
  ref_order_kind text CHECK (ref_order_kind IN ('topup','shop')),
  ref_order_id   char(26),
  applicant_id   char(26) NOT NULL REFERENCES users(id),
  approval_id    char(26) REFERENCES approval_requests(id),
  txn_id         char(26) NOT NULL REFERENCES ledger_txns(id),
  created_at     timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT uq_ledger_adjustments_txn UNIQUE (txn_id),
  CONSTRAINT uq_ledger_adjustments_approval UNIQUE (approval_id),
  CONSTRAINT ck_ledger_adjustments_ref CHECK (ref_order_id IS NOT NULL OR ref_ticket_id IS NOT NULL),
  CONSTRAINT ck_ledger_adjustments_order_kind CHECK ((ref_order_id IS NULL) = (ref_order_kind IS NULL))
);
CREATE INDEX idx_ledger_adjustments_account ON ledger_adjustments (account_id, created_at DESC);
CREATE TRIGGER trg_ledger_adjustments_append_only BEFORE UPDATE OR DELETE ON ledger_adjustments
  FOR EACH ROW EXECUTE FUNCTION forbid_update_delete();

-- ───────────────────────── reconciliation freeze (CI-A-037 (7), docs/deferred.md row 26, note 5) ─────────────────────────
-- A freeze is per user, not on ledger_accounts: it stops the user's spending (createBounty, tipEvidence,
-- createShopOrder answer 403 ACCOUNT_FROZEN); points coming in and adjustments are never refused. Written by the
-- reconciliation (daily job and adminReconcile) for a difference that can be traced to one user; diff_kind is the
-- reconciliation's kind and diff_ref its ref (an account, txn, order, tip or user id). Global kinds
-- (total_balance_sum, consumption_invariant) and platform-only kinds (income_debited, income_source) alert only and
-- never appear here. A new reconciliation kind that can be traced to one user (for example one PR 4 adds for
-- adjustments) needs a migration that widens this CHECK. At most one active freeze per user. Lifting (finance or superadmin, reason >= 10 characters)
-- sets status, lifted_by, lifted_at and lift_reason together; forced = a superadmin lifted it while a difference
-- remained.
CREATE TABLE ledger_freezes (
  id          char(26) PRIMARY KEY,
  user_id     char(26) NOT NULL REFERENCES users(id),
  diff_kind   text NOT NULL CHECK (diff_kind IN ('negative_balance','entries_sum','balance_available','balance_frozen',
                'consumption','tip','tip_receiver','topup_order','topup_order_txn','txn_unbalanced')),
  diff_ref    text NOT NULL CHECK (char_length(diff_ref) BETWEEN 1 AND 64),
  status      text NOT NULL DEFAULT 'active' CHECK (status IN ('active','lifted')),
  lifted_by   char(26) REFERENCES users(id),
  lifted_at   timestamptz,
  lift_reason text CHECK (lift_reason IS NULL OR char_length(lift_reason) BETWEEN 10 AND 500),
  forced      boolean NOT NULL DEFAULT false,
  version     integer NOT NULL DEFAULT 1,
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT ck_ledger_freezes_lifted CHECK (
    (status = 'lifted') = (lifted_by IS NOT NULL AND lifted_at IS NOT NULL AND lift_reason IS NOT NULL)),
  CONSTRAINT ck_ledger_freezes_lifted_nulls CHECK (
    status = 'lifted' OR (lifted_by IS NULL AND lifted_at IS NULL AND lift_reason IS NULL)),
  CONSTRAINT ck_ledger_freezes_forced CHECK (NOT forced OR status = 'lifted')
);
CREATE UNIQUE INDEX uq_ledger_freezes_active ON ledger_freezes (user_id) WHERE status = 'active';
CREATE INDEX idx_ledger_freezes_list ON ledger_freezes (status, created_at DESC, id DESC);

-- updated_at triggers, as 0001 sets them for every table that has the column
CREATE TRIGGER trg_admin_second_factors_touch BEFORE UPDATE ON admin_second_factors
  FOR EACH ROW EXECUTE FUNCTION touch_updated_at();
CREATE TRIGGER trg_ledger_freezes_touch BEFORE UPDATE ON ledger_freezes
  FOR EACH ROW EXECUTE FUNCTION touch_updated_at();

-- ───────────────────────── approval decision note (found while drafting, not in the decisions) ─────────────────────────
-- DecisionRequest.note and the 'target_state_changed' of docs/state-machines.md §5 have no column today: reason is the
-- applicant's (>= 10 characters) and must not be overwritten. Shown as Approval.decision_note.
ALTER TABLE approval_requests ADD COLUMN decision_note text
  CONSTRAINT ck_approval_requests_decision_note CHECK (decision_note IS NULL OR char_length(decision_note) <= 500);

-- ───────────────────────── parameter history (CI-A-036 (2), (3), notes 1, 2 and 8) ─────────────────────────
-- The reason of ConfigPut and ConfigRollback (required by the API, 5 to 200 characters), shown in the versions list.
-- Rows written before this migration (and the back-filled rows below) have none. config_versions stays append-only:
-- adding a column does not fire the row trigger.
ALTER TABLE config_versions ADD COLUMN reason text
  CONSTRAINT ck_config_versions_reason CHECK (reason IS NULL OR char_length(reason) BETWEEN 5 AND 200);

-- The parameter of the admin refresh token (CI-A-035 (2), tokens (a)).
INSERT INTO config_params (id, key, value, description) VALUES
  ('01CFG000000000000000000095', 'auth.admin_refresh_ttl_hours', '8'::jsonb, '后台刷新令牌有效期（小时，一个班次）；到期后重新登录并输入验证码');

-- auth.admin_trusted_device_days is decided now (CI-A-035 (2), 30 days): the [PROPOSED] mark leaves its description.
UPDATE config_params SET description = '后台受信任设备有效期（天）；设备由二次验证登记，每人最多 5 台'
 WHERE id = '01CFG000000000000000000079';

-- Version-1 history for every parameter added after 0002 (0005, 0006, 0007, 0011, 0014, 0019: 9 keys) and for the
-- new one, with the id scheme of 0002 ('01CFV' || the digits of the config_params id). Listed by id so that the down
-- migration removes exactly these rows; NOT EXISTS skips a key whose current version has a history row already.
INSERT INTO config_versions (id, key, value, version)
SELECT '01CFV' || substr(p.id, 6), p.key, p.value, p.version
  FROM config_params p
 WHERE p.id IN ('01CFG000000000000000000086','01CFG000000000000000000087','01CFG000000000000000000088',
                '01CFG000000000000000000089','01CFG000000000000000000090','01CFG000000000000000000091',
                '01CFG000000000000000000092','01CFG000000000000000000093','01CFG000000000000000000094',
                '01CFG000000000000000000095')
   AND NOT EXISTS (SELECT 1 FROM config_versions v WHERE v.key = p.key AND v.version = p.version);

COMMENT ON TABLE admin_roles IS '后台角色：有一行就是后台账号（CI-A-035）';
COMMENT ON TABLE admin_second_factors IS '后台二次验证（TOTP），只存密文（CI-A-035）';
COMMENT ON TABLE admin_devices IS '后台受信任设备，只存设备令牌的 SHA-256（CI-A-035）';
COMMENT ON TABLE ledger_adjustments IS '已入账的调账，只追加（CI-A-037）';
COMMENT ON TABLE ledger_freezes IS '对账差异导致的用户积分冻结（CI-A-037，deferred 第 26 项）';
