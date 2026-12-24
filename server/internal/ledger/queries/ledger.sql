-- name: InsertTxn :one
-- biz_key is unique: a repeated posting returns no row and the caller reads the first txn (idempotent no-op).
INSERT INTO ledger_txns (id, biz_key, biz_type, ref_type, ref_id)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (biz_key) DO NOTHING
RETURNING id;

-- name: GetTxnByBizKey :one
SELECT id, biz_type, ref_type, ref_id FROM ledger_txns WHERE biz_key = $1;

-- name: TxnEntries :many
SELECT a.owner_id, a.kind, e.direction, e.amount
FROM ledger_entries e JOIN ledger_accounts a ON a.id = e.account_id
WHERE e.txn_id = $1;

-- name: EnsureUserAccount :exec
INSERT INTO ledger_accounts (id, owner_type, owner_id, kind)
VALUES ($1, 'user', $2, $3)
ON CONFLICT (owner_type, (COALESCE(owner_id, '')), kind) DO NOTHING;

-- name: ResolveAccounts :many
-- The user accounts of the given owners plus every platform/external account (there are three).
SELECT id, owner_type, owner_id, kind
FROM ledger_accounts
WHERE (owner_type = 'user' AND owner_id = ANY(@user_ids::bpchar[])) OR owner_type <> 'user';

-- name: LockAccounts :many
-- Row locks in ascending id order (AGENTS.md §8): two postings that touch the same accounts cannot deadlock.
SELECT id, owner_type, kind, balance
FROM ledger_accounts
WHERE id = ANY(@ids::bpchar[])
ORDER BY id
FOR UPDATE;

-- name: AddBalance :exec
UPDATE ledger_accounts SET balance = balance + @delta, version = version + 1 WHERE id = @id;

-- name: InsertEntry :exec
INSERT INTO ledger_entries (id, txn_id, account_id, direction, amount, ref_type, ref_id)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: UserBalances :many
SELECT kind, balance, updated_at FROM ledger_accounts WHERE owner_type = 'user' AND owner_id = $1;

-- name: ListUserEntries :many
SELECT e.id, e.txn_id, t.biz_type, t.biz_key, e.ref_type, e.ref_id, a.kind AS account_kind, e.direction, e.amount, e.created_at
FROM ledger_entries e
JOIN ledger_accounts a ON a.id = e.account_id
JOIN ledger_txns t ON t.id = e.txn_id
WHERE a.owner_type = 'user' AND a.owner_id = @user_id
ORDER BY e.created_at DESC, e.id DESC
LIMIT @lim OFFSET @off;

-- name: CountUserEntries :one
SELECT count(*) FROM ledger_entries e
JOIN ledger_accounts a ON a.id = e.account_id
WHERE a.owner_type = 'user' AND a.owner_id = $1;

-- name: InsertTopupOrder :one
INSERT INTO topup_orders (id, user_id, amount_cny, points, status, expires_at)
VALUES ($1, $2, $3, $4, 'pending', $5)
RETURNING id, user_id, amount_cny, points, status, gateway_ref, expires_at, paid_at, txn_id;

-- name: GetTopupOrder :one
SELECT id, user_id, amount_cny, points, status, gateway_ref, expires_at, paid_at, txn_id
FROM topup_orders WHERE id = $1;

-- name: LockTopupOrder :one
SELECT id, user_id, amount_cny, points, status, gateway_ref, expires_at, paid_at, txn_id
FROM topup_orders WHERE id = $1 FOR UPDATE;

-- name: MarkTopupPaid :execrows
-- pending -> paid (docs/state-machines.md §6); the status condition makes a second callback touch 0 rows.
UPDATE topup_orders SET status = 'paid', gateway_ref = $2, paid_at = $3, txn_id = $4
WHERE id = $1 AND status = 'pending';

-- name: LockExpiredTopups :many
-- Timeout scan (docs/conventions.md §2): rows another worker or a callback holds are skipped, not waited for.
SELECT id FROM topup_orders
WHERE status = 'pending' AND expires_at <= @now
ORDER BY expires_at
LIMIT @lim
FOR UPDATE SKIP LOCKED;

-- name: CloseTopup :execrows
-- pending -> closed after the close window, no posting (docs/state-machines.md §6).
UPDATE topup_orders SET status = 'closed' WHERE id = $1 AND status = 'pending' AND expires_at <= @now;

-- name: InsertTip :one
-- P-TIP (FR-CL-6). idem_key is unique: a second insert of the same key returns no row and the caller reads the
-- first tip. The trigger trg_tips_not_self refuses a tip on the tipper's own evidence (check_violation).
INSERT INTO tips (id, evidence_id, from_user, amount, idem_key)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (idem_key) DO NOTHING
RETURNING id;

-- name: GetTipByIdemKey :one
SELECT id, evidence_id, from_user, amount FROM tips WHERE idem_key = $1;

-- name: UserAvailable :one
SELECT COALESCE((SELECT balance FROM ledger_accounts
                 WHERE owner_type = 'user' AND owner_id = $1 AND kind = 'available'), 0)::bigint AS balance;

-- name: TipTotals :many
-- Σ tips per evidence (Evidence.tips_total); evidences without a tip are absent.
SELECT evidence_id, SUM(amount)::bigint AS total FROM tips
WHERE evidence_id = ANY(@evidence_ids::bpchar[])
GROUP BY evidence_id;
