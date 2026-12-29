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

-- name: ListActiveShopItems :many
-- FR-AC-4: the items on sale (unlimited, no stock), cheapest first. description is nullable in the table and
-- required in ShopItem: an item without one shows the empty string.
SELECT id, name, COALESCE(description, '')::text AS description, price
FROM shop_items WHERE is_active
ORDER BY price, id;

-- name: GetActiveShopItem :one
-- The item an order is for, read inside the order's transaction; an inactive item is not for sale. FOR SHARE: a
-- withdrawal or a price change (back office, later) cannot commit between this read and the posting.
SELECT id, name, price FROM shop_items WHERE id = $1 AND is_active FOR SHARE;

-- name: InsertShopOrder :one
-- P-SHOP (FR-AC-4). idem_key is unique over all users (ShopIdem joins the user's id and the Idempotency-Key): a
-- second insert of the same key returns no row and the caller reads the first order.
INSERT INTO shop_orders (id, user_id, item_id, price, idem_key)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (idem_key) DO NOTHING
RETURNING id, created_at;

-- name: GetShopOrderByIdemKey :one
SELECT o.id, o.user_id, o.item_id, o.price, o.txn_id, o.created_at, i.name AS item_name
FROM shop_orders o JOIN shop_items i ON i.id = o.item_id
WHERE o.idem_key = $1;

-- name: SetShopOrderTxn :execrows
-- The txn of P-SHOP, written once, in the transaction that created the order.
UPDATE shop_orders SET txn_id = $2, updated_at = now() WHERE id = $1 AND txn_id IS NULL;

-- name: ListUserShopOrders :many
-- listShopOrders: the caller's orders, newest first; item_name is the item's name now (CI-O-008 (4)).
SELECT o.id, o.item_id, i.name AS item_name, o.price, o.created_at
FROM shop_orders o JOIN shop_items i ON i.id = o.item_id
WHERE o.user_id = @user_id
ORDER BY o.created_at DESC, o.id DESC
LIMIT @lim OFFSET @off;

-- name: CountUserShopOrders :one
SELECT count(*) FROM shop_orders WHERE user_id = $1;

-- Reconciliation (docs/state-machines.md §7, NFR-CONS, CI-A-008). Every query is read-only. user_ids NULL = every
-- user (the daily job); a list = only those users (tests in a shared database). bpchar[] so the owner_id indexes apply.

-- name: ReconcileBalanceSum :one
-- Σ over all accounts; must be 0 (every posting is balanced).
SELECT COALESCE(SUM(balance), 0)::bigint AS total FROM ledger_accounts;

-- name: ReconcileUnbalancedTxns :many
-- Every txn_id whose debits differ from its credits (the deferred trigger refuses them at commit; this is the check).
SELECT txn_id,
       COALESCE(SUM(amount) FILTER (WHERE direction = 'debit'), 0)::bigint AS debits,
       COALESCE(SUM(amount) FILTER (WHERE direction = 'credit'), 0)::bigint AS credits
FROM ledger_entries
GROUP BY txn_id
HAVING COALESCE(SUM(amount) FILTER (WHERE direction = 'debit'), 0) <> COALESCE(SUM(amount) FILTER (WHERE direction = 'credit'), 0)
ORDER BY txn_id;

-- name: ReconcileUserAccounts :many
-- Each user account: the cached balance next to Σ credits − Σ debits of its entries.
SELECT a.owner_id::text AS user_id, a.kind, a.balance,
       COALESCE(SUM(CASE e.direction WHEN 'credit' THEN e.amount ELSE -e.amount END), 0)::bigint AS entries_sum
FROM ledger_accounts a LEFT JOIN ledger_entries e ON e.account_id = a.id
WHERE a.owner_type = 'user'
  AND (sqlc.narg('user_ids')::bpchar[] IS NULL OR a.owner_id = ANY(sqlc.narg('user_ids')::bpchar[]))
GROUP BY a.id
ORDER BY a.owner_id, a.kind;

-- name: ReconcileUserRecords :many
-- Per user, from this module's business tables: paid top-ups, tips sent, shop orders (consumption; an order is
-- written in the P-SHOP transaction, so one without a txn shows as a consumption difference).
SELECT x.user_id::text AS user_id, SUM(x.topups)::bigint AS topups, SUM(x.tips_out)::bigint AS tips_out,
       SUM(x.shop)::bigint AS shop
FROM (
  SELECT user_id, points AS topups, 0::bigint AS tips_out, 0::bigint AS shop FROM topup_orders WHERE status = 'paid'
  UNION ALL
  SELECT from_user, 0, amount, 0 FROM tips
  UNION ALL
  SELECT user_id, 0, 0, price FROM shop_orders
) x
WHERE sqlc.narg('user_ids')::bpchar[] IS NULL OR x.user_id = ANY(sqlc.narg('user_ids')::bpchar[])
GROUP BY x.user_id
ORDER BY x.user_id;

-- name: ReconcileUserEntryFlows :many
-- Per user, from the ledger: tips received (credits of P-TIP; the author is module B's data) and the net of P-ADJUST
-- (no adjustment records exist yet, FR-AD-7).
SELECT a.owner_id::text AS user_id,
       COALESCE(SUM(e.amount) FILTER (WHERE t.biz_type = 'tip' AND e.direction = 'credit'), 0)::bigint AS tips_in,
       COALESCE(SUM(CASE e.direction WHEN 'credit' THEN e.amount ELSE -e.amount END)
                FILTER (WHERE t.biz_type = 'adjust'), 0)::bigint AS adjust
FROM ledger_accounts a
JOIN ledger_entries e ON e.account_id = a.id
JOIN ledger_txns t ON t.id = e.txn_id
WHERE a.owner_type = 'user' AND t.biz_type IN ('tip', 'adjust')
  AND (sqlc.narg('user_ids')::bpchar[] IS NULL OR a.owner_id = ANY(sqlc.narg('user_ids')::bpchar[]))
GROUP BY a.owner_id
ORDER BY a.owner_id;

-- name: ReconcileIncomeTxns :many
-- Every txn that touches platform_income (of a user in scope): what it credited and debited there, and who it debited.
-- Consumption is a leg that credits platform_income from a user account; legs are not stored as pairs, so a txn
-- counts as consumption of its debited user when that user is the only one it debits and it debits no other
-- platform or external account (debit_users = 1, other_debits = 0); anything else is reported.
WITH inc AS (
  SELECT e.txn_id,
         COALESCE(SUM(e.amount) FILTER (WHERE e.direction = 'credit'), 0)::bigint AS credited,
         COALESCE(SUM(e.amount) FILTER (WHERE e.direction = 'debit'), 0)::bigint AS debited
  FROM ledger_entries e JOIN ledger_accounts a ON a.id = e.account_id
  WHERE a.kind = 'platform_income'
  GROUP BY e.txn_id)
SELECT inc.txn_id, inc.credited, inc.debited, d.user_id, d.debit_users, d.other_debits
FROM inc
CROSS JOIN LATERAL (
  SELECT COALESCE(MIN(a.owner_id), '')::text AS user_id, -- '' = the txn debits no user
         COUNT(DISTINCT a.owner_id) AS debit_users,
         COUNT(*) FILTER (WHERE a.owner_type <> 'user' AND a.kind <> 'platform_income') AS other_debits
  FROM ledger_entries e JOIN ledger_accounts a ON a.id = e.account_id
  WHERE e.txn_id = inc.txn_id AND e.direction = 'debit') d
WHERE sqlc.narg('user_ids')::bpchar[] IS NULL OR EXISTS (
  SELECT 1 FROM ledger_entries e JOIN ledger_accounts a ON a.id = e.account_id
  WHERE e.txn_id = inc.txn_id AND a.owner_type = 'user' AND a.owner_id = ANY(sqlc.narg('user_ids')::bpchar[]))
ORDER BY inc.txn_id;

-- name: ReconcileTopupOrders :many
-- An order where "paid" and "exactly one credit txn, the one the order points to" disagree (pending and closed
-- orders have none).
SELECT o.id, o.status, COALESCE(x.n, 0)::bigint AS n, (o.txn_id IS NOT DISTINCT FROM x.tid) AS txn_matches
FROM topup_orders o
LEFT JOIN (
  SELECT ref_id, count(*) AS n, MIN(id) AS tid FROM ledger_txns WHERE biz_type = 'topup' GROUP BY ref_id) x
  ON x.ref_id = o.id
WHERE (sqlc.narg('user_ids')::bpchar[] IS NULL OR o.user_id = ANY(sqlc.narg('user_ids')::bpchar[]))
  AND ((o.status = 'paid') <> (COALESCE(x.n, 0) = 1) OR COALESCE(x.n, 0) > 1
       OR (o.status = 'paid' AND o.txn_id IS DISTINCT FROM x.tid))
ORDER BY o.id;

-- name: ReconcileTips :many
-- A tip without exactly one P-TIP txn. Aggregated once and hash-joined: ledger_txns has no ref_id index.
SELECT p.id, COALESCE(x.n, 0)::bigint AS n
FROM tips p
LEFT JOIN (SELECT ref_id, count(*) AS n FROM ledger_txns WHERE biz_type = 'tip' GROUP BY ref_id) x ON x.ref_id = p.id
WHERE (sqlc.narg('user_ids')::bpchar[] IS NULL OR p.from_user = ANY(sqlc.narg('user_ids')::bpchar[]))
  AND COALESCE(x.n, 0) <> 1
ORDER BY p.id;

-- name: ReconcileTipReceivers :many
-- Per tip with a P-TIP txn: the evidence it was for, the user whose available account the txn credited, and how many
-- accounts it credited. The caller compares the receiver with the evidence author (module B's data, read through
-- ledger.Evidences, CI-A-019 (2)). A tip without exactly one txn is ReconcileTips' diff and is not repeated here.
-- Scoped runs keep a tip when its tipper or its receiver is in scope (a scoped run that names only the real author
-- misses a misrouted tip; the daily every-user run does not).
SELECT p.id, p.evidence_id,
       COALESCE(MIN(a.owner_id) FILTER (WHERE a.owner_type = 'user' AND a.kind = 'available'), '')::text AS receiver,
       COUNT(*)::bigint AS credits
FROM tips p
JOIN ledger_txns t ON t.biz_type = 'tip' AND t.ref_id = p.id
JOIN ledger_entries e ON e.txn_id = t.id AND e.direction = 'credit'
JOIN ledger_accounts a ON a.id = e.account_id
GROUP BY p.id, p.evidence_id
HAVING COUNT(DISTINCT t.id) = 1
   AND (sqlc.narg('user_ids')::bpchar[] IS NULL OR p.from_user = ANY(sqlc.narg('user_ids')::bpchar[])
        OR bool_or(a.owner_type = 'user' AND a.owner_id = ANY(sqlc.narg('user_ids')::bpchar[])))
ORDER BY p.id;
