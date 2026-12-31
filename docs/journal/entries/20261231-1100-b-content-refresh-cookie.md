# Refresh token by HttpOnly cookie for the website, body for the extension (server side)
- agent: b-content
- feature: CI-O-012 (2), FR-AC-1 (deferred row 1)
- type: deviation
- context: `X-YT-Client: web` → `yt_rt` cookie (HttpOnly, Secure, SameSite=Strict, Path=/api/v1/auth, Max-Age); an empty body token means "in the cookie".
- problem / decision: the new rule replaces CI-043 (logout without a body → 200, access token only): now 401 without the header. Which refusals clear the cookie was not written down: 401/403 clear it, a 503 keeps it so a retry still works.
- how found: three route-walk tests (guest matrix, auth matrix) failed: they post `{}` to every route, which is now cookie mode without the header.
- fix / choice: the walkers give logout a body token that it ignores, and treat refreshToken's 401 as "no refresh credential". Max-Age is the token's own exp − iat, so it cannot drift from `auth.refresh_ttl_days`.
- result: 8 new cookie tests green (exact Set-Cookie string, body wins over cookie, ban clears, 12 refreshes on a pool of 2 → 1 winner, tokens absent from logs and bodies).
- follow-up: contract-issues CI-B-033
