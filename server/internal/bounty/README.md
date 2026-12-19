# internal/bounty — bounty state machine and timeout scans (agent A)

Contracts: `docs/state-machines.md` §0 and §1 (B1–B17), §7 (postings), `docs/conventions.md` §3 and §6,
PRD 3.4 / 13.4 (FR-BT-1 … FR-BT-7, E1, E45–E61), `api/openapi.yaml` tag `bounties`, event `bounty.published`.

## State table (`state.go`)

`Rules` is §1 as data: `(from, trigger) → to, reason, actor, postings`. `Lookup` returns `ok=false` for every pair that
is not in the table, which the transition functions turn into 409 `ILLEGAL_STATE_TRANSITION` with nothing written.
Human actions and timeout scans are separate triggers (`accept` / `auto_accept`) because reason and actor differ; they
share one transition function. `state_test.go` checks **every** status × trigger pair against an independent copy of
the table, that terminal states have no exit, that every transition into a terminal state settles the hold
(`P-RELEASE` or `P-COMPENSATE`, rule 6) and that the reason set equals the 19 codes of the contract.

## Publish, B1 (FR-BT-1) — `POST /api/v1/bounties`

`PublishConfig` reads every `config_params` value **before** the transaction opens: `params.Reader` queries the pool
on a cache miss, and a request that holds its transaction connection while waiting for a second one can exhaust the
pool. Then one transaction, under `platform/idempotency` (same key → one bounty, replay returns the stored 201):

1. Validate the raw JSON (`ParsePublish`): `reward` a bare integer in [10, 10000] (E45; `10.5`, `"100"`, `1e2` are
   400), `deadline` in [now + 24 h, now + 30 d] (E46), `acceptance_criteria` 10–500 characters after trimming, no control characters except line breaks and tabs, `mode`, optional
   `min_reputation` 0–100. All failing fields are listed in `details.fields`.
2. `mode=ai` → 503 `AI_UNAVAILABLE` (features.json rule 5, until the AI-agent batch).
3. `Directory.Claim` on the transaction, claim row `FOR SHARE` (a fold waits for the commit): unknown → 400 (`claim_id`), folded → 409 `CLAIM_FOLDED`.
4. `min_reputation` = explicit value, else the tier of `bounty.min_reputation_tiers`; hold
   T = floor(reward × (10 + 9 + 1) / 100) for `human`.
5. E47: `pg_advisory_xact_lock` per poster, count the poster's bounties of the current **Beijing** calendar day; the 21st
   → 429 `DAILY_PUBLISH_LIMIT` with `Retry-After` = seconds to Beijing midnight. Counted in PostgreSQL, not Redis
   (CI-041). The lock is taken before any ledger account lock.
6. Insert `bounties` (`created_at` from the clock), `bounty_events` (`from_status` NULL → `open`, `published`).
7. `P-PUBLISH` via `ledger.Poster`; `InsufficientFundsError` → 409 `INSUFFICIENT_BALANCE`, `details {required,
   available}` (E1; E48: the account row locks make exactly one of N racers win).
8. Outbox `bounty.published` (payload exactly the 7 schema keys). No `bounty.status_changed` for B1 (CI-042).

## Cross-module data

`api.go` declares `Directory` (claim title/domain/folded, user nickname). Until module B exposes them,
`cmd/api/directory.go` implements it with read-only SQL on the caller's transaction, never a second pool connection (CI-040). Bounty tests use a fake plus `testenv.NewClaim` rows; `cmd/api/directory_integration_test.go` tests the real adapter, including 12 concurrent publishes on a 2-connection pool.

## Tests

```bash
cd server
go test -run FR_BT_1 ./internal/bounty/                                     # unit: state table, tiers, day bounds
go test -tags integration -race -count=3 -run FR_BT_1 ./internal/bounty/    # needs YT_TEST_PG_DSN (+ YT_TEST_REDIS_ADDR)
make test-fr FR=FR-BT-1
```

Integration tests: `E1` (120 points for a 121 publish, a user with no account, exactly enough), `E45`, `E46` (both
bounds to the second), `E47` (20 OK, 21st 429 + `Retry-After`, 23:59:59 still the same day, next Beijing day resets,
30 concurrent → exactly 20), `E48` (8 racers for 121 points, 5 rounds → 1 × 201 + 7 × 409), idempotent replay with and
without Redis, `E34` folded claim, `E57` mode=ai, auth and field validation. Every refused publish asserts that no
bounty, event, outbox row or money movement was written; every test ends with the ledger invariants.
