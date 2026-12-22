# web/ — website and admin console (owner: agent C)

React 18 · TypeScript · Vite · Ant Design 5 · react-router · TanStack Query · `openapi-fetch` client generated from
`api/openapi.yaml` · Vitest + Testing Library · Playwright.

| Path                                              | What                                                                                                                                   |
| ------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------- |
| `src/routes.tsx`                                  | every page with its stable route name (website + `/admin/*`); `access: 'user'` pages are behind the guest gate                         |
| `src/pages/`                                      | one component per route (built: login, register, hot list, search, claim page, create claim; the rest are placeholders until their PR) |
| `src/api/query.ts`                                | `unwrap()` for query functions (throws `UiError`), `newIdempotencyKey()`                                                               |
| `src/lib/urlInput.ts`                             | URL query box check (「请输入完整网址」), `domain_hash`, `safeHref` (only http(s) becomes a link)                                      |
| `src/lib/claimLabels.ts`, `src/lib/claimRules.ts` | domain and verdict labels; paging, credibility percentages, create-claim field rules                                                   |
| `src/components/ClaimCard.tsx`                    | one claim in a list: evidence and comment counts, never vote numbers                                                                   |
| `src/components/AppLayout.tsx`                    | site shell: top navigation, personal entry (「访客 xxxxxx」 for a guest, nickname menu with logout for a user)                         |
| `src/api/schema.d.ts`                             | **generated** by `npm run gen:api` (`make gen`); do not edit                                                                           |
| `src/api/client.ts`                               | `api` (typed client with the session's fetch), `session`, `makeClient`, error-body guard                                               |
| `src/api/errors.ts`                               | `toUiError`: error body → message, field errors (`VALIDATION_FAILED`, `EMAIL_TAKEN`…), `Retry-After`                                   |
| `src/auth/session.ts`                             | tokens and refresh (see below)                                                                                                         |
| `src/auth/LoginPrompt.tsx`                        | login prompt 「完整功能请登录」 (modal + page gate), records `login_prompted`                                                          |
| `src/auth/useSession.ts`                          | `useSession()`, `useLoginPrompt()`, `useRequireLogin()` for write buttons                                                              |
| `src/auth/RequireLogin.tsx`                       | route guard for login-only pages                                                                                                       |
| `src/lib/anonId.ts`                               | guest id (UUID v4 in localStorage, memory fallback, reset); telemetry only, never auth                                                 |
| `src/lib/telemetry.ts`                            | `track()` → `POST /api/v1/events`, fire and forget; `anon_id` only while a guest                                                       |
| `src/theme.ts`                                    | Ant Design theme shared with the extension                                                                                             |
| `src/test/`                                       | test setup, `mockFetch` (API mocked at the fetch boundary), `renderApp`                                                                |
| `e2e/`                                            | Playwright tests (`npx playwright install chromium` once, then `npm run e2e`)                                                          |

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

## Claims (FR-CL-1, FR-CL-2, FR-CL-3)

- `/` hot list (`getHotClaims`): the server's order, 20 per page, at most 5 pages (`?page=`); refetched every minute.
  Empty → 「暂时没有热点」 and 「发起核实」.
- `/search`: keyword box (`searchClaims`, `?q=`, trimmed, 1 to 100 characters; an empty keyword sends nothing;
  records `search_submitted` with length and count only) and URL box (`lookupClaims` with `url` and `domain_hash`,
  `?url=`; must start with http or https, else 「请输入完整网址」). Results: exact, related (candidates with their
  similarity), none (「暂无说法」), unverifiable (「暂不核实」, no create entry). No result → 「发起核实」 on the right.
- `/claims/new` (login only, trigger `create_claim`): title, domain, optional URL. Before the first submit of a title
  the page searches for similar claims (E30) and lists them; the user can go there or submit anyway. One
  `Idempotency-Key` per content; a retry of the same content reuses it.
- `/claims/:id`: the claim, then the two bars only when the server sends `stats` (after a credibility vote, or for
  the creator). Credibility bar = 可信 / 不可信 split; like bar = like count only (no base for a percentage:
  CI-C-002). Before that: vote buttons and no number anywhere (casting votes comes in web PR 3; a guest gets the
  login prompt). Evidence and comments are separate lists with separate counts and 「加载更多」. All text is plain
  text; an evidence source or material is a link only when it is http(s), opened with `rel="noopener noreferrer"`.
  404 (missing, or folded and not yours) → 「说法不存在」; the author of a folded claim sees a notice.
- Lists never show vote numbers (spec 13.2: no statistics before voting).

## Guest gate (FR-AC-8)

A guest reads `/`, `/search`, `/claims/:id`, `/bounties`, `/users/:id` (`/claims/new` is login only). Every other site page shows the login prompt
instead of its content and sends nothing but `login_prompted`. Write buttons in later PRs use
`useRequireLogin()(trigger, action)`. The personal entry shows 「访客」 and the first 6 characters of `anon_id`, never
points, reputation or a red dot.

```bash
npm ci
npm run lint && npm run typecheck && npm test && npm run build
make mock   # Prism on :4010; `npm run dev` proxies /api and /admin/api to it
VITE_PROXY_TARGET=http://localhost:8080 npm run dev   # proxy to another backend instead (or set it in web/.env.local)
```

Tests are named by feature: `describe('FR-AC-1 …')`, `describe('FR-CL-2 …')`; error cases carry the E-number in the
test name.

The production image (`Dockerfile`, built from the repository root) serves `dist/` with a static Nginx; the edge
Nginx in `infra/nginx` proxies `/` to it.
