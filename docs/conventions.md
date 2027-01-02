# docs/conventions.md — shared conventions

Purpose: close every implicit decision the contracts do not cover, so four agents do not invent
four answers. Values marked **[PROPOSED]** are the architect's draft and need the owner's
confirmation at the end of phase 0; once the owner removes the marker they are frozen like the other contracts.
Source of spec numbers: PRD v1.4 (frozen; v1.3 plus the owner's second round of decisions on 2026-12-17). Chinese terms in parentheses.

## 1. Identifiers

| Thing | Rule |
|---|---|
| Business primary keys | **ULID**, 26 chars, Crockford base32 upper-case, regex `^[0-9A-HJKMNP-TV-Z]{26}$`. Generated in Go (`ulid.Make()` with monotonic entropy). DB type `char(26)`. Sortable by creation time. |
| Event ids (`event_id`, outbox id) | **UUID** (v4 or v7), DB type `uuid`. Spec chapter 12 fixes UUID for `event_id`. |
| `anon_id` (guest, 访客) | UUID v4 generated on the client. Never stored in a business table. Only appears in telemetry events. |
| `request_id` | Created by Nginx (`$request_id`) or the first Go middleware if absent; header `X-Request-Id`; returned on every response and put in every log line, Kafka header `x-request-id`, and error body. |
| IDs in URLs | Always the ULID. Validate format first (cheap cache-penetration guard) → 404 `NOT_FOUND` on malformed id. |
| `url_hash` | lowercase hex SHA-256 of the **normalised** URL (see §9), 64 chars. |
| `domain_hash` | first 16 hex chars of SHA-256 of the lower-cased host without `www.` (spec 13.1). Same algorithm in extension, web, server, telemetry. |

**UTrust AI.** The AI user has the fixed id `0000000000000000000000YTA1` (migration 0017). Code that needs it uses this constant through `cmd/internal/adapters`; no module looks the AI user up by `kind`.

## 2. Time

- All stored times are `timestamptz` in **UTC**. API uses RFC 3339 with `Z`, e.g. `2026-12-17T09:30:00Z`. Pages convert to the user's time zone.
- The **server clock is the only clock** for deadlines (spec E53). Code takes a `Clock` interface from `platform` (real in prod, fake in tests). Tests must not `sleep`.
- Durations come from `config_params` (seconds or hours, see §10), never literals. Defaults: acceptance timeout 48 h, taker response 48 h, arbitration step 48 h, provisional observation 48 h, bounty full report public after 30 days (conclusion and key sources at once, CI-C-012 (3)), topup order closes after 30 min.
- Due times are stored in the row (`due_at` / `deadline`); a worker scans by `(status, due_at)` partial index with `FOR UPDATE SKIP LOCKED` and calls the **same transition function a human action calls** (architecture 9.4). No delayed messages.
- **Business day.** Daily limits (for example 20 bounties per poster per day, E47) count the calendar day in **Asia/Shanghai** (UTC+8, no daylight saving); stored times stay UTC. `Retry-After` on a daily limit is the number of seconds to the next Beijing midnight, rounded up (CI-041).

## 3. Money (points, 积分)

- Unit: **integer points**, DB `bigint`, JSON integer. **No float/decimal, ever.** `1 CNY = 10 points`; top-up amount is whole CNY, 10–5000.
- Rounding: **floor** (integer division). Where a split leaves a remainder, the remainder goes to the platform unless a rule below says otherwise.
- Ledger sign convention: every account is **credit-normal**: `balance = Σcredits − Σdebits`. A posting that "moves X from A to B" = debit A, credit B. Therefore Σ of all account balances is always 0 (use this as a reconciliation invariant). User accounts must stay `balance >= 0`; the `source` (top-up counterparty) account goes negative by the total top-ups.
- Publish fee: 1 point (`bounty.publish_fee`), never refunded in any terminal state.
- **Compensation (补偿)** — the poster loses the arbitration (by arbitrator vote, or by default when the statement deadline passes) and no mediation was accepted. With `F` = bounty reward (订单费, the frozen reward):
  `comp = floor(F × 20 / 100)` · `taker = floor(F × 10 / 100)` · `each of 3 arbitrators = floor(F × 3 / 100)` · `platform = comp − taker − 3 × each`.
  **Funding (decided 2026-12-17, second round, CI-022):** `comp` is frozen from the poster's `available` points **when the bounty is published** (inside `P-PUBLISH`, together with the reward), so publishing needs `available ≥ reward + 1 + comp` (409 `INSUFFICIENT_BALANCE`, E1) and the poster can never block an arbitration by keeping a low balance. The hold is stored in `bounties.compensation_hold` (`hold_state` `held`), paid out when the poster loses an arbitration (`P-COMPENSATE`, `consumed`) and **unfrozen when the bounty ends in any other way** (`P-RELEASE`, `released`; every terminal transition does one or the other, enforced by the constraint `ck_bounties_hold_terminal`). `mode=ai` bounties have no hold (an AI taker cannot request arbitration, CI-024). The percentages are `arbitration.compensation_pct_*` in `config_params`; `comp` uses their sum **at publish**. At payout the shares are computed from the percentages in force then but clamped so that the three amounts never exceed the stored hold: `taker = min(floor(F×p_taker/100), hold)`, `each = min(floor(F×p_arbitrators/300), floor((hold − taker)/3))` (`p_arbitrators` is the 9 shared by the 3 arbitrators, so each gets `floor(F×3/100)` by default), `platform = hold − taker − 3×each`; the platform share is never negative and the hold is consumed exactly. A review-dissent arbitration (FR-RV-8) has no compensation, no hold and no points.
  Worked: F=200 → comp 40 = taker 20 + arbitrators 3×6 + platform 2. F=150 → comp 30 = taker 15 + arbitrators 3×4 + platform 3. (Spec 6.3; unit-test both.)
- **Mediation split** [PROPOSED rounding]: round n has ratio 70/60/50 (% to taker). `taker_amount = floor(F × ratio / 100)`, `poster_amount = F − taker_amount`.
- Reputation (信誉) is **not** money: stored as events (§ DB `reputation_events`), score = Σdelta per `(user, domain)`, floor 0.

## 4. Errors

Body for every non-2xx (spec §8 says `{code, message}`; `request_id` and `details` are additive):

```json
{ "code": "BOUNTY_ALREADY_TAKEN", "message": "已被接走", "request_id": "01J…", "details": {} }
```

- `code`: `UPPER_SNAKE`, stable, machine-readable; the frontend branches on it. `message`: Chinese, user-presentable (wording from the spec where the spec gives it).
- Status mapping: 400 validation (`VALIDATION_FAILED`, `details.fields[]`) · 401 not authenticated/expired · 403 forbidden (`FORBIDDEN`, `ACCOUNT_BANNED`, `ACCOUNT_FROZEN`, `REPUTATION_TOO_LOW`…) · 404 · 409 conflict/illegal transition/version conflict · 422 idempotency key reused with a different body · 429 rate limited (+ `Retry-After`) · 500 `INTERNAL` · 503 a dependency did not answer in time, including no database connection available (`SERVICE_UNAVAILABLE`; prefer degrading where there is a fallback).
- 403 `ACCOUNT_FROZEN` (CI-A-037 (7)): spending is refused while a reconciliation freeze of the user is active. Only `createBounty`, `tipEvidence` and `createShopOrder` answer it; receiving points is never refused.
- The full code list is the `ErrorCode` enum in `api/openapi.yaml`. Adding a code = contract change.
- `x-errors` of an operation lists only the codes special to that operation. The common codes are fixed by status and are not repeated there: 400 `VALIDATION_FAILED`, 401 `UNAUTHENTICATED`, 422 `IDEMPOTENCY_KEY_REUSED`, 429 `RATE_LIMITED`, and 409 `REQUEST_IN_PROGRESS` on every operation that takes `Idempotency-Key` (CI-A-032 (1)). So a declared 409 or 422 without a code of that status in `x-errors` is not a gap. 500 `INTERNAL` and 503 `SERVICE_UNAVAILABLE` can come from any operation and are not declared per operation (CI-A-034 (1)); the operations that declare a 503 keep it. `searchClaims` answers 503 `SERVICE_UNAVAILABLE` with `Retry-After: 1` when its PostgreSQL fallback is full or out of time (CI-B-035 (1)); 429 means a rate limit only.
- A reference in the request body to something that does not exist (or can no longer be used) is 400 `VALIDATION_FAILED` with rule `exists` on that field; an id in the path that does not exist is 404 (CI-A-032 (2)).
- A new code needs a line in both clients' fallback lists (`FALLBACK_MESSAGE` of the website and of the extension) in the same PR; `make contract-check` compares them with the enum.
- Never leak stack traces, SQL, or whether an email exists beyond what the spec shows (E37 does show "already registered").
- Log level of an error answer: a 503 that is expected (a full gate or fallback, no database connection in time, a timeout that sheds load) is logged at WARN; a 500 is logged at ERROR. The status and the metrics do not change (CI-B-036 (4)).
- Website and extension: a page that already shows data keeps it when a refetch fails, and shows the error (the server's `message`, a retry) above the content; the whole-page error is for a first read with no data, and a 404 still replaces the page (CI-C-020).

## 5. Pagination, sorting, filtering

- Query: `page` (1-based, default 1), `page_size` (default 20, max 50). Response envelope: `{ "items": [], "page": 1, "page_size": 20, "total": 134, "has_more": true }` (`total` may be omitted — `null` — for ES/hot lists).
- Hot list: top **100** only (5 pages × 20); `page > 5` returns empty `items`. Sorted `hot_score DESC, created_at DESC`.
- Admin/ES lists: `page × page_size ≤ 10 000`; deeper needs a filter (architecture 7: `search_after` internally).
- Sort params, where allowed, are `sort=<field>` or `sort=-<field>` from a whitelist per endpoint.

## 6. Idempotency

- Header `Idempotency-Key`: 8–64 chars `[A-Za-z0-9_-]`, client-generated per user intent (button click), reused on retry. **Required** on every `POST` marked `x-idempotent: true` in the OpenAPI (anything that moves points or changes a state machine). Missing → 400 `IDEMPOTENCY_KEY_REQUIRED`.
- Flow: (1) Redis `SET NX` fast reject while a request with the same key is in flight (`REQUEST_IN_PROGRESS`, 409); (2) PostgreSQL `idempotency_keys(key unique)` is **authoritative**: stores `request_hash` (sha256 of method+path+canonical body) and the stored `response` (status+body); (3) replay → return stored response with header `Idempotent-Replayed: true`; (4) same key + different `request_hash` → 422 `IDEMPOTENCY_KEY_REUSED`. Retention ≥ 7 days.
- Scope of a key = `(user_id, key)`; webhooks (mock payment callback) use the order id as the key.
- **Ledger posting keys** are internal and deterministic: `{biz_type}:{biz_id}:{action}`, e.g. `bounty:01J…:settle`, `topup:01J…:credit`. A unique index on it makes reposting a no-op that returns the first result.
- Rate-limit 429 and idempotent replays are different things; do not mix their counters.

## 7. Authentication and authorisation

- `Authorization: Bearer <JWT>`. Access token **15 min**, refresh token **7 days**, revocable (blacklist in Redis, `jti`). JWT claims: `sub` (user id), `kind` (`human|ai`), `jti`, `iat`, `exp`, `aud` (`user` or `admin`). Roles that can change (reviewer/arbitrator flags, bans) are **checked against the DB**, not trusted from the token.
- Passwords: argon2id; policy and lockout in spec 13.3 (5 failed logins → locked 15 min, Redis counter; IP limit 10/min). The IP limit covers `login` and `register`; `refreshToken` is under the ordinary guest limit, because a refresh token is random and used once (CI-O-013).
- Guests (访客) have **no token and no server state**. **Guests can read** the hot list and home, the bounty hall (cards), claim detail with its evidence and comment lists, and keyword search (FR-AC-8, CI-014); plus the public auth and telemetry endpoints. These are the operations whose OpenAPI `security` includes `{}` (a fixed list checked by `make contract-check`). **Every write and every other read returns 401 `LOGIN_REQUIRED`** (vote, comment, evidence, tip, favourite, report, bounty detail, publish/take/submit/…, wallet, settings, reviews, arbitration) and the client opens the login prompt. Guest rate limit is by IP in Nginx. `anon_id` is forgeable and must never be used for auth or limits.
- **A token that is sent is never ignored** (CI-044). Only a missing `Authorization` header means guest. A token that is expired, forged, revoked or of the wrong kind (a refresh token used as an access token) answers 401 `UNAUTHENTICATED` on every operation, the guest-callable reads included, so the client refreshes and retries instead of silently showing the guest view. Exception: `postEvents` (telemetry) treats a bad token as a guest. The middleware is `Optional(v)` in `platform/auth` (owner A). The guest-callable reads are `searchClaims`, `lookupClaims`, `getHotClaims`, `getClaim`, `listEvidences`, `listComments`, `listBounties` and `getUserProfile` (public profile fields only until FR-AC-7 says more).
- **No token.** A user-facing operation that is not guest-callable answers 401 `LOGIN_REQUIRED`. The admin API (`/admin/api/v1`) answers 401 `UNAUTHENTICATED` (the admin client goes to its login page, no guest prompt); a logged-in non-admin gets 403 `FORBIDDEN`.
- **Bans** (CI-B-001, CI-043). `users.status='banned'` is read from the database, never from the token. Every user-facing write answers 403 `ACCOUNT_BANNED` for a banned user, except `logout`, `createAppeal` and `contactModerators` (a banned user must still be able to leave, appeal and write to the moderators). `login`, `refreshToken` and `getMe` refuse a banned account the same way. One middleware, `RequireActive` in `platform/auth` (owner A), does the check with one database read per write.
- Admin API (`/admin/api/v1`, CI-A-035). An admin is a `users` row with at least one `admin_roles` row, created by `api admin-create` or granted by a superadmin; roles are read from the database on every request, never from the token. Sign-in has two steps: the password, then a TOTP code (RFC 6238) on **every** sign-in; the secret is stored sealed and its key is an environment variable. A device becomes trusted when it is enrolled with a correct code and `trust_device=true`, for `auth.admin_trusted_device_days`, at most 5 per admin; on a device that is not trusted, a sign-in without `trust_device` answers 403 `UNTRUSTED_DEVICE`. Tokens are a separate `aud=admin`: the access token lives 15 minutes; the admin refresh token lives `auth.admin_refresh_ttl_hours` (8) from the sign-in and is never extended; it travels in the cookie `yt_admin_rt` when the header `X-YT-Client` is `web`, else in the body (never mixed). `adminLogin`, `adminVerify2fa` and `adminRefresh` take no access token. **Three-layer RBAC** (menu, action, data; spec 4.1): one gate, `AdminOp(operationId)`, checks the operation's `x-roles` (menu and action); the data layer is checked in the handler. Every admin write, successful sign-in, device enrolment and role grant or revoke writes an `audit_logs` row in the same transaction. Frontend hiding is cosmetic.
- **Where the refresh token travels** (CI-O-012 (2)). Two modes, chosen by the request and never mixed. Cookie mode, for the website: `login` and `register` with the header `X-YT-Client: web` set the cookie `yt_rt` (`HttpOnly`, `Secure`, `SameSite=Strict`, `Path=/api/v1/auth`, `Max-Age` = the token's lifetime) and return `refresh_token` as the empty string; `refreshToken` with an empty `refresh_token` reads the cookie and requires the same header (401 `UNAUTHENTICATED` without the header or without a cookie). `logout` always revokes the access token of the request and answers 200; it also revokes the refresh token it can find (the non-empty one in the body, else the cookie's when the header is sent), clears the cookie when the header is sent and the body has no token (CI-B-034), and never answers 401 for a missing refresh token (CI-B-033). A refused token (401, 403) clears the cookie, a 5xx keeps it, and a token that is already spent answers 401 without clearing it. Grace (CI-O-014): a refresh token presented again within 10 seconds after a refresh first used it is accepted and gets a new pair, so that a refresh whose answer was lost (a reload or a closed page while it loads) does not sign the user out; a token revoked by logout has no grace. The 10 seconds are a constant in the code. Body mode, for the extension: no header or `plugin`, the token is in the body as before, and a non-empty `refresh_token` in a request is the only one used. A new token goes back the way the old one came; a token that came by cookie is never written into a response body or a log. The access token stays in memory in both clients. The website keeps only the non-secret `yt.session_user` in `localStorage`.
- UTrust AI (`users.kind='ai'`) behaves like a taker on bounties but can never vote, review or arbitrate (DB check + service check).

## 8. Logging, metrics, tracing

- JSON lines on stdout, one object per line: `ts` (RFC 3339 UTC), `level`, `service` (`api-server|worker|ai-service`), `request_id`, `user_id` (nullable), `route` (template, not raw path), `method`, `status`, `latency_ms`, `error_code` (nullable), `msg`, and event-specific keys in snake_case.
- The request line of the API server (`msg` `http request`) also carries `db_queries` (how many statements the request sent to PostgreSQL) and `db_ms` (the time it waited for them, summed), from a1's PR of CI-O-007 on. Never the SQL text or its arguments. `latency_ms` is in milliseconds with three decimals, as `db_ms` (CI-D-017 (6); whole milliseconds before that change).
- **Never log**: passwords, tokens, page `snippet`, full URLs when the user disabled full-URL lookup, evidence/comment bodies, vote values, certification material, model prompts containing user data (log token counts and cost instead).
- Metrics (Prometheus): `http_requests_total`, `http_request_duration_seconds` (by route template), `state_transition_failures_total{machine,from,to}`, `kafka_consumer_lag`, `outbox_pending`, `ai_cost_points_total`/`ai_tokens_total{model,task}`, `ledger_reconcile_diff`.
- `state_transition_failures_total{machine,from,to}` counts refused transitions, that is 409 `ILLEGAL_STATE_TRANSITION`, on machines where a trigger has exactly one target state: `bounty` and `topup_order` (a1), the claim and review machines (a2). `from` is the current state (`none` before the first row exists) and `to` the trigger's target. Not counted: `VERSION_CONFLICT`, a lost race such as `BOUNTY_ALREADY_TAKEN`, "already done" answers, and the arbitration machine, whose refusals mostly mean "not in this stage" and have no single target (CI-A-033).
- Where and how they are served (CI-O-010): the API server and the worker serve `/metrics` in the Prometheus text format on a listener of its own, `YT_METRICS_ADDR` (empty by default = off), never on the API port, so no Nginx route reaches it. **Labels take their values from closed sets only**: `route` is the route template, never the raw path; `status` is the status code; never the id of a user, a claim or a bounty, an e-mail address, a URL or an error message (each distinct value is one more time series, for ever). Added to the list: `cache_requests_total{cache,result}` (`result` is `hit` or `miss`; `cache` is a fixed name the owning module chooses and lists in its README) and `db_pool_connections{state}`. A module that needs a metric of its own names it in its README and in the PR.
- Trace/context: propagate `X-Request-Id` + W3C `traceparent` over HTTP and Kafka headers.
- Profiles (CI-O-007): `YT_DEBUG_ADDR` (empty by default = off) makes the API server and the worker serve Go's pprof on a listener of its own, never on the API port. With `YT_ENV` other than `dev` or `ci` and the variable set, the process refuses to start.

## 9. Naming and formats

- **Database**: plural `snake_case` tables, `snake_case` columns, FK `<entity>_id`, booleans `is_…`, timestamps `…_at`, every table has `id`, `created_at`, `updated_at`; stateful tables add `version int` (optimistic lock). Enum-like columns are `text` + `CHECK (… IN (…))` (easier to migrate than PG enums). Index names `idx_<table>_<cols>`, unique `uq_<table>_<cols>`.
- **JSON/API**: `snake_case` fields, enum values `lower_snake_case` English codes from `docs/state-machines.md`. Never send Chinese in enum values; labels are rendered by the frontend from a code→label map.
- **Go**: packages as in AGENTS.md §3; no cross-module imports. sqlc queries per module under `server/internal/<module>/queries/`.
- **Redis keys**: `yt:<area>:<id…>` e.g. `yt:hot:claims` (ZSET), `yt:claim:<id>` (cache), `yt:lookup:<url_hash>`, `yt:vote:cnt:<claim_id>` (hash), `yt:rl:<action>:<subject>` (rate limit), `yt:idem:<user_id>:<key>`, `yt:jwt:revoked:<jti>`. Every key has a TTL except `yt:hot:claims`; TTLs get ±10% jitter (avalanche guard).
- **Kafka**: topics from `events/topics.yaml`; event type `noun.verb_past` (`bounty.status_changed`); headers `x-request-id`, `event-type`, `event-version`.
- **URL normalisation** (spec 13.1; deterministic, unit-tested with table tests): lower-case scheme+host, strip `www.`, drop fragment, remove tracking params (`utm_*`, `spm`, `fbclid`, `gclid`, `from`, `share_token` — list in `config_params` `lookup.strip_params`), sort remaining params, drop default ports and trailing slash, max 2048 chars. Per-domain "keep param" allowlist is a P1 hook (`lookup.keep_params`).
- **Text input**: trimmed, stored as plain text, escaped on output; length limits are in characters (Unicode code points), limits from spec chapter 13 and the OpenAPI schemas.

## 10. Configuration parameters (`config_params`)

Business numbers live in the table `config_params` (versioned, rollback-able, spec FR-AD-7) and are read through one `platform/config` accessor with a 30 s cache. A change made through the admin API reaches every process within 30 s; bounty, arbitration and review rows keep the values stored on them. Every version is a `config_versions` row with its reason; the table is append-only and a rollback is a new version (CI-A-036). Not editable at run time (PUT and rollback answer 400 with rule `not_editable`; only a migration changes them): `topup.points_per_cny`, `arbitration.compensation_pct_*`, `approval.adjust_threshold_points`, `lookup.strip_params`, the limits repeated in `infra/nginx/nginx.conf`, `arbitration.panel_size`, `review.panel_size`, `bounty.publish_fee` (CI-A-036 (5)). Seed values are in migration `0002_seed_config`. Notable keys: `hot.weight_vote`, `hot.weight_comment`, `hot.weight_evidence`, `hot.half_life_hours`, `hot.recompute_seconds`, `hot.top_n`, `bounty.publish_fee`, `bounty.min_reward`, `bounty.max_reward`, `bounty.daily_publish_limit`, `bounty.max_in_progress_per_taker`, `bounty.precheck_max_rejections`, `ticket.sla_hours.<kind>`, `reputation.delta.<reason>`, `lookup.similarity_threshold`, `ai.daily_budget_points`.

## 11. Testing conventions

- Names carry the FR/E id (AGENTS.md §6). Go integration tests use Testcontainers (PG 16, Redis 7, Kafka, MinIO); no mocks for PG or Redis in integration tests.
- Required test shapes: state machine = table test of **every legal and every illegal** transition; ledger = property-style test (random concurrent postings, Σbalance = 0, no negative user balance); idempotency = replay N times, same response, one posting; consumer = deliver each message twice, one effect; contract = responses validated against `api/openapi.yaml` with `kin-openapi`.
- Frozen fixtures: compensation examples (200 → 40 = 20+18+2; 150 → 30 = 15+12+3). Publish fixture: reward 100, mode human → freezes 100 + 20, charges 1, so the poster needs 121 available; reward 10 → hold 2.
- Integration tests read their infrastructure from `YT_TEST_PG_DSN`, `YT_TEST_REDIS_ADDR`, `YT_TEST_KAFKA_BROKERS`, `YT_TEST_ES_URL`, `YT_TEST_MINIO_ENDPOINT` when these are set (agent sandbox, §13); when they are unset the tests start Testcontainers themselves (CI, the owner's machine).

## 12. Choices confirmed by the owner on 2026-12-17 (all six were **[PROPOSED]** before; CI-005, CI-008, CI-013, CI-015)

1. ULID as `char(26)` (alternative: native `uuid` with UUIDv7).
2. Error body adds `request_id` and `details` to the spec's `{code, message}`.
3. `POST /auth/refresh` and `POST /auth/logout` are not in spec §8 but are required by "refresh token revocable" (13.3); added to the OpenAPI.
4. Mediation rounding (floor to taker, remainder to poster).
5. Frontend/back-end library list in AGENTS.md §4 marked ◇.
6. Tracking-param list for URL normalisation.

## 13. Dev namespaces and test infrastructure **[PROPOSED]** (CI-025)

Agents run in a sandbox without Docker access (`AGENTS.md` §10), so they cannot start containers. The owner starts **one** shared set of middleware on the host (`make infra-up`) and gives every agent its own **namespace** `YT_NS` (`a1`, `a2`, `a3`; empty in CI and in production). Names are built in one place only (`server/internal/platform/ns`, `ai-service/yt_ai/ns.py`); no other code concatenates a namespace into a name.

| Middleware | Name with `YT_NS=a1` (empty namespace → the plain name) | Isolation |
|---|---|---|
| PostgreSQL | database `yt_a1`, role `yt_a1` that owns only that database | real: the role cannot touch another database |
| Redis | keys `yt:a1:<area>:…` instead of `yt:<area>:…` | real: ACL user `a1` limited to `~yt:a1:*` |
| Kafka | topic `a1.<topic>`, consumer group `a1.<group>` | by convention only (local single broker, no ACLs) |
| Elasticsearch | index `a1_yt_claims` | by convention only (security off locally) |
| MinIO | bucket `a1-yt-materials` | real: user `yt-a1` and policy `yt-a1`, limited to that bucket |

`make ns-create NS=a1` and `make ns-drop NS=a1` are run **by the owner** on the host (they need the superuser credentials, which agents never get); `ns-drop` removes only that namespace's database, keys, topics, indices and bucket. The residual risk of the three conventional ones is accepted: the data is local, synthetic and rebuilt by `make infra-reset`.

**Public address of the object store (CI-A-015).** `YT_MINIO_PUBLIC_URL` is the origin a browser uses for presigned links (the edge, for example `https://localhost`; Nginx passes `/yt-materials/` to MinIO with the browser's Host header). Set it **only in a deployment without a namespace** (the owner's host stack, CI, production). In a namespace leave it empty: the bucket is `<ns>-yt-materials`, the edge route does not match it, and links are signed for the internal endpoint.

## 14. One fact, one authoritative file (anti-drift rule, from CI-004 and CI-012)

Both CI-004 (telemetry `reason` list) and CI-012 (telemetry topic) were found because a fact lived in three hand-written places (PRD, architecture, contract files) and the later contract work never reached the earlier prose. Rule: every fact has **one authoritative file**; the mirrors are updated in the same change, and wherever a machine can compare them, `make contract-check` does.

| Fact | Authoritative | Mirrors that must follow | Machine check |
|---|---|---|---|
| Bounty/arbitration/claim states and `reason` codes | `docs/state-machines.md` | PRD 5 and 12.2, telemetry schema, OpenAPI enums | reasons in §1 = list under the table = telemetry enum; bounty status sets in SQL = OpenAPI = telemetry |
| Kafka topics, keys, consumers | `events/topics.yaml` | architecture 8.4, `events/README.md` | every topic in `topics.yaml` is named in `events/README.md`; every event has a schema and one topic |
| Error codes and E-numbers | `api/openapi.yaml` (`ErrorCode`, `x-spec-e`) | PRD 11.2 and chapter 13 | `ErrorCode` = `x-error-catalog`; `x-spec-e` in range |
| Config numbers | `db/migrations/0002_seed_config.up.sql` | PRD chapter 13 | `db-test` counts the rows |
| Money formulas | this file §3 | PRD 5 and 6 | fixtures in the tests |

The file `docs/doc-sync-map.md` lists the PRD and architecture sections behind each row, so the owner knows what to touch after a contract change.

## 15. Performance evidence: before-and-after numbers (CI-O-006)

An optimisation without a number is a claim. From 2026-12-29 the numbers are taken when the change is made, in one format and in one place. Before that they were asked for case by case: those of migrations 0012, 0014 and 0016 are in module READMEs, migration 0018 has plans only, and the batch lookup of CI-B-027 was never timed.

**When a PR needs them.** (a) It adds, drops or changes an index. (b) It adds or rewrites a query that runs on a route of the load scenarios (`perf/config.json`) or in a job that runs every minute. (c) It replaces per-row calls by a batch call, or adds or removes a cache. (d) Its title or description says that something got faster or cheaper. (e) In `web/` or `extension/`: it adds a runtime dependency, or changes how many requests a page sends when it opens. No other PR needs them: do not measure for its own sake.

**How.** Before and after are taken in one sitting: the same data, the same machine, the same tool, minutes apart. Two numbers from different days are not a comparison.

| Kind | "Before" is | How |
|---|---|---|
| query (a, b) | the same transaction after `DROP INDEX`, or the old statement | A script in your module's `testdata/`: one transaction that ends in `ROLLBACK` (the seed rows included), on your own namespace database with nothing else running, as module bounty's `explain_list_indexes.sql` does. `EXPLAIN (ANALYZE, BUFFERS)`. The time is the median of at least 20 runs with `make perf-queries` (`perf/README.md` has the shape of a script) |
| batch (c) | the per-row calls | As a query, and also: count the statements, and time both sides over real connections, so that the round trips count |
| route (b, c, d) | the server built from the merge base | `make perf-compare` (`perf/README.md`): a fixed rate that the "before" build passes, 5 s of warm-up that is not measured, three runs each, both builds on the same migration version |
| page (e) | the build of the merge base | The gzip size of the changed chunks from the build output; the number of API requests on first load, counted in the page test |

**What to record.** A field that could not be collected is written "not collected" with the reason; it is never left out and never estimated.

- Always: the date, the agent, both commits, the machine (sandbox aN or the owner's host, and what shares it), the rows in the tables involved, the command, the number of runs.
- Query and batch: the plan node and the index it uses, rows read and rows returned, the execution time in ms (median), buffers (hit + read), statements per request.
- Route: offered and achieved QPS, the seconds measured, the requests sent, the error rate and the errors by status, P50, P95, P99 and max per route.
- A route comparison (`make perf-compare`) also carries one control, the same commit on both sides, taken in the same sitting (CI-B-029): the side that runs second finds the caches the first one filled, which made it 21 % faster at P50 with identical code in a2's control of 2026-12-29. The entry shows both tables and reads the change net of the control; a difference no larger than the control's is "no measurable gain". This stays the rule after the tool clears the caches between the runs: the control then shows that it does.
- Resources during a route run: the server's CPU and memory; PostgreSQL connections that are active, idle in a transaction, or waiting on a lock (the maximum of 1 s samples); `seq_scan` and `idx_scan` of the tables involved (the difference over the run); Redis `keyspace_hits` and `keyspace_misses` (the difference); the outbox rows still pending at the end; the consumer lag where the tool can read it.
- Not available in this version: GC pauses and the time a request waits for a pool connection as numbers over a run, statement statistics (`pg_stat_statements`). The metrics of §8 are specified, but the server does not export them yet (row 49 of `docs/deferred.md`).
- On main since #231 (CI-O-007): statements per request and database time per request (`db_queries`, `db_ms` of the request log, §8), and profiles and the goroutine count through pprof (`YT_DEBUG_ADDR`). A build from before #231 has neither: "not collected".
- Redis hits and misses are collected on the owner's host only: a namespace's Redis user may not run `INFO`, and the numbers are those of the whole shared Redis (CI-D-017 (3)).

**Where.** (1) The table in the PR description. (2) One file `docs/perf/entries/YYYYMMDD-<agent>-<topic>.md` from the template in `docs/perf/README.md`: one file per measurement, as in the journal, so that no two agents edit the same file. (3) The module README names the entry in one line and does not repeat the numbers (§14). The journal entry of type `perf` (AGENTS.md §7) may be the one line that names the perf entry.

**S1 and the cache hit rate (CI-D-021).** The `full` profile of S1 picks claims with a skew (95 % of the reads of `getClaim` and `lookupClaims/hit` on the 500 claims of the default seed, 5 % uniformly on the rest), because real traffic is concentrated on a few claims (architecture 1.1). Architecture 13.3's "hit rate above 90 %" is judged from `cache_requests_total{cache="claim_page"}` over that run, not from the line of the whole Redis instance, which counts every key of every cache. The uniform pick stays as a run of its own (cold cache), reported and not judged on the hit rate. No threshold changed.

**Reading the numbers.** A sandbox run shares its CPUs with the load driver and its middleware with the other agents: its numbers compare before with after, and say nothing about capacity. Capacity numbers come only from the owner's k6 run on the host. A measurement that shows no gain, or a loss, is recorded as it is; the PR then says why the change is still wanted, or drops it.
