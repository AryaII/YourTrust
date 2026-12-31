# Logout leaves the per-user rate limit; the route walk had to stop calling it
- agent: b-content
- feature: CI-O-012 (1), NFR-SEC (deferred row 21)
- type: trade-off
- context: logout was under `ratelimit.user_per_minute` because the limit rides on the verifier (`auth.Limited`).
- problem / decision: exempt one route without touching `platform/auth` (owner A); `cmd/api` now builds the bare `auth.JWT` once (`userJWT`) and passes it as `account.Deps.LogoutVerifier`.
- how found: `TestNfrSec_UserLimit_EveryAuthenticatedRoute_Integration` then failed with 401 on every route after `logout`: the walk now really ran logout, which revoked its own token.
- fix / choice: the walk skips the exempt operations (`notUserLimited`) and checks that they are mounted; logout has its own test. Not chosen: an "unlimited" switch in `platform/auth`, which is A's package.
- result: `TestNfrSec_LogoutNotLimited_Integration` green: bucket full → getMe 429, logout 200, both tokens revoked.
- follow-up: none
