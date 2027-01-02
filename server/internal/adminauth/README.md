# adminauth — admin sign-in, second factor, trusted devices (agent A)

CI-A-035 (decided 2027-01-02), migration `0022_admin_foundation`, contract 50. Operations (x-owner A, NFR-SEC):

| Operation | Route | Gate |
|---|---|---|
| `adminLogin` | `POST /admin/api/v1/auth/login` | none (`security: []`) |
| `adminVerify2fa` | `POST /admin/api/v1/auth/verify-2fa` | none |
| `adminRefresh` | `POST /admin/api/v1/auth/refresh` | none: the refresh token is the credential |
| `adminLogout` | `POST /admin/api/v1/auth/logout` | `AdminOp("adminLogout")` (any role) |
| `adminMe` | `GET /admin/api/v1/me` | `AdminOp("adminMe")` (any role) |

## What an admin is

A `users` row with at least one `admin_roles` row, and a TOTP secret in `admin_second_factors`. Nobody becomes an admin by
registering: `api admin-create` (cmd/api, `admincreate.go`) creates the account through module account's own
registration (or takes an existing non-admin account), grants the roles (`granted_by` NULL) and enrols a fresh TOTP secret
in one transaction with an `audit_logs` row (`action = admin_create`), then prints the `otpauth://` link once. AI accounts
are refused. Two runs for one account are serialised (advisory lock); devices trusted in an earlier admin period of the
account are revoked. Roles are read from `admin_roles` on every admin request (`RoleReader`, the API's `auth.RoleSource`), never
from the token.

This module never reads `users` and never imports module account: cmd/api adapts the account (`Accounts`), the argon2id
check (`Passwords`, account's `Hasher`) and the login lock (`Guard`, account's `LoginGuard` with the `auth.login_*`
parameters). Admin lock subjects carry the prefix `admin:`, so admin sign-in failures lock the admin sign-in only, not the
user login of the same account.

## Sign-in

1. **Password** (`adminLogin`): an unknown account, a wrong password, an account without a role or without a second
   factor, and an AI account all answer the same 401 `INVALID_CREDENTIALS` and all count towards the lock (429
   `LOGIN_LOCKED` with `Retry-After`). A banned admin learns it (403 `ACCOUNT_BANNED`) only after a correct password. The
   answer is a `challenge_id` (32 random bytes, Redis `yt:adminauth:challenge:<id>`, 5 minutes) and `device_trusted`.
2. **Code** (`adminVerify2fa`): RFC 6238 (6 digits, 30 s, HMAC-SHA1, the step before and after accepted). Attempts are
   counted when they start (Lua script), so at most 5 codes are ever checked per challenge; the 5th wrong one ends it. The
   code check runs under `SELECT … FOR UPDATE` on the admin's `admin_second_factors` row and stores the accepted step in
   `last_used_step`: a code whose step is not later is refused, so one code signs in once, also across parallel
   requests. On a device that is not trusted, a correct code without `trust_device` is 403 `UNTRUSTED_DEVICE` (the code is
   not used up); with it the device is enrolled (`admin_devices`, only the SHA-256 of the 32-byte token, valid
   `auth.admin_trusted_device_days`). At most 5 live devices: enrolling a sixth revokes the oldest live one (CI-O-017 (2)).
   Wrong codes also count against the admin across challenges: the login lock with the subject `admin:2fa:user:<id>`
   (same parameters), so after `auth.login_fail_limit` wrong codes from one address, or `auth.login_fail_account_limit`
   from all, step 2 answers 429 `LOGIN_LOCKED` and checks no code until the lock ends; a fresh challenge buys nothing.
   `adminLogin` and `adminVerify2fa` are also limited per client address (`auth.ip_per_minute` each, as login and
   register; 429 `RATE_LIMITED`). `adminRefresh` is not: its credential is a random token used once (CI-O-013).
   A sign-in writes `audit_logs` (`action = adminVerify2fa`, `target_type = user`); an enrolment one more
   (`target_type = admin_device`). Failures are logged at INFO, never audited. Neither line holds a code, a token or a
   secret.

## Tokens

- Access token: `aud=admin`, `kind=human`, `auth.access_ttl_minutes` (at most 15 minutes), checked by `auth.JWT{Audience:
  "admin"}` in the gates. A user token on an admin route is 403; an admin token on a user route is 401.
- Refresh token: `aud=admin_refresh`, expires `auth.admin_refresh_ttl_hours` (8) after the sign-in. A rotation keeps that
  expiry, so the admin types a code again at least once per shift. Rotation and the 10-second grace are those of
  `refreshToken` (the jti denylist `yt:jwt:revoked:<jti>`; Redis down → 503, fail closed). A refresh re-reads the account
  and the roles: banned → 403 `ACCOUNT_BANNED`, no role left → 403 `FORBIDDEN`; both revoke the token.
- The access token never outlives the refresh token: a refresh a minute before the end of the shift gives a one-minute
  access token (`expires_in` 60).
- The refresh token's audience is `admin_refresh`, not `admin` (CI-A-039): neither token can stand in for the other.
- Logout revokes the access token and the refresh token it finds; the trusted device stays trusted. Its gate is
  `AdminOp` over the admin verifier without the per-user limit, so an admin whose bucket is full can still log out.
- Two modes (`X-YT-Client`): `web` = cookies `yt_admin_rt` and `yt_admin_device` (HttpOnly, Secure, SameSite=Strict,
  Path=/admin/api/v1/auth) and `""` in the body; absent = body mode. Any other value is 400.

## The TOTP secret

20 random bytes, sealed with AES-256-GCM (`Sealer`): version byte 1, 12-byte nonce, ciphertext and tag = 49 bytes; the
admin's id is the additional data. The key is `YT_ADMIN_TOTP_KEY` (base64 of 32 bytes; `config.AdminTOTPKeyBytes`; empty
in dev or ci = the public development key with a WARN; serve refuses to start without it elsewhere). Changing the key
makes every secret unreadable: run `api admin-create` again per admin (it replaces the secret of an account that is no
longer an admin; for a current admin, revoke its roles first).

## AdminMe

`roles` from `admin_roles`; `permissions` = every operationId the roles may call (`auth.PermittedOperations`, the same table
as the gate); `menus` = the console sections whose list operation is permitted: `tickets`, `claims`, `bounties`,
`arbitrations`, `users`, `approvals`, `ledger`, `config`, `ai`, `audit` (the table `menus` in `service.go`). Hiding in the
console is cosmetic; the gate decides.

## Tests

`make test-fr FR=NFR-SEC` runs them; integration tests need `YT_TEST_PG_DSN` and `YT_TEST_REDIS_ADDR`.
`totp_test.go` (RFC 6238 vectors, the window, reuse, the sealer), `adminauth_integration_test.go` (both modes, refusals,
lock, challenge end, one code one sign-in with 12 parallel requests on a pool of 2, device limit and expiry, refresh
rotation, grace, expiry and refusals, logout, the gate of adminMe and adminLogout, admin-create), and in cmd/api
`adminauth_integration_test.go` (the wired API with the real hasher, lock and users table) and the route walk.
