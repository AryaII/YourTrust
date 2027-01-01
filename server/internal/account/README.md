# internal/account — register, login, tokens, profile, settings, reputation (agent B)

Contracts: PRD 3.7 / 13.3 (FR-AC-1, E37–E41), PRD 3.1 FR-PL-4 / 13.1 (settings), `docs/conventions.md` §7,
`api/openapi.yaml` tags `auth`, `account` and `settings`, the token contract in `docs/phase1-a2-brief.md` (update of
2026-12-20), `docs/state-machines.md` §8 (reputation). Tables owned here: `users`, `user_domain_reputation`,
`reputation_events`, `certifications`, `user_settings`. Queries: `queries/account.sql` and
`queries/reputation.sql` → `accountdb` (sqlc); the settings queries are hand-written pgx in
`settings.go` (no sqlc in the sandbox; they move to `queries/account.sql` later).

Token **checking** is `platform/auth` (`auth.Required`, `auth.JWT`); this module only **issues** and **revokes** tokens.

## Endpoints

| Operation | Route | Notes |
|---|---|---|
| `register` | `POST /api/v1/auth/register` | 201 `TokenPair` (registration logs in). E39 → 400 with `details.fields`; E37 → 409 `EMAIL_TAKEN` / `PHONE_TAKEN`; E38 → 409 `NICKNAME_TAKEN` (case-insensitive) |
| `login` | `POST /api/v1/auth/login` | `account` = email (case-insensitive) or phone. Wrong or unknown → 401 `INVALID_CREDENTIALS`; E40 → 429 `LOGIN_LOCKED` + `Retry-After`; E41 → 403 `ACCOUNT_BANNED` (only after a correct password) |
| `refreshToken` | `POST /api/v1/auth/refresh` | rotation: the presented token is marked used, a new pair issued. Presented again within 10 s of its first use → another new pair (grace, CI-O-014); later, or revoked by logout → 401; banned → 403; Redis down → 503 (fail closed). Body mode or cookie mode, see "Where the refresh token travels" |
| `logout` | `POST /api/v1/auth/logout` | `auth.Required` on `Deps.LogoutVerifier`: every check of the access token stays, but not the per-user request limit (CI-O-012 (1); `cmd/api` passes the bare `auth.JWT`, `TestNfrSec_LogoutNotLimited_Integration`), so a user whose bucket is full can still leave; no ban check (conventions §7). Revokes the access token's `jti` and the request's refresh token when it is the caller's (an invalid or foreign one is ignored): the body's when non-empty, else the cookie's (see below). Always revokes the access token and answers 200 (CI-B-033): an empty or absent `refresh_token` without `X-YT-Client: web` revokes only the access token and neither reads nor touches the cookie (CI-043; `TestFR_AC_1_Logout_Integration`); with the header and no cookie, 200 and the cookie is cleared (`TestFR_AC_1_LogoutWithoutRefreshToken_Integration`). A body that is not a JSON object → 400. Redis down → 503 |
| `getMe` | `GET /api/v1/me` | status and roles read from the DB; banned → 403. Contact data masked; reputation for all 9 domains (missing row = 0) |
| `getSettings` | `GET /api/v1/settings` | `Gates.Required()` (a banned user may read). No `user_settings` row → the column defaults (`full_url_lookup` and `auto_hint` true, empty list); reading writes no row. `is_reviewer` / `is_arbitrator` come from `users` |
| `getRoleEligibility` | `GET /api/v1/settings/eligibility` | FR-AC-6, CI-O-005. `Gates.Required()`. 200 `RoleEligibility`: per role every condition the switch checks (`reviewer`: reputation; `arbitrator`: reviewer, reputation, reviews) with `met`, `required`, `current`, `domain` (the best domain, for reputation). Read-only, no lock. AI account: both `eligible=false` |
| `listMyCertifications` | `GET /api/v1/certifications` | FR-AC-2, CI-C-016 (6) (`certifications.go`). `Gates.Required()` (guest → 401; a banned user may read). The caller's requests in every status, newest first (`created_at DESC, id DESC`); `domain` null for `real_name` and `media`; `page`, `page_size` (≤ 50), depth ≤ 10 000; page and `total` from one read-only snapshot. Material keys and the encrypted detail are never read (moderators only). `idx_certifications_user`'s `user_id` prefix finds the rows; the sort covers one user's few rows. 200 `CertificationPage` |
| `createCertification` | `POST /api/v1/certifications` | FR-AC-2, CI-B-030 (`certify.go`, `certcrypt.go`). `Gates.Active()` (guest 401, banned 403 `ACCOUNT_BANNED`), `Idempotency-Key` required. Body: `type` `real_name`/`domain`/`media`; `domain` required for `domain`, absent otherwise (null counts as absent); `material_keys` 1 to 5, each once; `detail` ≤ 1000 characters → 400 `VALIDATION_FAILED` with every field. Then `idempotency.Lookup` on the pool (a replay or a reused key never asks the object store), the materials (`CertMaterials`, below) **outside any transaction** → 400 on `material_keys` (CI-B-032 (a); numbers: `docs/perf/entries/20261231-b-content-evidence-cert-store-outside-tx.md`); then, in the idempotency run (which also answers a material refusal, so a racing retry is replayed): a per-user advisory lock; a `pending` or `approved` request of the same `(type, domain)` → 409 `CERTIFICATION_EXISTS` (a `rejected` one does not block); insert `pending` with `material_keys` and the sealed `detail` (the old `material_ref` column is neither read nor written, so a later migration can drop it: `docs/deferred.md` row 56 (a)). No ticket (`CertTickets`, no-op), no domain event. 422 only for a reused key with another body (conventions §6). 201 `Certification` |
| `updateSettings` | `PUT /api/v1/settings` | `Gates.Active()` (banned → 403 `ACCOUNT_BANNED`). Partial update (CI-C-007 (3)), see "Settings" below. Invalid body → 400 `VALIDATION_FAILED`; `details.fields` names each bad field (`skip_domains[3]`); nothing is written |

## How it works

- **Passwords** (`password.go`): argon2id, PHC string `$argon2id$v=19$m=…,t=…,p=…$salt$hash`, parameters stored per
  hash (production 19 MiB / t=2 / p=1, tests `TestHashParams`). At most `GOMAXPROCS` hashes run at once (memory bound).
  Unknown accounts are verified against a dummy hash so timing does not reveal whether an account exists.
- **Tokens** (`tokens.go`): HS256 with `YT_JWT_SECRET`. Access: `aud=user`, `kind`, `sub`, `jti`, `exp` ≤ 15 min (clamped
  whatever `auth.access_ttl_minutes` says). Refresh: `aud=refresh`, 7 days (`auth.refresh_ttl_days`), own `jti`.
- **Where the refresh token travels** (`refreshcookie.go`, CI-O-012 (2), conventions §7). The header `X-YT-Client`
  picks the mode of `login` and `register`: `web` = cookie mode, absent or `plugin` = body mode, any other value → 400
  `VALIDATION_FAILED` before any work. Cookie mode sets `yt_rt` with exactly `Path=/api/v1/auth`, `Max-Age` (the
  token's `exp − iat`, i.e. `auth.refresh_ttl_days`), `HttpOnly`, `Secure`, `SameSite=Strict`, and answers
  `refresh_token: ""`. For `refreshToken` and `logout` the body decides: a non-empty `refresh_token` is body mode, the
  cookie is neither read nor set nor cleared, and a new token comes back in the body. An empty one (or no body) is
  cookie mode. `refreshToken` then requires `X-YT-Client: web` (401 `UNAUTHENTICATED` without it, cookie untouched, so
  a cross-site request cannot clear it), then a cookie (401 and the cookie cleared without one); it rotates the cookie
  and answers `""`. `logout` never answers 401 for a missing refresh token (CI-B-033): it always revokes the access
  token; with the header it also revokes the cookie's token when there is one and clears the cookie, without the
  header the cookie is neither read nor touched. A refusal (401, 403 `ACCOUNT_BANNED`) clears the cookie, except a token that is
  already spent (used by a refresh more than 10 s ago, or logged out): an old tab refreshing with a cookie that another
  tab has already rotated must not delete the cookie that tab just set. A 5xx (Redis down → 503) keeps it, on refresh and on logout, so a
  retry or a later logout can still use it (CI-B-033). A token that came by cookie is never written
  into a response body or a log line (`TestFR_AC_1_CookieTokenNeverLogged_Integration`). Rotation, the denylist, bans
  and the grace time are the same code in both modes. `Secure` is never switched off. Every browser keeps it
  over `https://localhost` (the Nginx gateway); Chrome and Firefox also from `http://localhost`, Safari not, and no
  browser over plain HTTP from a LAN address. The tests read the `Set-Cookie` header directly, so they need no TLS.
- **Revocation**: key `NS.RedisKey("jwt","revoked",jti)` (the key `auth.JWT` reads), TTL = remaining token life.
  The value says who wrote it: logout writes `1`; a refresh writes `u:<unix ms of the first use>` with one `SET NX GET`
  (Redis 7), which also returns an existing entry in the same step.
- **Grace time** (CI-O-014, conventions §7, `refreshGrace` in `tokens.go`, a constant, not a parameter): a refresh token
  presented again at most 10 s after a refresh first used it gets a new pair, in both modes (cookie mode sets the
  cookie), so a refresh whose answer never reached the client (a reload or a closed page while it loads, a dropped
  connection) does not sign the user out. Counted from the first use; a presentation inside it does not extend it.
  Logout overwrites the mark with `1`, so a logged-out token has no grace, also within 10 s of a refresh. The ban is
  checked before the denylist, inside the grace time too. Refreshes at the same moment with one token therefore all
  succeed, each with its own pair (before CI-O-014 exactly one won). Cost accepted by the owner: whoever replays a
  stolen token within the 10 s also gets a pair. A request cancelled after the mark (the client gave up) fails in its
  next database read (503) and issues nothing; the retry within 10 s gets the pair
  (`TestFR_AC_1_RefreshGraceClientGaveUp_Integration`). Tests: `refreshgrace_integration_test.go`.
- **Login lock, two levels** (`loginguard.go`, E40 as decided in CI-B-011 (2)): one Lua script checks both locks and
  counts an attempt **before** the password check, at two levels. *Pair* = account + client address:
  `auth.login_fail_limit` (5) failures lock only that pair for `auth.login_lock_minutes` (15), so an attacker at another
  address locks itself, not the owner. *Account*: `auth.login_fail_account_limit` (20) failures from all addresses within
  that time lock the whole account, for every address. A correct password clears its own pair counter and gives back its
  own unit of the account counter; failures from other addresses still count. Both locks answer 429 `LOGIN_LOCKED` +
  `Retry-After`. The subject is the account (`user:<id>`, so email and phone share one counter) or, for an unknown
  identifier, `acct:<identifier>`, with the same rule. Each attempt touches only the store that admitted it (Redis or
  the in-process fallback), so a success never gives back a unit it did not take. Counting at the start has one edge:
  in a burst of parallel attempts, the 21st locks the account at `Begin`, even when one of the first 20 later turns out
  to be the owner's correct password (the unit cannot be given back after the lock reset the counter). Like the
  single-level lock before it, this errs on the strict side, so the answers do not reveal whether an account exists
  (`TestNfrSec_LoginAnswersIndistinguishable_Integration`). The address is the per-address limit key (IPv4, or IPv6 /64).
  Keys `yt:rl:login_pair_{fail,lock}:<h>` and `yt:rl:login_acct_{fail,lock}:<h>`, `<h>` = HMAC-SHA256 of the subject
  (and, for the pair, the address) with a key derived from `YT_JWT_SECRET` (a plain hash of a phone number could be
  brute-forced). Redis failing → in-process counter with the same rule (per instance until Redis is back), swept at
  most once a minute and capped at 100 000 entries (when full, new subjects are refused with 429).
- **Validation (E39)**: nickname `^[\p{Han}A-Za-z0-9_]{2,20}$`; email printable ASCII (so Go and PostgreSQL lower-case
  it the same way), lower-cased; phone `^1[0-9]{10}$`; password 8–64 characters with an ASCII letter and an ASCII digit.
- **No transactions.** Every write is one statement; `config_params` are read before it. No request ever holds one pool
  connection while waiting for another (`TestFR_AC_1_PoolOfTwo_Integration`: 2 connections, 12 concurrent requests per path).

- **Per-address limit (NFR-SEC, PRD 13.3)** (`ratelimit.go`): `register` and `login` each admit `auth.ip_per_minute`
  (10, `config_params`, counted separately for the two routes, CI-B-011 (3)) requests per client address in any 60 s,
  before the body is read (a refused request costs no decoding, no query, no
  hash); over it → 429 `RATE_LIMITED` + `Retry-After`. Every attempt counts, valid or not. The address is gin's
  `ClientIP` (the edge Nginx overwrites `X-Forwarded-For`/`X-Real-IP`; the server has no published port); IPv6 counts
  per /64. The limiter is `Deps.IPLimit`, an interface: `cmd/api` passes `claim.Limiter` (Redis sliding window, in-process
  fallback at half the limit), so this module does not import claim. Nginx's `yt_login` zone is the first line
  (it shares one count across login, register and refresh); this one holds without the edge.
- **Settings** (`settings.go`, FR-PL-4 server side, CI-C-007 (3)): only the fields present in the body change; a
  present field that is `null` or of the wrong type is 400; unknown fields (also `is_reviewer`) are ignored, because
  roles change only through `switchReviewer`. `skip_domains` is replaced as a whole (at most 200 entries of at most 255
  characters, the schema limits). Each entry is normalised as the extension's `normalizeSkipDomain` does (PRD 13.1):
  lower case, IDN → punycode (WHATWG profile), every leading `www.` and a trailing dot removed, a pasted address keeps
  only its host, a leading `*.` is dropped, IPv6 in the WHATWG form; the host is at most 253 characters, and a numeric
host must be a canonical dotted quad (`127.1` or `0x7f.0.0.1` is 400: WHATWG rewrites them, so they would never match).
Then duplicates are removed (the first keeps its
  place). Normalising a stored entry again changes nothing, so a list the extension already cleaned comes back as it
  was sent. Writing is two statements on the pool, no transaction: `INSERT … ON CONFLICT DO NOTHING` creates the row
  with the column defaults, then one `UPDATE … SET col = COALESCE($n, col)` changes the present fields under the row
  lock, so concurrent updates of different fields all survive (`TestFR_PL_4_SettingsConcurrentPartialUpdates_Integration`,
  pool of 2, 12 requests). A body with no field is a read and writes nothing. `updated_at` is set by the table's
  `touch_updated_at` trigger. No cache: the extension reads the settings once per panel session.
- **Reputation** (`reputation.go`, the API in `api.go`; FR-RV-6, FR-RV-7, `docs/state-machines.md` §8): per
  `(user, domain)`, never below 0, changed only by the fixed steps in `config_params` `reputation.delta.<reason>`
  (`LoadSteps` reads all twelve before the transaction). `ApplyReputation(ctx, tx, steps, now, changes)` runs on the
  caller's transaction (the verdict, the closed panel, the consumer's `processed_events` row): it creates and locks the
  `(user, domain)` rows in ascending order (no deadlock between callers), appends one `reputation_events` row per change
  and sets the score. The event records the change **that was applied**: a step that would go below 0 is cut (−3 at
  score 1 is stored as −1, at 0 as 0, CI-B-016 (5)), so `score = Σ delta` always holds and the floor is 0. A change is
  identified by `(user, domain, reason, ref_type, ref_id, verdict_seq)` (`uq_reputation_events_dedupe`): applying it
  again writes nothing and returns `Applied=false` with the current score, so a redelivered event or a resumed
  recompute counts once; a new `verdict_seq` (§3 C6) is a new event, and old events are never edited (the table is
  append-only by trigger). The six verdict rules must carry `verdict_seq` (≥ 0; the first round of a claim is 0) and the
  other rules must not, because the index reads a NULL `verdict_seq` as 0 (FR-RV-4, CI-B-020 (3)). An unknown reason, domain or id is an error and nothing is written; only the twelve §8 reasons pass, even when a
  caller builds its own `Steps`, and no step may exceed ±`MaxReputationStep` (1000). No endpoint writes
  reputation: nothing buys, transfers or exchanges it (`TestFR_RV_6_*` walks the API and the sources).
  `RoundCredits(ctx, tx, reason, refType, refIDs, verdictSeq)` reads which users a verdict round's rule credited, on the
  caller's transaction (FR-RV-5: the overturn finds round n's verdict through its `review_agreed` rows, CI-B-021 (4));
  `HeldEvidenceCredit(ctx, tx, claimID, beforeSeq)` the authors who hold `evidence_supported_verdict` on a claim (more
  of those rows than `verdict_overturned_author` rows): not paid again by a confirming round, debited by an overturn.
- **`bounty_accepted`** (`bounty_reputation.go`): `BountyAcceptedHandler` gives the taker +5 when
  `bounty.status_changed` goes to `completed` with `reason` `accepted`, `auto_accepted` (B10) or `arbitrated` (B14),
  not `mediated` or `forced`; the `processed_events` row and the change commit together. Registered in the worker as
  group `reputation-bounty` of `bounty.events` (`cmd/worker/reputation_bounty_job.go`); the taker and the claim's
  domain come from `cmd/internal/adapters.BountyTakers` (`bounty.TakerOf` + `claim.Directory`, CI-B-016 (2)). An AI
  taker gets it too (CI-B-016 (4)). Unknown bounty or no taker: dead-lettered.
- **`make seed-reviewers [DOMAIN=technology]`** (`cmd/worker/seed_reviewers.go`, development only, refused unless
  `YT_ENV` is `dev` or `ci`): 6 users `rv_<domain>_<n>` / `seed.reviewer<n>.<domain>@yourtrust.test` with both
  switches on, reputation 85 in the domain (reason `dev_seed` through `ApplyDevSeedReputation`, which is not in
  `api.go` and refuses production; `ApplyReputation` refuses that reason, CI-B-016 (6)) and 5 votes on closed panels
  of one folded seed claim, inserted as fixtures without event or outbox rows; prints their logins. Repeatable: same users, new passwords, only what is
  missing is added.

- **Role switches** (`roles.go`, FR-AC-6, CI-B-024): `switchReviewer` and `switchArbitrator` (`POST
  /api/v1/settings/reviewer|arbitrator`, `Gates.Active()`, body `{"enabled": bool}`) → 200 `Settings`. On: reviewer
  needs `review.min_reputation` (60) in at least one domain; arbitrator needs the reviewer switch, `arbitration.min_reputation`
  (80) in at least one domain and `arbitration.min_reviews` (5) completed reviews (votes on closed panels; module
  review's `CompletedReviews` through `cmd/api`'s `accountReviews`, on the switch's transaction). Otherwise 403
  `FORBIDDEN`, a message naming every gap and `details.gaps`; nothing is written. AI accounts → 403. Off is always
  allowed; reviewer off also turns arbitrator off. Parameters are read before the transaction; the user row is locked
  `FOR UPDATE`; an unchanged pair writes nothing. Panels already assigned are not touched.
  **Eligibility (CI-O-005):** `conditions` is the only code that computes a switch's conditions. The switch refuses
  with the unmet ones (`unmet` → `details.gaps`, same order); `getRoleEligibility` (`Eligibility`) shows all of them
  for both roles, read on one read-only REPEATABLE READ transaction after the thresholds are read. Tests
  (`eligibility_integration_test.go`) walk every state (no reputation, below and at each threshold, reviewer off and on,
  4 and 5 reviews) and check that `eligible` is true exactly when the switch answers 200, and that the gaps are the
  unmet conditions. The PRD's two further reviewer conditions (real-name certification; no removed content or
  restriction in the last 30 days) are not checked, on purpose (`docs/deferred.md` row 46).
- **Public profile** (`profile.go`, FR-AC-7 server half, CI-B-025): `getUserProfile` (`GET /api/v1/users/{user_id}`,
  `Gates.Optional()`: guests read it, a bad token is 401) → 200 `PublicProfile`: nickname, all 9 domain scores,
  `claims_count` and `evidences_count` of what a visitor can open (module claim's `AuthorCounts` through `cmd/api`'s
  `accountAuthors`, on the pool), the approved certifications. Unknown or malformed id → 404. A banned user's profile
  is shown without the ban. No contact data, roles, status or points. `certification_details` (CI-B-025 (2)): each
  distinct approved `(type, domain)` once, in the order applied for, `domain` null for `real_name` and `media`; the
  deprecated `certifications` (each type once) is still filled until the owner deletes it (`docs/deferred.md` row 42).
  `service_rating` (FR-BT-8, CI-O-008): the count and mean of the service ratings the user may see, from module
  bounty's read-only `ServiceRatingOf` through `cmd/api`'s `accountRatings` (`api.go` `ServiceRatings`; the window
  `bounty.rating_window_days` is read first, then the totals, both on the pool). Absent when module bounty is not
  wired, and absent when the read fails (logged as `service rating unavailable`; the profile is still served).
  Tests: `TestFR_BT_8_ProfileServiceRating` (module, `profile_integration_test.go`) and
  `TestFR_BT_8_ProfileServiceRatingProductionWiring` (`cmd/api`).
- **Arbitration red dots** (`api.go` `PendingArbitrations`, FR-AC-7, CI-B-025 (1), CI-C-017 (5)):
  `UserMe.pending_as_arbitrator` (the 仲裁 entry), `pending_as_party` (我的记录) and their sum `pending_arbitrations`
  on `getMe` and on the user of every token pair come from module arbitration's read-only split through `cmd/api`, on
  the pool after the user's own reads (`cmd/api`'s `accountPending` over `arbitration.PendingCounts`, with the API
  clock). With `Deps.Pending` nil (module tests) the three fields are absent (the contract reads absent as 0); a
  failing read is logged and leaves all three out rather than failing login. `arbitration.PendingCount` (the old
  total) is no longer used by module account: the owner may remove it.
- **Notification red dot** (`api.go` `UnreadNotifications`, FR-AC-5, CI-C-016 (5)): `UserMe.unread_notifications`
  the same way, from module notification's `UnreadCount` through `cmd/api`'s `accountUnread` (on the pool).

- **Certification requests** (`certify.go`, `certcrypt.go`, FR-AC-2, CI-B-030). *Materials*: the object-store check
  lives in module claim (`claim.CertificationVerifier`, next to the evidence check it shares: owner prefix, stat,
  size, type, first bytes); `cmd/api`'s `accountCertMaterials` adapts it to `CertMaterials`, because account may not
  import claim. Only `certification/<caller>/<ulid>` keys (from `presignUpload` with `purpose: certification`) pass;
  an evidence key or another user's key is 400; evidence refuses certification keys and no download link is ever
  signed for them, so no module has to ask another which keys it used. *Detail*: AES-256-GCM (standard library),
  stored as version byte `1`, 12-byte random nonce, ciphertext and tag; the certification id is the additional data,
  so a value copied onto another row does not open. A blank or absent detail is NULL. The key is
  `config.Config.CertDetailKeyBytes()` (`YT_CERT_DETAIL_KEY`, base64 of 32 bytes; dev/ci without it: the public
  development key and one WARN at start; elsewhere the API server refuses to start). Neither key nor plain text is
  logged, returned or put in an error. *Two requests at once*: `pg_advisory_xact_lock(hashtextextended(
  'account:certification:' || user_id, 0))`, then the check, then the insert. An advisory lock rather than
  `users ... FOR UPDATE`: the row lock would also block the `FOR KEY SHARE` that every insert referencing the user
  (votes, evidence, ledger rows) takes, for as long as this transaction lasts. The materials are verified before the
  transaction opens, after `idempotency.Lookup` (CI-B-032 (a)): no pool connection is held while the store answers
  (`TestFR_AC_2_CertificationStoreHangPool_Integration`, `…RetryRacesFirst…`).
- **Upload clean-up** (`api.go` `ReferencedCertificationKeys`, CI-O-012 (3)): which of a list of keys a certification
  request refers to (`material_keys`, any status), for module claim's clean-up job through `cmd/worker`. One
  statement per list (a scan of `certifications`, which holds one row per request; the array overlap drops rows
  before they are expanded); read-only, on the job's own connection; an error makes the job delete nothing.

## Not here yet

- The review of a certification request (approve, reject, `certification.result`) belongs to the back office
  (`docs/deferred.md` rows 47 and 56): it plugs a ticket writer into `Deps.CertTickets` and reads `detail_enc` with
  `DetailSealer.Open`. Certification (P2) must not call `ApplyReputation`.
- A partial unique index on live `(user_id, type, domain)` as a backstop to the advisory lock (owner, row 56). No
  test data in this module has two live rows of one `(type, domain)` for a user any more.
- Refresh-token reuse detection (revoke the whole family when a rotated token comes back).
- Telemetry `user_registered` (`channel`): `channel` is validated but has no path to `telemetry.events` yet (CI-043 (6)).

## Tests

`make test-fr FR=FR-RV-6` and `FR=FR-RV-7`: `reputation_test.go` (steps from config, floor, lock order, refused
changes, the handler's filter, the walk over the API and the sources) and `reputation_integration_test.go` (seeded
steps, per-domain score = Σ events, append-only, replay, 12 concurrent requests on a pool of 2 with one winner and no
deadlock, the handler run twice); `cmd/worker/seed_reviewers*_test.go` (eligible users, repeatable, refused in
production).

`make test-fr FR=FR-PL-4` — settings: `settings_test.go` (normalisation, partial-update parsing) and
`settings_integration_test.go` (defaults, partial update, invalid body, auth and ban, concurrency on a pool of 2).

`make test-fr FR=FR-AC-6` — `roles_test.go` (body parsing, the gap message) and `roles_integration_test.go` (the
reviewer threshold with the highest domain, no reputation, the arbitrator's three gaps at once, off and cascade, AI
refused, guest/banned/bad body, 12 concurrent switches on a pool of 2 never leaving arbitrator without reviewer);
`cmd/api/account_reviews_integration_test.go` (the real review count: a recused task does not count).

`go test -tags integration -run TestFR_AC_7 ./internal/account/ ./cmd/api/` — `profile_integration_test.go` (the
fields, a pending certification hidden, no contact data, 404, bad token 401, a banned user) and
`cmd/api/account_authors_integration_test.go` (the real counts: folded claims, folded evidence and evidence on a
folded claim are not counted).

`go test -tags integration -run TestFR_AC_2 ./internal/account/` — `certifications_integration_test.go` (every
status newest first, another user's rows absent, null domain, paging and total, no material key in the body, contract
schema, guest 401, banned may read, bad paging 400, 12 reads on a pool of 2). `make test-fr FR=FR-AC-2` adds
`certify_test.go` (body rules, the sealer: version, fresh nonce, wrong key/row/byte/version refused) and
`certify_integration_test.go` (each type stored with keys and sealed detail, no ticket, no outbox row; 409 for a
pending or approved twin, not for a rejected one; guest, banned, no key, domain rule, foreign or evidence keys, store
down; replay without a second store call, a reused key 422, a 409 not stored; two identical requests at once ×10:
one 201 and one 409; 12 on a pool of 2: one row; the log of one request holds neither detail nor key);
`cmd/api/certification_integration_test.go` (the production wiring, with real MinIO when set) and
`cmd/api/main_test.go` (`TestFR_AC_2_ServeChecksCertDetailKey`).

`make test-fr FR=FR-AC-1` — unit (`account_test.go`) and integration (`account_integration_test.go`, `-tags integration`,
needs `YT_TEST_PG_DSN` and `YT_TEST_REDIS_ADDR`; skips without them).

NFR-SEC: `go test -tags integration -run TestNfrSec ./...` (`make test-fr` cannot map NFR ids, CI-B-010 (4)). Here:
`ratelimit_test.go` (the per-address limit read from `config_params`, and its key); `loginguard_test.go` and
`TestNfrSec_TwoLevelLoginLock*_Integration` (the three CI-B-011 (2) rules in process and on Redis, 50 parallel attempts
from 50 addresses → exactly 20 reach the password check). On the production wiring, `cmd/api/nfr_sec_integration_test.go`:
50 parallel register (and login) calls from one address → exactly 10 pass, Redis down → 5; every mounted route × no
token, valid token, banned user; no password, token, snippet, evidence or comment body or vote value in any log line.
`cmd/api/nfr_sec_limits_integration_test.go`: the per-user `castVote` and `createComment` limits.
`cmd/api/nfr_sec_test.go`: every SQL text passed to `Exec`/`Query`/`QueryRow`/`Prepare`/`Queue` is a constant.
