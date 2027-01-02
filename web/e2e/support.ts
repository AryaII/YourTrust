import {
  expect,
  test,
  type APIRequestContext,
  type Browser,
  type BrowserContext,
  type Page,
  type Request,
} from '@playwright/test';

/**
 * Shared helpers of the browser tests that run against the whole system (`make up`, `E2E_BASE_URL` pointing at
 * Nginx; CI-O-011 (4)). Every run makes its own users and data; nothing depends on another spec, and only the
 * arbitration spec uses seed data (the arbitrators of `make seed-reviewers`, read by `seedFile.ts`).
 * Only public pages and public API routes are used: no `/internal/`, no database, no Redis.
 */

/** The address of the whole system. Without it these specs are skipped, so `npm run e2e` behaves as before. */
export const BACKEND = process.env.E2E_BASE_URL;

/** Call first inside `test.describe`: skips the group when no backend is configured. */
export function needsBackend(): void {
  test.skip(!BACKEND, 'needs the whole system: run `make up` and set E2E_BASE_URL to the Nginx address');
}

const LETTERS = 'abcdefghijklmnopqrstuvwxyz';

/**
 * A token unique to the run: six letters from the time in seconds, then five random letters. Letters only, so the
 * search tokenizer (IK) keeps it as one word and nicknames stay within their character rules.
 */
export function runToken(): string {
  let t = Math.floor(Date.now() / 1000);
  let time = '';
  for (let i = 0; i < 6; i++) {
    time = LETTERS.charAt(t % 26) + time;
    t = Math.floor(t / 26);
  }
  let random = '';
  for (let i = 0; i < 5; i++) random += LETTERS.charAt(Math.floor(Math.random() * 26));
  return time + random;
}

/**
 * What a busy Ant Design button adds in front of its label: with `loading` it shows a spinner icon
 * (`<span role="img" aria-label="loading">`), and the icon's label becomes part of the button's accessible name
 * (「loading 喜 欢」). An exact name then cannot find the button while it is busy, so a check right after a click
 * failed for as long as the click's requests ran (host run of 2027-01-01 23:44, `claim.spec.ts:49`; `busy.test.ts`).
 */
export const BUSY_PREFIX = '(?:loading\\s*)?';

/**
 * The accessible name of an Ant Design button, busy or not. Ant Design shows a two-character Chinese label with a
 * space (「确 定」, 「接 单」), so the match allows whitespace between the characters and anchors both ends; a busy
 * button's spinner label in front is allowed too (`BUSY_PREFIX`). A busy button ignores clicks (Ant Design returns
 * early while `loading`), so a click on one does nothing; wait for what the click should lead to, not for the name.
 */
export function buttonName(label: string): RegExp {
  const chars = Array.from(label).map((c) => c.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'));
  return new RegExp(`^${BUSY_PREFIX}${chars.join('\\s*')}$`);
}

/** A claim page address: `/claims/` and a ULID. */
export const CLAIM_URL = /\/claims\/[0-9A-HJKMNP-TV-Z]{26}$/;
/** A bounty page address. */
export const BOUNTY_URL = /\/bounties\/[0-9A-HJKMNP-TV-Z]{26}$/;

export interface Identity {
  nickname: string;
  email: string;
  password: string;
}

/** A new identity; `role` (at most 8 letters) makes the nickname readable in a trace. Nickname ≤ 20 characters. */
export function newIdentity(role: string): Identity {
  const t = runToken();
  return {
    nickname: `${role.slice(0, 8)}_${t}`,
    email: `${role.slice(0, 8)}.${t}@example.com`,
    // Made at run time (letters and digits, as the password rule asks); never a fixed secret.
    password: `Pw${t}${Math.floor(Math.random() * 9000 + 1000)}`,
  };
}

export interface TestUser extends Identity {
  id: string;
}

/**
 * Login and register share one Nginx zone, `yt_login`: 10 requests a minute per address, burst 5; refresh is under
 * the guest limit (`infra/nginx/nginx.conf`, CI-O-013). All test users of a run come from one address, and every
 * load of a signed-in page calls refresh, so a run can meet a limit. The helpers below wait and try again instead of
 * failing.
 */
const RATE_LIMIT_RETRIES = 4;
/** A little more than one request's worth of the zone (10 a minute = one every 6 s). */
const RATE_LIMIT_BACKOFF_MS = 7_000;

/**
 * A back-off before the next request to a rate-limited route. Not a wait for the page: every page condition is
 * waited for with `expect`.
 */
function backOff(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

/** `Retry-After` in milliseconds, when the answer has it in seconds. */
function retryAfterMs(value: string | undefined): number | null {
  if (value === undefined || !/^\d+$/.test(value.trim())) return null;
  return Number(value.trim()) * 1000;
}

/**
 * One POST to `/api/v1/auth/register` or `/api/v1/auth/login` as the website sends it (`X-YT-Client: web`,
 * CI-O-012 (2)), through `page.request`, which shares its cookies with the page's browser context: the refresh-token
 * cookie `yt_rt` lands in the browser that will use it. On 429 it waits (`Retry-After`, else 7 s) and tries again, at
 * most 4 times; then it fails with the last answer. Returns the user id; nothing else of the answer (tokens) is kept
 * or printed. `who` names the user in an error: a nickname or an e-mail, never a password.
 */
async function authByApi(
  page: Page,
  route: 'register' | 'login',
  data: Record<string, string>,
  who: string,
): Promise<string> {
  const request: APIRequestContext = page.request;
  const ok = route === 'register' ? 201 : 200;
  for (let attempt = 0; ; attempt++) {
    const res = await request.post(`/api/v1/auth/${route}`, { headers: { 'X-YT-Client': 'web' }, data });
    if (res.status() === ok) {
      const body = (await res.json()) as { refresh_token: string; user: { id: string } };
      if (body.refresh_token !== '') {
        // Says which mode, never the token.
        throw new Error(
          `${route} answered with a refresh token in the body: the server is not in cookie mode`,
        );
      }
      const cookies = await page.context().cookies();
      if (!cookies.some((c) => c.name === 'yt_rt')) {
        throw new Error(
          `${route} set no yt_rt cookie in the browser context (Secure cookie over plain http?)`,
        );
      }
      return body.user.id;
    }
    if (res.status() !== 429 || attempt === RATE_LIMIT_RETRIES) {
      // The error body only: a success body holds tokens and is never printed.
      throw new Error(`${route} ${who} answered ${res.status()}: ${await res.text()}`);
    }
    await backOff(retryAfterMs(res.headers()['retry-after']) ?? RATE_LIMIT_BACKOFF_MS);
  }
}

/**
 * Registers through the public API (`register`), to save the form steps in every spec but the account spec.
 *
 * It registers as the website does, through `page.request` (`authByApi`), so the cookie lands in the browser that
 * will use it: register each user from the page (and context) it signs in with; a user registered in one context
 * cannot sign in from another. Nothing of the answer but the user id is kept.
 *
 * One run of all specs registers 14 users (13 here, 1 through the account spec's form) and logs 2 seeded arbitrators
 * in (arbitration spec), against the server's 10 a minute (`auth.ip_per_minute`) and the Nginx zone above. Nginx's
 * own 429 always says `Retry-After: 60` (`@yt_rate_limited`), so against the zone one retry costs a minute; the test
 * timeouts in `playwright.config.ts` leave room for that.
 */
export async function registerByApi(page: Page, role: string): Promise<TestUser> {
  const id = newIdentity(role);
  const userId = await authByApi(
    page,
    'register',
    { nickname: id.nickname, email: id.email, password: id.password, channel: 'web' },
    id.nickname,
  );
  return { ...id, id: userId };
}

/**
 * Logs an existing user in through the public API (`login`, as the website does), so the cookie lands in this page's
 * browser context; `signIn(page, user)` then restores the session in the page. Used for the seeded arbitrators.
 */
export async function loginByApi(page: Page, user: TestUser): Promise<void> {
  const id = await authByApi(page, 'login', { account: user.email, password: user.password }, user.email);
  if (id !== user.id)
    throw new Error(`login ${user.email} answered for a different user id than the seed file`);
}

const REFRESH_PATH = '/api/v1/auth/refresh';
/** Per page: the refresh requests the page has sent and not yet finished, and what became of each refresh. */
interface RefreshWatch {
  inFlight: Set<object>;
  /** In order: `page 200` (a main document answered), refresh statuses, `aborted(<error>)` for one cut off. */
  log: string[];
}
const refreshWatches = new WeakMap<Page, RefreshWatch>();

const firstLine = (e: unknown): string => (e instanceof Error ? (e.message.split('\n')[0] ?? '') : String(e));

/**
 * Watches the page's refresh requests with events only (once per page; `signIn` and `reloadSignedIn` call it); it
 * never routes. Any `page.route` (with a URL filter too) turns request interception on for every request of the page,
 * and with it Chromium's HTTP cache off (playwright-core 1.49 `crNetworkManager.js`, `Network.setCacheDisabled`):
 * every reload then downloaded the site's 30 script chunks again, against the per-address Nginx zone `yt_ip`, and a
 * 429 on a chunk left part of the page unrendered (host run of 2027-01-01 14:10). A user's browser keeps the chunks
 * (`Cache-Control: immutable`), so the tests must too.
 */
function refreshWatch(page: Page): RefreshWatch {
  const known = refreshWatches.get(page);
  if (known) return known;
  // Every page that signs in or reloads signed in also records its failed requests (`describePage`).
  watchPage(page);
  const watch: RefreshWatch = { inFlight: new Set(), log: [] };
  refreshWatches.set(page, watch);
  const isRefresh = (url: string) => new URL(url).pathname === REFRESH_PATH;
  page.on('request', (req) => {
    if (isRefresh(req.url())) watch.inFlight.add(req);
  });
  page.on('requestfinished', (req) => watch.inFlight.delete(req));
  // A crashed or closed page sends no more events: a refresh still open would block every later load for 30 s.
  page.on('crash', () => watch.inFlight.clear());
  page.on('close', () => watch.inFlight.clear());
  page.on('requestfailed', (req) => {
    if (watch.inFlight.delete(req)) watch.log.push(`aborted(${req.failure()?.errorText ?? 'unknown'})`);
  });
  page.on('response', (res) => {
    if (isRefresh(res.url())) watch.log.push(String(res.status()));
    // The main document of each load, so the log shows which refresh belongs to which load (`page 502` while the
    // services restart).
    else if (res.request().isNavigationRequest() && res.frame() === page.mainFrame())
      watch.log.push(`page ${res.status()}`);
  });
  return watch;
}

/**
 * Loads the page again, or opens `path`, after the refreshes the page has sent have finished. The refresh token
 * rotates: the server spends the cookie when it answers, and the browser keeps the new cookie only if the answer
 * arrives. A load that cuts a refresh off used to leave a spent cookie and sign the user out (likely the host run of
 * 2026-12-31). Since CI-O-014 (#285) the server accepts the spent token again for 10 s after its first use, so the
 * next load's refresh, which comes well within that, gets a new pair. Waiting for the known refreshes first keeps
 * the grace time for the rare refresh that starts between this wait and the load (the `request` event comes a moment
 * after the browser sent it). The grace time counts from the token's first use and does not move (server
 * `inGrace`). Not covered: a refresh cut off this way whose next refresh does not reach the account service in time,
 * because it got 429 from Nginx, 502 during a restart or 503, and the 7-s back-off of `reloadSignedIn` plus the next
 * load then passes the 10 s (or a load hangs that long). With several API instances, clock skew between them
 * shortens the 10 s. The log then shows `aborted(…)`, a 429 or 5xx, then 401.
 */
async function loadAfterRefreshes(page: Page, path: string | undefined): Promise<void> {
  const watch = refreshWatch(page);
  try {
    await expect
      .poll(() => watch.inFlight.size, {
        message: 'a refresh of this page is still in flight',
        timeout: 30_000,
      })
      .toBe(0);
  } catch (e) {
    throw new Error(`${firstLine(e)}; ${await describePage(page)}`);
  }
  if (path === undefined) await page.reload();
  else await page.goto(path);
}

/**
 * Loads the page again (or opens `path`) as the signed-in user. The load restores the session through refresh (the
 * cookie); when refresh meets the rate limit or a 5xx the site keeps `yt.session_user` and shows the guest header
 * (`src/auth/session.ts`), so this waits 7 s and loads again, at most 4 times, until the header shows the user. Use
 * it for every reload of a signed-in page instead of a bare `page.reload()`: it waits for the page's refreshes first
 * (see `loadAfterRefreshes`). On failure the message says what the page showed (`describePage`), with what became of
 * every refresh of these loads (status, cut off).
 */
export async function reloadSignedIn(page: Page, path?: string): Promise<void> {
  const user = page.getByTestId('user-entry');
  const settled = user.or(page.getByTestId('guest-entry'));
  const from = refreshWatch(page).log.length;
  const loads = RATE_LIMIT_RETRIES + 1;
  for (let load = 1; load <= loads; load++) {
    await loadAfterRefreshes(page, path);
    try {
      await expect(settled).toBeVisible();
    } catch (e) {
      const first = firstLine(e);
      throw new Error(
        `neither user-entry nor guest-entry after load ${load} of ${loads} (${first}); ` +
          (await describePage(page, from)),
      );
    }
    if (await user.isVisible()) return;
    if (load === loads) break;
    await backOff(RATE_LIMIT_BACKOFF_MS);
    // A guest that still holds the marker tries refresh again on its next API request; if that one got through,
    // the page is signed in already, and another load would only spend one more refresh.
    if (await user.isVisible()) return;
  }
  await expect(
    user,
    `still the guest header after ${loads} loads; ${await describePage(page, from)}`,
  ).toBeVisible();
}

/** A ULID (Crockford base32, 26 characters). */
const ULID = /^[0-9A-HJKMNP-TV-Z]{26}$/;

/**
 * A path without its ids and without its query: `/api/v1/bounties/01J…/ratings` → `/api/v1/bounties/:id/ratings`.
 * The query is dropped whole (a keyword, a URL being looked up); ids are replaced so lines compare across runs. A URL
 * of another origin than the site (`E2E_BASE_URL`) keeps its origin in front, so it is not read as the site's path.
 */
export function pathShape(url: string): string {
  let u: URL;
  try {
    u = new URL(url);
  } catch {
    return '(not a URL)';
  }
  const path = u.pathname
    .split('/')
    .map((seg) => (ULID.test(seg) ? ':id' : /^\d+$/.test(seg) ? ':n' : seg))
    .join('/');
  return siteOrigin() === null || u.origin === siteOrigin() || u.origin === 'null'
    ? path
    : `${u.origin}${path}`;
}

/** The site's origin from `E2E_BASE_URL`, or null when it is not set (the unit tests). */
function siteOrigin(): string | null {
  try {
    return BACKEND ? new URL(BACKEND).origin : null;
  } catch {
    return null;
  }
}

/**
 * The requests of a page that failed, in order: `GET /api/v1/claims/:id 503 SERVICE_UNAVAILABLE`,
 * `GET /assets/index-Cn8NAG3-.js 429 (script)`, `GET /assets/… failed(net::ERR_CONNECTION_RESET) (script)`.
 */
const failedRequests = new WeakMap<Page, FailedRequest[]>();
/** One failed request; `code` is filled in when the error body of an API answer has been read. */
interface FailedRequest {
  line: string;
  code?: string;
}
/**
 * The requests of a page that have not ended yet (no `requestfinished` or `requestfailed`), with when they started
 * and, once the answer's head has come, its status: a button that stays busy is waiting for one of these (host run
 * of 2027-01-01 23:44). Keyed by the request object itself, so two calls to the same path are two entries.
 */
const openRequests = new WeakMap<Page, Map<Request, OpenRequest>>();
interface OpenRequest {
  method: string;
  path: string;
  type: string;
  since: number;
  status?: number;
}
/** At most this many failures are kept per page, and at most `FAILURES_SHOWN` of them are printed. */
const FAILURES_KEPT = 50;
const FAILURES_SHOWN = 12;
/** At most this many open requests are printed, the longest-running first. */
const OPEN_SHOWN = 12;
const API_PATH = /^\/(admin\/)?api\//;

/**
 * Starts recording the page's failed requests: every answer with status >= 400 and every request that failed without
 * one (`requestfailed`). API calls (`/api/`, `/admin/api/`) and everything else the page loads: a script chunk or a
 * style that answered 429 leaves part of the page unrendered (host run of 2027-01-01 14:10); those lines end with the
 * resource type. Only the method, the path shape (no ids, no query), the status, the type and the error `code` of an
 * API body are kept: never a header, a cookie, a token or a request body. It also keeps the requests still open
 * (method, path shape, resource type, start time, status once the head has come) for `describePage`. `signIn` and
 * `reloadSignedIn` call it; call
 * it yourself on a guest page whose failures should be listed. Once per page; later calls do nothing.
 */
export function watchPage(page: Page): void {
  if (failedRequests.has(page)) return;
  const list: FailedRequest[] = [];
  failedRequests.set(page, list);
  const isApi = (url: string) => {
    try {
      return API_PATH.test(new URL(url).pathname);
    } catch {
      return false;
    }
  };
  const kind = (type: string, url: string) => (isApi(url) ? '' : ` (${type})`);
  // `data:` and `blob:` come from the page itself, never from the network.
  const local = (url: string) => /^(data|blob):/.test(url);
  const push = (line: string): FailedRequest => {
    const entry: FailedRequest = { line };
    list.push(entry);
    if (list.length > FAILURES_KEPT) list.shift();
    return entry;
  };
  page.on('response', (res) => {
    if (res.status() < 400 || local(res.url())) return;
    const req = res.request();
    const entry = push(
      `${req.method()} ${pathShape(res.url())} ${res.status()}${kind(req.resourceType(), res.url())}`,
    );
    if (!isApi(res.url())) return;
    // The error body is `{code, message, request_id}` (conventions, errors); only the code is added, to this entry.
    // Best effort: the body may be gone once the page navigates.
    res
      .json()
      .then((body: unknown) => {
        const code = (body as { code?: unknown } | null)?.code;
        if (typeof code === 'string' && /^[A-Z_]{1,64}$/.test(code)) entry.code = code;
      })
      .catch(() => undefined);
  });
  const open = new Map<Request, OpenRequest>();
  openRequests.set(page, open);
  page.on('request', (req) => {
    if (local(req.url())) return;
    open.set(req, {
      method: req.method(),
      path: pathShape(req.url()),
      type: req.resourceType(),
      since: Date.now(),
    });
  });
  page.on('response', (res) => {
    const entry = open.get(res.request());
    if (entry) entry.status = res.status();
  });
  page.on('requestfinished', (req) => open.delete(req));
  // A crashed or closed page sends no more events.
  page.on('crash', () => open.clear());
  page.on('close', () => open.clear());
  page.on('requestfailed', (req) => {
    open.delete(req);
    if (local(req.url())) return;
    const error = req.failure()?.errorText ?? 'unknown';
    // A load cancels the old document's requests that are still open (`net::ERR_ABORTED`): for a script, a style or
    // an image that is the load, not a failure. An API call cut off is kept (a refresh cut off matters).
    if (!isApi(req.url()) && /ERR_ABORTED/.test(error)) return;
    push(`${req.method()} ${pathShape(req.url())} failed(${error})${kind(req.resourceType(), req.url())}`);
  });
}

/** Resolves like `p`, or rejects after 2 s: a probe of a page that hangs must not hang the failure message. */
function within2s<T>(p: Promise<T>): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const late = new Promise<never>((_, reject) => {
    timer = setTimeout(() => reject(new Error('no answer in 2 s')), 2_000);
  });
  return Promise.race([p, late]).finally(() => clearTimeout(timer));
}

/**
 * What the page showed, for a failure message: the page address (path shape, no query), the header (the signed-in
 * user's entry, the guest entry, or neither), whether the error box `query-error` is visible and its text, the
 * page's failed requests, API calls and script chunks alike (`watchPage`), the requests still open with how long
 * they have run and whether their answer's head has come (`watchPage`; what a busy button waits for), the refresh log (since `logFrom`, else its
 * last 20 entries: main document statuses, refresh statuses, `aborted(…)`) and the refreshes in flight, the
 * session marker, the `yt_rt` cookie (present or missing, never its value), whether the app shell rendered, the title
 * and the origin. Never throws: a probe that fails says so. Reads no token, cookie value or password.
 *
 * Two probes, run at once and each cut off after 2 s (so a hung page costs 2 s, not the test's remaining time): one
 * `evaluate` reads everything in the page, the other asks the context whether the cookie is there.
 */
export async function describePage(page: Page, logFrom?: number): Promise<string> {
  const parts: string[] = [`url ${pathShape(page.url())}`];
  const [inPage, cookies] = await Promise.allSettled([
    within2s(
      page.evaluate(() => {
        const visible = (el: Element | null) =>
          el !== null &&
          (typeof el.checkVisibility === 'function' ? el.checkVisibility() : el.getClientRects().length > 0);
        const byId = (id: string) => Array.from(document.querySelectorAll(`[data-testid="${id}"]`));
        return {
          user: byId('user-entry').some(visible),
          guest: byId('guest-entry').some(visible),
          errors: byId('query-error')
            .filter(visible)
            .slice(0, 3)
            .map((el) => (el as HTMLElement).innerText.trim()),
          marker: localStorage.getItem('yt.session_user') !== null,
          shell: (document.getElementById('root')?.childElementCount ?? 0) > 0,
          origin: location.origin,
          title: document.title,
        };
      }),
    ),
    within2s(page.context().cookies()),
  ]);
  if (inPage.status === 'fulfilled') {
    const p = inPage.value;
    parts.push(
      p.user ? 'header: user' : p.guest ? 'header: guest' : 'header: neither user nor guest',
      p.errors.length ? `query-error visible: ${p.errors.map((t) => `"${t}"`).join(', ')}` : 'no query-error',
    );
  } else {
    parts.push(`page not readable (${firstLine(inPage.reason)})`);
  }
  const failed = failedRequests.get(page);
  if (failed === undefined) parts.push('failed requests: not watched');
  else {
    const shown = failed.slice(-FAILURES_SHOWN).map((f) => (f.code ? `${f.line} ${f.code}` : f.line));
    const earlier = failed.length - shown.length;
    parts.push(
      `failed requests: [${shown.join(', ') || 'none'}]` + (earlier > 0 ? ` (and ${earlier} earlier)` : ''),
    );
  }
  const open = openRequests.get(page);
  if (open === undefined) parts.push('requests still open: not watched');
  else {
    const now = Date.now();
    const all = [...open.values()].sort((a, b) => a.since - b.since);
    const shown = all.slice(0, OPEN_SHOWN).map((r) => {
      const secs = ((now - r.since) / 1000).toFixed(1);
      const answered = r.status === undefined ? '' : `, headers received (${r.status}), body not finished`;
      return `${r.method} ${r.path}${API_PATH.test(r.path) ? '' : ` (${r.type})`} for ${secs} s${answered}`;
    });
    const more = all.length - shown.length;
    parts.push(
      `requests still open: [${shown.join(', ') || 'none'}]` + (more > 0 ? ` (and ${more} more)` : ''),
    );
  }
  const watch = refreshWatches.get(page);
  if (watch) {
    const log = logFrom === undefined ? watch.log.slice(-20) : watch.log.slice(logFrom);
    parts.push(
      `loads and refreshes: [${log.join(', ') || 'none'}]; refreshes in flight: ${watch.inFlight.size}`,
    );
  }
  if (cookies.status === 'fulfilled') {
    const has = cookies.value.some((c) => c.name === 'yt_rt');
    parts.push(`yt_rt cookie ${has ? 'present' : 'missing'}`);
  } else {
    parts.push(`yt_rt cookie unknown (${firstLine(cookies.reason)})`);
  }
  if (inPage.status === 'fulfilled') {
    const p = inPage.value;
    parts.push(
      `yt.session_user ${p.marker ? 'present' : 'missing'}`,
      `app shell ${p.shell ? 'rendered' : 'NOT rendered'} (title "${p.title}")`,
      `page origin ${p.origin}`,
    );
  }
  return parts.join('; ');
}

/**
 * Runs `check` (the first assertion after a reload or a write) and, when it fails, fails with its message followed
 * by what the page showed (`describePage`): an element that is not there then says whether the page showed the
 * error box instead, and which API request failed. `await expectOnPage(page, () => expect(x).toHaveText('…'))`.
 */
export async function expectOnPage(page: Page, check: () => Promise<unknown>): Promise<void> {
  try {
    await check();
  } catch (e) {
    const add = `\n\nWhat the page showed: ${await describePage(page)}`;
    if (!(e instanceof Error)) throw new Error(`${String(e)}${add}`);
    // The original error, rethrown: Playwright takes the failure's location (the spec line) and the matcher's
    // details from it. The description goes into the message and into the stack's head, before its first frame.
    e.message += add;
    if (e.stack) {
      const at = e.stack.indexOf('\n    at ');
      e.stack = at >= 0 ? `${e.stack.slice(0, at)}${add}${e.stack.slice(at)}` : `${e.stack}${add}`;
    }
    throw e;
  }
}

/**
 * Signs the page in as `user` the way a reload after login does: the refresh token is the `HttpOnly` cookie `yt_rt`
 * that `registerByApi(page, …)` left in this browser context, and the site keeps only the user id `yt.session_user`
 * in local storage (`src/auth/session.ts`, CI-O-012 (2)); a load with that marker restores the session. Ends on
 * `path` (default the home page), signed in: opening another page afterwards would cost one more refresh.
 *
 * The marker is written by an init script, before the site's first script runs, so the first load is the one that
 * refreshes. Writing it into a page already loaded as a guest and then reloading raced: any request of that page
 * could start a refresh, and a reload that cut it off left a spent cookie (likely the host run of 2026-12-31). The
 * script writes the marker once per call and tab (a session-storage flag with a nonce of this call; the flag
 * survives reloads), so a later logout in the same tab stays logged out, and signing the same user in again in that
 * tab writes it again. It runs only on the origin of `baseURL`; if the site answers on another origin (a redirect),
 * the failure message of `reloadSignedIn` shows the page origin.
 */
export async function signIn(page: Page, user: TestUser, path = '/'): Promise<void> {
  const origin = new URL(test.info().project.use.baseURL ?? BACKEND ?? 'http://e2e.invalid').origin;
  const nonce = Math.random().toString(36).slice(2);
  refreshWatch(page);
  await page.addInitScript(
    ({ origin, userId, nonce }) => {
      if (location.origin !== origin) return;
      const flag = `yt.e2e.signed_in.${userId}.${nonce}`;
      if (sessionStorage.getItem(flag) !== null) return;
      sessionStorage.setItem(flag, '1');
      localStorage.setItem('yt.session_user', userId);
    },
    { origin, userId: user.id, nonce },
  );
  await reloadSignedIn(page, path);
  await expectOnPage(page, () => expect(page.getByTestId('user-entry')).toContainText(user.nickname));
}

/** A second browser (its own storage) for a second user, with the same base URL and TLS setting as `page`. */
export async function newBrowserContext(browser: Browser): Promise<BrowserContext> {
  const { baseURL, ignoreHTTPSErrors } = test.info().project.use;
  return browser.newContext({ baseURL, ignoreHTTPSErrors });
}

/** Opens the signed-in user's menu (top right) and picks `item` (我的主页, 钱包, 认证申请, 退出登录 …). */
export async function userMenu(page: Page, item: string): Promise<void> {
  await page.getByTestId('user-entry').hover();
  await page.getByRole('menuitem', { name: item }).click();
}

/** The top navigation (热点, 社区规则, 发起核实, 悬赏广场, 发布悬赏). */
export async function nav(page: Page, item: string): Promise<void> {
  await page.getByRole('banner').getByRole('menuitem', { name: item }).click();
}

/**
 * Gets points the way the pages offer it in dev: 钱包 → 充值 → 确认支付 (the default 100 元 = 1000 积分) → 去支付
 * opens the mock gateway page (YT_ENV dev or ci) → 「支付」 there; the top-up page reads the order every 3 s
 * and shows 充值成功.
 */
export async function topUpThroughPages(page: Page): Promise<void> {
  await test.step('打开钱包，点「充值」', async () => {
    await userMenu(page, '钱包');
    await page
      .getByRole('main')
      .getByRole('button', { name: buttonName('充值') })
      .click();
    await expect(page).toHaveURL(/\/wallet\/topup$/);
  });
  await test.step('用默认金额 100 元点「确认支付」', async () => {
    await expect(page.getByTestId('topup-points')).toHaveText('100 元 = 1000 积分');
    await page.getByRole('button', { name: '确认支付' }).click();
  });
  await test.step('点「去支付」，在打开的模拟支付页点「支付」', async () => {
    const opened = page.context().waitForEvent('page');
    await page.getByRole('link', { name: '去支付' }).click();
    const gateway = await opened;
    await gateway.getByRole('button', { name: '支付' }).click();
    await expect(gateway.getByText('已支付')).toBeVisible();
    await gateway.close();
  });
  await test.step('回到充值页，看到「充值成功」和到账积分', async () => {
    await expectOnPage(page, () => expect(page.getByText('充值成功')).toBeVisible({ timeout: 15_000 }));
    await expect(page.getByText('已到账 1000 积分')).toBeVisible();
  });
}

/**
 * 发起核实 through the page: title, 领域, optional source URL, then the submit button. While the user types, the page
 * looks for similar claims; if it finds some it stops and the button reads 「仍然发起」, so this presses the button
 * again until the claim page opens. A repeated press sends the same content with the same Idempotency-Key, so the
 * claim is created once. Ends on the new claim page; returns its address.
 */
export async function createClaimThroughPage(
  page: Page,
  claim: { title: string; domain?: string; sourceUrl?: string },
): Promise<string> {
  await test.step('点顶部「发起核实」', async () => {
    await nav(page, '发起核实');
    await expect(page.getByRole('heading', { level: 1, name: '发起核实' })).toBeVisible();
  });
  const main = page.getByRole('main');
  await test.step('填写说法标题、选领域、填来源网址', async () => {
    await main.getByLabel('说法标题').fill(claim.title);
    await main
      .getByRole('group', { name: '领域' })
      .getByRole('button', { name: buttonName(claim.domain ?? '其他') })
      .click();
    if (claim.sourceUrl) await main.getByLabel('网址（可选）').fill(claim.sourceUrl);
  });
  await test.step('点「发起」（有相似说法时再点「仍然发起」），打开新说法页', async () => {
    // Busy or not (`BUSY_PREFIX`): while the similar-claims check or `createClaim` runs the button shows a spinner and
    // ignores clicks, so a press then does nothing and the loop waits for the claim page again. On failure the
    // message says what the page showed, with the requests still open (host run of 2027-01-01 23:44).
    const submit = main.getByRole('button', { name: new RegExp(`^${BUSY_PREFIX}(仍然)?发起$`) });
    await expectOnPage(page, () =>
      expect(async () => {
        if (!CLAIM_URL.test(new URL(page.url()).pathname)) await submit.click({ timeout: 2_000 });
        await expect(page).toHaveURL(CLAIM_URL, { timeout: 3_000 });
      }).toPass({ timeout: 20_000 }),
    );
    await expectOnPage(page, () =>
      expect(page.getByRole('heading', { level: 1, name: claim.title })).toBeVisible(),
    );
  });
  return new URL(page.url()).pathname;
}

/** The state heading of the bounty page (待接单, 进行中, AI 初审, 待验收, 验收不通过, 仲裁中, 已完成 …). */
export function bountyStatus(page: Page) {
  return page.getByTestId('bounty-status');
}

/** Presses `label` among the bounty page's actions and then 「确定」 in its confirmation (Ant Design Popconfirm). */
export async function confirmBountyAction(page: Page, label: string): Promise<void> {
  await page
    .getByTestId('bounty-actions')
    .getByRole('button', { name: buttonName(label) })
    .click();
  await page
    .getByRole('tooltip')
    .getByRole('button', { name: buttonName('确定') })
    .click();
}

/**
 * From the claim page of the signed-in poster (who has the points): 「发悬赏」, the form (验收标准, `reward` points,
 * 信誉门槛 0, the default deadline, 真人核实), the privacy box, 「冻结 N 积分并发布」. Ends on the new bounty page
 * (待接单); returns its path.
 */
export async function publishHumanBounty(
  page: Page,
  bounty: { claimTitle: string; criteria: string; reward: number },
): Promise<string> {
  await test.step('在说法页点「发悬赏」', async () => {
    await page.getByRole('button', { name: '发悬赏' }).click();
    await expect(page).toHaveURL(/\/bounties\/new\?claim_id=/);
    await expect(page.getByTestId('publish-claim')).toContainText(bounty.claimTitle);
  });
  await test.step(`填写验收标准、悬赏 ${bounty.reward} 积分、信誉门槛 0，截止时间用默认值，选真人核实`, async () => {
    await page.getByLabel('验收标准').fill(bounty.criteria);
    await expect(
      page.getByRole('radiogroup', { name: '谁来核实' }).getByRole('radio', { name: /真人核实/ }),
    ).toBeChecked();
    await page.getByLabel('悬赏积分').fill(String(bounty.reward));
    await page.getByLabel('接单信誉门槛').fill('0');
    await expect(page.getByTestId('available-points')).toHaveText('可用积分 1000');
  });
  await test.step('勾选「不涉及人肉搜索或他人隐私」，点「冻结 N 积分并发布」', async () => {
    await page.getByRole('checkbox', { name: /不涉及人肉搜索或他人隐私/ }).check();
    await page.getByRole('button', { name: /^冻结 \d+ 积分并发布/ }).click();
    await expectOnPage(page, async () => {
      await expect(page).toHaveURL(BOUNTY_URL);
      await expect(bountyStatus(page)).toHaveText('待接单');
    });
  });
  return new URL(page.url()).pathname;
}

/**
 * The signed-in taker opens 「悬赏广场」, takes the bounty whose card holds `token`, opens it with 「去提交证据」 and
 * submits one evidence item (支持, the note `note`, a link with `token`). Ends on the bounty page, AI 初审 pending.
 */
export async function takeAndSubmitEvidence(
  takerPage: Page,
  bounty: { token: string; path: string; note: string },
): Promise<void> {
  await test.step('接单人打开「悬赏广场」', () => nav(takerPage, '悬赏广场'));
  await test.step('在这条悬赏上点「接单」并确认，再点「去提交证据」', async () => {
    const row = takerPage.getByTestId('bounty-card').filter({ hasText: bounty.token });
    await row.getByRole('button', { name: buttonName('接单') }).click();
    await takerPage
      .getByRole('tooltip')
      .getByRole('button', { name: buttonName('确定') })
      .click();
    // The hall lists 待接单 by default and reads the list again after taking, so the row goes away and
    // 「去提交证据」 moves to the note above the list: look for it on the whole page.
    await expectOnPage(takerPage, async () => {
      await takerPage.getByRole('main').getByRole('button', { name: '去提交证据' }).click();
      await expect(takerPage).toHaveURL(new RegExp(`${bounty.path}$`));
      await expect(bountyStatus(takerPage)).toHaveText('进行中');
    });
  });
  await test.step('填写一条证据：立场「支持」、证据说明、来源链接，点「提交证据」', async () => {
    const form = takerPage.getByTestId('submit-form');
    await form.getByRole('radio', { name: '支持' }).check();
    await form.getByLabel('证据说明').fill(bounty.note);
    await form.getByLabel('来源链接').fill(`https://example.com/e2e/${bounty.token}/notice`);
    await form.getByRole('button', { name: '提交证据' }).click();
    await expectOnPage(takerPage, () =>
      expect(takerPage.getByTestId('action-alert')).toContainText('证据已提交，等待 AI 初审'),
    );
  });
}

/**
 * Waits for the AI pre-check (asynchronous; the fake model answers `pass` in dev) by reloading the bounty page until
 * its state is 「待验收」, at most 120 s.
 */
export async function waitForPrecheck(page: Page): Promise<void> {
  await test.step('等 AI 初审（异步）：刷新页面，直到状态变为「待验收」（最多 120 秒）', async () => {
    // Every reload costs one refresh, which is rate limited per address (the guest zone, shared by the whole run),
    // so the page is loaded every 8 s at most. 120 s: the poll stops one interval (8 s) before its deadline, each
    // reload may back off up to 28 s and each read waits up to 10 s for the state heading, so this still leaves the
    // AI pre-check at least 74 s, more than the 60 s of the first version. When the deadline passes during a reload,
    // that reload still ends in the background while the failure is described; the description only reads the page.
    await expectOnPage(page, () =>
      expect
        .poll(
          async () => {
            await reloadSignedIn(page);
            // A value, never a throw or an endless wait: a load that shows the error box instead of the bounty is
            // tried again, and the last value says what the page showed.
            const status = bountyStatus(page);
            await status.waitFor({ timeout: 10_000 }).catch(() => undefined);
            if (await status.isVisible()) return (await status.textContent()) ?? '';
            const err = page.getByTestId('query-error').first();
            return (await err.isVisible())
              ? `error box: ${(await err.innerText()).trim()}`
              : 'no state heading and no error box';
          },
          { timeout: 120_000, intervals: [8_000] },
        )
        .toBe('待验收'),
    );
  });
}
