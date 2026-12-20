# internal/account — register, login, tokens, profile (agent B)

Contracts: PRD 3.7 / 13.3 (FR-AC-1, E37–E41), `docs/conventions.md` §7, `api/openapi.yaml` tags `auth` and `account`,
the token contract in `docs/phase1-a2-brief.md` (update of 2026-12-20). Tables owned here: `users`,
`user_domain_reputation`, `certifications` (read only so far). Queries: `queries/account.sql` → `accountdb` (sqlc).

Token **checking** is `platform/auth` (`auth.Required`, `auth.JWT`); this module only **issues** and **revokes** tokens.

## Endpoints

| Operation | Route | Notes |
|---|---|---|
| `register` | `POST /api/v1/auth/register` | 201 `TokenPair` (registration logs in). E39 → 400 with `details.fields`; E37 → 409 `EMAIL_TAKEN` / `PHONE_TAKEN`; E38 → 409 `NICKNAME_TAKEN` (case-insensitive) |
| `login` | `POST /api/v1/auth/login` | `account` = email (case-insensitive) or phone. Wrong or unknown → 401 `INVALID_CREDENTIALS`; E40 → 429 `LOGIN_LOCKED` + `Retry-After`; E41 → 403 `ACCOUNT_BANNED` (only after a correct password) |
| `refreshToken` | `POST /api/v1/auth/refresh` | rotation: the presented token is revoked, a new pair issued. Reused/revoked → 401; banned → 403; Redis down → 503 (fail closed) |
| `logout` | `POST /api/v1/auth/logout` | `auth.Required`; revokes the access token's `jti` and the body's refresh token if it is the caller's. Redis down → 503 |
| `getMe` | `GET /api/v1/me` | status and roles read from the DB; banned → 403. Contact data masked; reputation for all 9 domains (missing row = 0) |

## How it works

- **Passwords** (`password.go`): argon2id, PHC string `$argon2id$v=19$m=…,t=…,p=…$salt$hash`, parameters stored per
  hash (production 19 MiB / t=2 / p=1, tests `TestHashParams`). At most `GOMAXPROCS` hashes run at once (memory bound).
  Unknown accounts are verified against a dummy hash so timing does not reveal whether an account exists.
- **Tokens** (`tokens.go`): HS256 with `YT_JWT_SECRET`. Access: `aud=user`, `kind`, `sub`, `jti`, `exp` ≤ 15 min (clamped
  whatever `auth.access_ttl_minutes` says). Refresh: `aud=refresh`, 7 days (`auth.refresh_ttl_days`), own `jti`.
- **Revocation**: key `NS.RedisKey("jwt","revoked",jti)` (the key `auth.JWT` reads), TTL = remaining token life.
  Refresh uses `SET NX` on that key, so of two requests with the same refresh token exactly one wins.
- **Login lock** (`loginguard.go`): Lua script counts an attempt **before** the password check (lock check + `INCR` in
  one step); the `limit`-th failure (5, `auth.login_fail_limit`) locks for 15 min (`auth.login_lock_minutes`); a success
  clears the count. Keys `yt:rl:login_fail:<h>` / `yt:rl:login_lock:<h>`, `<h>` = hash of the account (no personal data
  in Redis). Redis failing → in-process counter with the same rule (per instance until Redis is back).
- **No transactions.** Every write is one statement; `config_params` are read before it. No request ever holds one pool
  connection while waiting for another (`TestFR_AC_1_PoolOfTwo_Integration`: 2 connections, 12 concurrent requests per path).

## Not here yet

- Register/login limit of 10 per minute per IP (PRD 13.3) → NFR-SEC (Lua limiter shared with votes and bindings).
- Refresh-token reuse detection (revoke the whole family when a rotated token comes back).

## Tests

`make test-fr FR=FR-AC-1` — unit (`account_test.go`) and integration (`account_integration_test.go`, `-tags integration`,
needs `YT_TEST_PG_DSN` and `YT_TEST_REDIS_ADDR`; skips without them).
