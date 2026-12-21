# web/ — website and admin console (owner: agent C)

React 18 · TypeScript · Vite · Ant Design 5 · react-router · TanStack Query · `openapi-fetch` client generated from
`api/openapi.yaml` · Vitest + Testing Library · Playwright.

| Path                           | What                                                                                                           |
| ------------------------------ | -------------------------------------------------------------------------------------------------------------- |
| `src/routes.tsx`               | every page with its stable route name (website + `/admin/*`); `access: 'user'` pages are behind the guest gate |
| `src/pages/`                   | one component per route (`LoginPage`, `RegisterPage` built; others are placeholders until their PR)            |
| `src/components/AppLayout.tsx` | site shell: top navigation, personal entry (「访客 xxxxxx」 for a guest, nickname menu with logout for a user) |
| `src/api/schema.d.ts`          | **generated** by `npm run gen:api` (`make gen`); do not edit                                                   |
| `src/api/client.ts`            | `api` (typed client with the session's fetch), `session`, `makeClient`, error-body guard                       |
| `src/api/errors.ts`            | `toUiError`: error body → message, field errors (`VALIDATION_FAILED`, `EMAIL_TAKEN`…), `Retry-After`           |
| `src/auth/session.ts`          | tokens and refresh (see below)                                                                                 |
| `src/auth/LoginPrompt.tsx`     | login prompt 「完整功能请登录」 (modal + page gate), records `login_prompted`                                  |
| `src/auth/useSession.ts`       | `useSession()`, `useLoginPrompt()`, `useRequireLogin()` for write buttons                                      |
| `src/auth/RequireLogin.tsx`    | route guard for login-only pages                                                                               |
| `src/lib/anonId.ts`            | guest id (UUID v4 in localStorage, memory fallback, reset); telemetry only, never auth                         |
| `src/lib/telemetry.ts`         | `track()` → `POST /api/v1/events`, fire and forget; `anon_id` only while a guest                               |
| `src/theme.ts`                 | Ant Design theme shared with the extension                                                                     |
| `src/test/`                    | test setup, `mockFetch` (API mocked at the fetch boundary), `renderApp`                                        |
| `e2e/`                         | Playwright tests (`npx playwright install chromium` once, then `npm run e2e`)                                  |

## Session (FR-AC-1, conventions §7)

- Access token (15 min) in memory only; refresh token (7 days, rotating) in `localStorage` `yt.refresh_token`
  (trade-off: CI-C-001). On load a stored refresh token restores the user; without one the visitor is a guest and no
  request is sent.
- `session.fetch` adds `Authorization`, refreshes 30 s before expiry, and on 401 `UNAUTHENTICATED` refreshes once and
  retries once. Refresh is single-flight (plus Web Locks across tabs); a refused refresh signs the user out, a
  network error keeps the token. 401 `LOGIN_REQUIRED` opens the login prompt. 403 `ACCOUNT_BANNED` on refresh signs
  out with 「账号已被封禁」.
- Other tabs (`storage` event): a logout signs them out; a guest tab follows a sign-in with one refresh; a
  signed-in tab refreshes only when `yt.session_user` (the user id stored next to the token) changes, i.e. an
  account switch. A plain token rotation by another tab triggers nothing, so two tabs never refresh each other in a
  loop.
- Login, register and refresh never carry a bearer token. `?redirect=` accepts same-site paths only.

## Guest gate (FR-AC-8)

A guest reads `/`, `/search`, `/claims/:id`, `/bounties`, `/users/:id`. Every other site page shows the login prompt
instead of its content and sends nothing but `login_prompted`. Write buttons in later PRs use
`useRequireLogin()(trigger, action)`. The personal entry shows 「访客」 and the first 6 characters of `anon_id`, never
points, reputation or a red dot.

```bash
npm ci
npm run lint && npm run typecheck && npm test && npm run build
make mock   # Prism on :4010; `npm run dev` proxies /api and /admin/api to it
VITE_PROXY_TARGET=http://localhost:8080 npm run dev   # proxy to another backend instead (or set it in web/.env.local)
```

Tests are named by feature: `describe('FR-AC-1 …')`, `describe('FR-AC-8 …')`; error cases carry the E-number in the
test name.

The production image (`Dockerfile`, built from the repository root) serves `dist/` with a static Nginx; the edge
Nginx in `infra/nginx` proxies `/` to it.
