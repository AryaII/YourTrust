# internal/ledger — points ledger, top-up, wallet (agent A)

Contracts: `docs/state-machines.md` §6 (`topup_orders`) and §7 (postings, invariants), `docs/conventions.md` §3 and §6,
PRD 13.3 (FR-AC-3, E42–E44).

## Ledger core (`api.go`, `post.go`)

`Poster.Post(ctx, tx, posting)` runs inside the caller's transaction, so the state change, the entries and the outbox
row commit together or not at all:

1. `INSERT ledger_txns (biz_key) ON CONFLICT DO NOTHING` — a repeated key is a no-op that returns the first txn id
   (`Result.Replayed`); a key reused for a different `ref_id` is an error.
2. User accounts are created on first use; every touched account is locked `FOR UPDATE` **in ascending id order**.
3. A user account that would go below 0 → `*InsufficientFundsError`, nothing written (DB `CHECK` is the backstop).
4. Balances updated, two entries per leg (debit `From`, credit `To`), `ledger.posted` outbox row. The deferred
   trigger re-checks debits = credits at commit.

Postings built here (amounts are `int64`, `CompensationHold = reward × pct / 100` with integer division):

| Func | Key | Legs |
|---|---|---|
| `TopupPosting` | `topup:{order}:credit` | source → user.available |
| `PublishPosting` | `bounty:{id}:publish` | poster.available → poster.frozen (reward); → platform_income (fee); → poster.frozen (hold, human only) |
| `SettlePosting` | `bounty:{id}:settle` | poster.frozen → taker.available (reward) |
| `RefundPosting` | `bounty:{id}:refund` | poster.frozen → poster.available (reward); fee never returned |
| `ReleasePosting` | `bounty:{id}:hold_release` | poster.frozen → poster.available (hold); `ok=false` when hold is 0 |
| `TipPosting` | `tip:{idem}:pay`, `idem` = `TipIdem(tipper, Idempotency-Key)` = `<tipper id>.<key>` | tipper.available → author.available (amount) |

## Auth

`Deps.Gates` (`auth.Gates`, built by `cmd/api/gates.go`). `createTopup` and `tipEvidence` are behind `Gates.Active()` (banned → 403 `ACCOUNT_BANNED`, no order); the wallet, ledger and order reads use `Gates.Required()` and do not check bans (CI-A-002 (4)); the gateway callback has no user token (HMAC signature). Module tests use `authtest.Gates(&authtest.Accounts{})`.

## Top-up (FR-AC-3)

| Endpoint | Notes |
|---|---|
| `POST /api/v1/topup` | login + `Idempotency-Key`; `amount_cny` must be a bare JSON integer within `topup.min_cny`–`topup.max_cny` (E42 → 400, no order); points = amount × `topup.points_per_cny`; `expires_at` = now + `topup.close_minutes`. The four parameters are read (`Service.TopupConfig`) **before** the idempotency transaction opens, so a request never holds its transaction connection while waiting for a second one (pool exhaustion; `TestFR_AC_3_CreateTopupPoolBound_Integration`) |
| `GET /api/v1/topup/{id}` | own orders only (another user's → 404) |
| `POST /api/v1/topup/{id}/callback` | mock gateway, no login; `signature` = hex HMAC-SHA256(`order_id\|gateway_ref\|status`, `YT_GATEWAY_SECRET`) → 403 when wrong. Order row locked; `pending` → `paid` + `P-TOPUP` + `topup.completed` in one transaction. Already `paid` → the first result, no second credit (E43). `closed` or past `expires_at` → 409 `ILLEGAL_STATE_TRANSITION` |
| `GET /api/v1/wallet` | balances from PostgreSQL (no cache: points are strongly consistent), and `bounty_fees` (CI-C-004 (4)): `publish_fee` = `bounty.publish_fee`, `compensation_percent` = the sum of the three `arbitration.compensation_pct_*` shares (20), the same keys publishing charges by (`TestFR_AC_3_WalletBountyFeeParamsMatchPublish`) |
| `GET /api/v1/wallet/ledger` | own entries, newest first, `page`/`page_size` (≤ 50) |

Worker job `topup-close-scan` (`cmd/worker/ledger_jobs.go`, every 30 s): `pending` orders past `expires_at` →
`closed`, `FOR UPDATE SKIP LOCKED`, no posting (E44). Running it twice changes nothing.

`pay_url` = `YT_MOCK_GATEWAY_URL` + `/{order_id}`. The gateway page itself is not in the contract (CI-038).

### Mock payment page (CI-C-004 (1), closes CI-038 (1)) — `mock_gateway.go`

| Route (outside `/api/v1`, on `httpx.Routes.Root`) | Notes |
|---|---|
| `GET /mock-gateway/topup/{order_id}` | HTML page: order id, amount, points, status, close time in Beijing time, and one 「支付」 button while the order is `pending` and before `expires_at`. No login: a gateway page never knows the site's user, and paying only credits the order's owner. Unknown or malformed id → 404 page |
| `POST /mock-gateway/topup/{order_id}/pay` | The server builds the callback (`gateway_ref` = `mock-{order_id}`, `status=success`), signs it with `YT_GATEWAY_SECRET` and runs the same `Service.Callback` as the API callback, so the browser never sees the secret. Success → 303 to the page; a second press is the E43 paid branch (one credit); a closed or expired order → 409 page with the callback's message |

Mounted only when `config.MockGateway` is true: `YT_ENV` exactly `dev` or `ci`. **Fail closed**: an unset, empty or
unknown `YT_ENV` counts as production and the routes do not exist (engine 404); `docker-compose.yml` falls back to
`prod` when `YT_ENV` is missing (`.env.example`, which dev and CI copy, sets `dev`). The route prefix is
`config.DefaultMockGatewayURL`; `YT_MOCK_GATEWAY_URL` may only add an origin in front of it, not change the path. Nginx routes `/mock-gateway/` to the
server under the guest limit (`TestNfrGw_MockGatewayReachesAPI`). Headers: `no-store`, `X-Frame-Options: DENY`, a
CSP that allows only inline style and same-origin form posts. The pay action has no CSRF token: another site can make
a dev browser pay a dev order, which only credits that order's owner with dev points; acceptable for a dev-only page.
Tests: `TestFR_AC_3_MockGatewayFailClosed` (config), `TestFR_AC_3_MockGatewayOffInProduction` (404 without a
database), `TestFR_AC_3_MockGatewayPayCreditsOnce_Integration` (page, pay, three more presses and 10 concurrent
presses credit once, the secret never appears), `TestFR_AC_3_MockGatewayClosedAndUnknown_Integration`.

## Tip evidence (FR-CL-6) — `tip.go`

`POST /api/v1/evidences/{evidence_id}/tips` (`tipEvidence`): login, `Gates.Active()`, `Idempotency-Key`. One
transaction (the one of the Idempotency-Key flow):

1. malformed evidence id → 404 before anything else; `tip.min_points`/`tip.max_points` are read **before** the
   transaction (`Service.TipConfig`);
2. `amount` must be a bare JSON integer within the limits (1–1000 by the seed) → else 400 `VALIDATION_FAILED`;
3. `Deps.Evidences.Author` (module claim's `evidences` table, adapter `cmd/api/evidences.go`, on the same `tx`):
   unknown → 404; the tipper's own evidence → 403 `FORBIDDEN` 「不能打赏自己的证据」 (the trigger `trg_tips_not_self` is
   the backstop and maps to the same 403);
4. `tips` row with `idem_key` = `<tipper>.<key>` (`ON CONFLICT DO NOTHING`), then `P-TIP`;
   `available < amount` → 409 `INSUFFICIENT_BALANCE` with `details.required/available`, nothing written;
5. 201 `TipResult` (`tip_id`, `amount`, `available_after` read on the same `tx`).

No reputation change, no state machine, no domain event (only the `ledger.posted` row every posting writes).

**Why the tipper id is in `{idem}` (CI-A-016).** An `Idempotency-Key` is scoped to its user (conventions §6), but
`tips.idem_key` and `ledger_txns.biz_key` are unique over all users: with the bare key, two users who sent the same key
would collide. Three layers stop a double payment: the stored response of the key (`idempotency_keys`, 7 days), the
unique `tips.idem_key` (after that: the retry finds the first tip and the posting replays as a no-op; another
evidence or amount → 422 `IDEMPOTENCY_KEY_REUSED`), and the unique posting key. Such a late retry answers 201 with
the first `tip_id` but without `Idempotent-Replayed`, and `available_after` is the balance at the retry.

`TipTotals(ctx, q, evidenceIDs)` (in `api.go`) is the read-only Σ per evidence for `Evidence.tips_total`; module claim
still answers 0 until it is wired through `cmd/api` (CI-A-016).

## Reconciliation (NFR-CONS, `docs/state-machines.md` §7) — `reconcile.go`

`Reconcile(ctx, tx, users, ext, now)` runs every §7 invariant on the caller's transaction and returns a `Report` in the
shape of `ReconcileResult` (`checked_count`, `total_balance_sum`, `diffs[]{kind, ref, expected, actual}`, `ran_at`).
It writes nothing. `users` nil = every user (the daily job; adds the global §7 line); a list = only those users (tests
share one database). `ext` is what other modules' records say a user must hold (`External`: consumption, frozen,
received from and paid to other users); `cmd/worker/reconcile` fills it from `bounty.UserSums` on the same
REPEATABLE READ snapshot (CI-A-008 (2)). Neither module reads the other's tables.

**Consumption** (CI-A-008 (3)): `IsConsumption(leg)` is true exactly when a leg credits `platform_income` from a user
account; `Consumption(posting)` sums those legs. The publish fee, `P-SHOP` and the platform part of `P-COMPENSATE`
are consumption; `P-SETTLE`, `P-MEDIATE`, `P-TIP`, the taker and arbitrator parts of `P-COMPENSATE`, `P-REFUND`,
`P-RELEASE`, `P-TOPUP` and `P-ADJUST` are not (`TestNfrCons_ConsumptionRule_<posting>`, one per posting type). Entries
are not stored as leg pairs, so on the ledger side a txn's credit to `platform_income` is consumption of the one user
it debits; a txn that credits it from anything else is a `income_source` diff, and any debit of `platform_income` an
`income_debited` diff (no §7 posting does that).

| Diff kind | What is compared |
|---|---|
| `total_balance_sum`, `txn_unbalanced` | Σ over all accounts = 0; debits = credits per txn (whole ledger, always) |
| `negative_balance`, `entries_sum` | user account ≥ 0; cached balance = Σ its entries |
| `consumption` | per user: ledger consumption (the rule above) = paid shop orders + `ext.Consumption` (bounty fees) |
| `balance_available` | per user: paid top-ups + P-ADJUST net − consumption + tips received − tips sent (`tips` rows) + `ext.In` − `ext.Out` − `ext.Frozen` |
| `balance_frozen` | per user: `ext.Frozen` (Σ reward + hold of bounties that have not ended) |
| `topup_order`, `topup_order_txn` | a `paid` order has exactly one credit txn; other orders none; the paid order's `txn_id` is that txn |
| `tip` | every `tips` row has exactly one `P-TIP` txn |
| `consumption_invariant` | every-user run only: Σ(available + frozen) = Σ top-ups + adjustments − Σ consumption |

A shop order counts as consumption whether or not it has a txn: an order without its `P-SHOP` shows as a
`consumption` diff. `ReconcileTopupOrders` and `ReconcileTips` aggregate `ledger_txns` by `ref_id` once and hash-join
(the table has no `ref_id` index), so they stay linear. The drift test
(`TestNfrCons_ReconcileCatchesDrift_Integration`, 15 cases) runs P-COMPENSATE and P-MEDIATE through this SQL: only the
platform part of a compensation is consumption.

Not covered yet, by design (CI-A-019): adjustments are read from the `P-ADJUST` entries because no adjustment records
exist before FR-AD-7, and tips received come from the ledger because the evidence author is module B's data, so a tip
credited to the wrong author or an adjustment without approval shows on no receiving side. Completed bounties that went
through arbitration (B14, B16) are reported (`bounty_unjudged`) until FR-AR-3/FR-AR-5 add their amounts to
`bounty.UserSums`. The job does not freeze accounts (the schema has no account freeze); it raises the alert (an ERROR
log line with `alert=true`).

Worker job `ledger-reconcile` (`cmd/worker/reconcile_job.go`): first run 5 minutes after start, then every 24 h. Clean →
one INFO line (`checked_count`, `diff_count` 0); any diff → ERROR `alert=true` plus one line per diff (ids and amounts
only, at most 100). Measured on the shared dev database (470 000 entries, 80 000 accounts, 41 000 users): 2 users
0.7 s, every user 2.1 s (32.5 s before the top-up and tip checks were changed from a per-row lateral count to one
aggregate join).

## Tests

```bash
cd server
go test ./internal/ledger/                                          # unit: posting shapes, fixtures, parsing, consumption rule
go test -tags integration -p 1 -run 'TestNfrCons' ./cmd/api/ ./cmd/worker/ ./internal/claim/   # NFR-CONS (A and B parts)
go test -tags integration -run 'FR_AC_3' ./internal/ledger/        # needs YT_TEST_PG_DSN (+ YT_TEST_REDIS_ADDR)
go test -tags integration -run 'FR_CL_6' ./internal/ledger/ ./cmd/api/   # tips, incl. pool of 2 × 12 requests
```

Integration tests use the namespace database, create their own users, use a fake clock, and check the global ledger
invariants (Σ balances = 0, every txn balanced, no negative user account, balance = Σ entries) after money moves.
