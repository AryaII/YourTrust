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
| `ShopPosting` | `shop:{order}:pay` | user.available → platform_income (price); consumption (§7) |

## Auth

`Deps.Gates` (`auth.Gates`, built by `cmd/api/gates.go`). `createTopup` and `tipEvidence` are behind `Gates.Active()` (banned → 403 `ACCOUNT_BANNED`, no order); the wallet, ledger and order reads use `Gates.Required()` and do not check bans (CI-A-002 (4)); the gateway callback has no user token (HMAC signature). Module tests use `authtest.Gates(&authtest.Accounts{})`.

## Top-up (FR-AC-3)

Metric (CI-O-010): a callback refused with 409 `ILLEGAL_STATE_TRANSITION` because the order is closed or expired
counts `state_transition_failures_total{machine="topup_order",from=<pending|closed>,to="paid"}` (`TopupMachine`).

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
3. `Deps.Evidences.ForTip` (module claim's `evidences`, `claims` and `users` tables, adapter
   `cmd/internal/adapters/evidences.go`, on the same `tx`): unknown → 404; the tipper's own evidence → 403 `FORBIDDEN`
   「不能打赏自己的证据」 (the trigger `trg_tips_not_self` is the backstop and maps to the same 403). The claim row, the
   evidence row and the author's user row stay locked `FOR SHARE` until commit, taken in that order (parent first;
   a fold must use the same order, `cmd/internal/adapters/README.md`);
4. a tip already paid under this key (`tips.idem_key` = `<tipper>.<key>`) replays: same evidence and amount → the
   first `tip_id`, anything else → 422 `IDEMPOTENCY_KEY_REUSED`. This comes before step 5, so a paid tip's retry gets
   the same answer even if the evidence was folded since;
5. refusals (CI-A-016 (4), `docs/state-machines.md` §7 `P-TIP`): the evidence is folded → 409 `CLAIM_FOLDED`
   「该证据已折叠」; its claim is folded → 409 `CLAIM_FOLDED` 「该说法已折叠」 (E34); the author is banned
   (`users.status = 'banned'`) or an AI account (`users.kind = 'ai'`) → 403 `FORBIDDEN` 「该证据的作者不能接受打赏」 with
   `details.reason` = `author_not_tippable`. Nothing is written on a refusal. Because of the `FOR SHARE` locks of step 3
   a fold or ban that commits during the tip waits for it, so it cannot slip in between the check and the posting
   (`TestFR_CL_6_RefusedFoldWaitsForTip_Integration`); concurrent tips of one evidence do not wait for each other;
6. `tips` row (`ON CONFLICT DO NOTHING`; a conflict here is a race on the same key and goes back to step 4), then
   `P-TIP`; `available < amount` → 409 `INSUFFICIENT_BALANCE` with `details.required/available`, nothing written;
7. 201 `TipResult` (`tip_id`, `amount`, `available_after` read on the same `tx`).

Tests of the refusals: `TestFR_CL_6_Refused_Integration` (the four cases; no row, no posting, no stored key),
`TestFR_CL_6_RefusedReplayAfterFold_Integration`, `TestFR_CL_6_RefusedFoldWaitsForTip_Integration`, and on the
production wiring `TestFR_CL_6_TipProductionWiring_Integration` (bodies match `Error`) and
`TestFR_CL_6_AdapterEvidences_Integration`. The happy path (`TestFR_CL_6_TipMovesPoints_Integration`) is unchanged.

No reputation change, no state machine, no domain event (only the `ledger.posted` row every posting writes).

**Why the tipper id is in `{idem}` (CI-A-016).** An `Idempotency-Key` is scoped to its user (conventions §6), but
`tips.idem_key` and `ledger_txns.biz_key` are unique over all users: with the bare key, two users who sent the same key
would collide. Three layers stop a double payment: the stored response of the key (`idempotency_keys`, 7 days), the
unique `tips.idem_key` (after that: the retry finds the first tip and the posting replays as a no-op; another
evidence or amount → 422 `IDEMPOTENCY_KEY_REUSED`), and the unique posting key. Such a late retry answers 201 with
the first `tip_id` but without `Idempotent-Replayed`, and `available_after` is the balance at the retry.

`TipTotals(ctx, q, evidenceIDs)` (in `api.go`) is the read-only Σ per evidence for `Evidence.tips_total`; module claim
still answers 0 until it is wired through `cmd/api` (CI-A-016).

## Points shop (FR-AC-4) — `shop.go`

`GET /shop` (`listShop`): the active `shop_items`, cheapest first; unlimited, no stock (PRD, CI-O-010 (5)).
`GET /shop/orders` (`listShopOrders`): the caller's orders, newest first, the usual page; `price` is the price paid,
`item_name` the item's name now (CI-O-008 (4)). Both need a login and do not check bans.

`POST /shop/orders` (`createShopOrder`, `x-idempotent`, `g.Active()`), checks in this order, all on the
Idempotency-Key flow's transaction (no `config_params` are read, so nothing is read before it opens):

1. `item_id` missing or null → 400 `VALIDATION_FAILED`, field `item_id`, rule `required`; not a ULID → rule `ulid`;
2. an order already made under this key (`shop_orders.idem_key` = `ShopIdem(user, key)` = `<user id>.<key>`, as for
   tips) replays: the same item → the first order (201, also after the item was withdrawn), another item → 422
   `IDEMPOTENCY_KEY_REUSED` (CI-A-032 (1));
3. unknown or inactive item → 400 `VALIDATION_FAILED`, rule `exists` (CI-A-032 (2): a reference in the body, as
   `createBounty`'s `claim_id`; the operation declares no 404). The item row is read `FOR SHARE`, so a later
   back-office withdrawal or price change cannot commit between this read and the posting;
4. insert the order (`ON CONFLICT (idem_key) DO NOTHING`; a concurrent twin re-reads step 2), post `P-SHOP` at the
   item's price now, write `shop_orders.txn_id`; available < price → 409 `INSUFFICIENT_BALANCE` with
   `required`/`available`, and the order insert rolls back with the transaction;
5. 201 `ShopOrder` (`id`, `item_id`, `item_name`, `price`, `created_at`).

One click never buys twice ("重复点击只生成一单"): the stored response (7 days), the unique `idem_key`, the unique
posting key. Reconciliation already counts `shop_orders.price` as the buyer's consumption (`ReconcileUserRecords`).
`shop_orders` has no index on `user_id`: the list scans the table, which holds a few rows per user and is not on a
route of `perf/config.json`, so no numbers are owed (`docs/conventions.md` §15 (b)); an index would be the owner's
migration if the shop grows. Tests: `TestFR_AC_4_*` here (pool of 2 with 12 concurrent requests: one key, and one
balance) and `TestFR_AC_4_ShopContract_Integration` in `cmd/api` (bodies match the contract).

## Reconciliation (NFR-CONS, `docs/state-machines.md` §7) — `reconcile.go`

`Reconcile(ctx, tx, users, ext, ev, now)` runs every §7 invariant on the caller's transaction and returns a `Report` in the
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
| `tip_receiver` | that `P-TIP` credits exactly one account, the `available` account of the evidence author (read through `Evidences.Authors` on the job's transaction, in batches of 1000 ids; CI-A-019 (2)); ref = the tip, expected 1, actual 0 |
| `consumption_invariant` | every-user run only: Σ(available + frozen) = Σ top-ups + adjustments − Σ consumption |

A shop order counts as consumption whether or not it has a txn: an order without its `P-SHOP` shows as a
`consumption` diff. `ReconcileTopupOrders` and `ReconcileTips` aggregate `ledger_txns` by `ref_id` once and hash-join
(the table has no `ref_id` index), so they stay linear. The drift test
(`TestNfrCons_ReconcileCatchesDrift_Integration`, 15 cases) runs P-COMPENSATE and P-MEDIATE through this SQL: only the
platform part of a compensation is consumption.

`Reconcile(ctx, tx, users, ext, ev, now)` takes the `Evidences` reader (`cmd/worker/reconcile` passes
`adapters.Evidences{}`); without one it refuses to run rather than skip the receiver check. Tips received still enter
`balance_available` from the ledger entries, so a tip paid to the wrong user shows as one `tip_receiver` diff and not
as a balance diff (`TestNfrCons_ReconcileTipReceiver_Integration`, scoped and every-user run).

Not covered yet, by design (CI-A-019 (2)): adjustments are read from the `P-ADJUST` entries because no adjustment
records exist before FR-AD-7, so an adjustment without approval shows on no receiving side (the global §7 line still
catches one that created points). B14 is modelled (CI-A-024, migration 0013): `cmd/worker/reconcile` reads the split of
`P-COMPENSATE` that module arbitration recorded (`arbitration.CompensationSplits`, `MemberCompensations`), takes the
taker's and the arbitrators' parts out of the poster (`ext.Out`), counts the platform's part as the poster's
consumption and credits the taker and each arbitrator (`ext.In`); a B14 bounty whose case is missing or whose split
does not make up its consumed hold is reported `bounty_unjudged`. B16 is modelled
(FR-AR-3): `cmd/worker/reconcile` adds `floor(reward × ratio / 100)` (`MediationShares`) out of the poster and into the
taker, the ratio read from module arbitration (`arbitration.MediatedRatios`); `P-MEDIATE` itself is built by
`MediatePosting` (key `bounty:{id}:mediate`, a leg of 0 left out, never consumption).

**The reconciliation alerts and does not freeze** until FR-AD-6 (`docs/state-machines.md` §7, CI-A-019 (1)): a freeze
needs an admin path to lift it, and a false alarm must not lock a user's points. A difference raises the alert (one
ERROR line with `alert=true`, then one line per difference, ids and amounts only) and nothing else.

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
