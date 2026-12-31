# platform/idempotency — the Idempotency-Key flow

Owner: A. `docs/conventions.md` §6; the package comment in `doc.go` describes the flow of `Run`.

## The usual handler: `Handle`

`Handle(c, userID, body, fn)` reads the key, fingerprints the request (`RequestHash`: method, path, canonical JSON
body), runs `fn` inside `Run` and writes the answer (a replay with `Idempotent-Replayed: true`). Use it whenever `fn`
does nothing slow: everything inside `fn` runs while the transaction is open and holds one pool connection.

## Slow work before the transaction: `Lookup`, then `Run` (CI-B-032 (a))

A request that must ask something slow before it writes — the object store, up to its timeout per call — must not do
it inside `fn`: with a small pool, a few such requests that hang hold every connection and starve all other requests.
Such a handler keeps this order:

1. `req, err := idempotency.FromRequest(c, userID, body)` — 400 `IDEMPOTENCY_KEY_REQUIRED` for a missing or malformed key,
   400 `VALIDATION_FAILED` for a body that is not JSON.
2. Read every `config_params` value the operation needs (AGENTS.md §8, as for `Handle`).
3. `prev, found, err := svc.Lookup(ctx, req)` — one pooled `SELECT`, no transaction:
   - `found` → write `prev` with `idempotency.Write(c, prev)` and stop (the stored answer, without the slow work);
   - `ErrKeyReused` (422 `IDEMPOTENCY_KEY_REUSED`, the key is bound to another body) or `ErrKeyRequired` → write the
     error and stop;
   - otherwise ("not seen") → go on.
4. Validate the body; do the slow work **outside any transaction**. Reads it needs (a peek at the row, to keep 404 /
   403 / 409 ahead of a refused material) go to the pool, not to a transaction.
5. `resp, err := svc.Run(ctx, req, fn)` — `fn` uses only the results of step 4, locks what it changes, checks again
   what may have moved since step 4, and writes. Then `idempotency.Write(c, resp)`.

`Run` keeps all its behaviour and still decides races: two first requests with the same key may both pass step 3 and
both do the slow work (read-only, so harmless); the Redis in-flight mark or the unique index lets only one run `fn`,
and the other gets 409 `REQUEST_IN_PROGRESS` or the replay. `Lookup` takes no Redis mark. A key row that is not
`done` is only visible to the transaction that inserted it, so `Lookup` reports it as "not seen" and `Run` waits on it.

`Lookup` needs `Service.Pool` to run queries as well as `Begin` (a `*pgxpool.Pool` does); a pool that cannot is an
error, never a silent "not seen".

Callers: `bounty` `submitBountyEvidence` (since CI-B-032 (a)); `claim` `createEvidence` and `account`
`createCertification` follow (a2). Statements: a first request sends one more (the `Lookup`), a replay sends one
instead of four and opens no transaction (`docs/perf/entries/20261231-a-ledger-submit-store-outside-tx.md`).
