import {
  expect,
  test,
  type APIRequestContext,
  type Browser,
  type BrowserContext,
  type Page,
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
 * The accessible name of an Ant Design button. Ant Design shows a two-character Chinese label with a space
 * (「确 定」, 「接 单」), so the match allows whitespace between the characters and anchors both ends.
 */
export function buttonName(label: string): RegExp {
  const chars = Array.from(label).map((c) => c.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'));
  return new RegExp(`^${chars.join('\\s*')}$`);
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
 * One run of all specs registers 11 users (10 here, 1 through the account spec's form) and logs 2 seeded arbitrators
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
/** Per page: the refresh requests on their way, whether a load is about to start, and what became of each refresh. */
interface RefreshGate {
  inFlight: Set<object>;
  loading: boolean;
  /** The main document of the current load has answered (set by its response, reset when a load starts). */
  docArrived: boolean;
  /**
   * In order: `page 200` (main document answered), `commit` (new document committed), refresh statuses,
   * `aborted(<error>)` for one cut off, `held back` for one the gate stopped before the server, `route error(…)`.
   */
  log: string[];
}
const refreshGates = new WeakMap<Page, RefreshGate>();

/** Errors of a route whose page, context or browser has gone away; any other error in the handler is a bug. */
const CLOSED = /closed|detached|navigat|cancel/i;

const firstLine = (e: unknown): string => (e instanceof Error ? (e.message.split('\n')[0] ?? '') : String(e));

/**
 * Routes the page's refresh requests through Node (once per page; `signIn` and `reloadSignedIn` call it). A request
 * passes the route handler before it reaches the server, so `inFlight` is exact when a load sets `loading`; while
 * `loading` is set, a refresh of the old document is aborted before it leaves the browser and spends no cookie.
 * The flag is cleared when the main frame commits the new document: `framenavigated` after that load's document
 * response (a same-document navigation of the old page, pushState, also fires `framenavigated` and must not clear
 * it). The commit comes before any request of the new document (same CDP session, in order), so the new page's own
 * refresh always goes through. In the log, a `held back` between `page 200` and `commit` is the old document's.
 */
async function refreshGate(page: Page): Promise<RefreshGate> {
  const known = refreshGates.get(page);
  if (known) return known;
  // Every page that signs in or reloads signed in also records its failed API requests (`describePage`).
  watchPage(page);
  const gate: RefreshGate = { inFlight: new Set(), loading: false, docArrived: false, log: [] };
  refreshGates.set(page, gate);
  const isRefresh = (url: string | URL) => new URL(url).pathname === REFRESH_PATH;
  await page.route(isRefresh, async (route) => {
    try {
      if (gate.loading) {
        gate.log.push('held back');
        await route.abort('aborted');
        return;
      }
      gate.inFlight.add(route.request());
      await route.continue();
    } catch (e) {
      gate.inFlight.delete(route.request());
      gate.log.push(`route error(${firstLine(e)})`);
      // The page went away while the route was handled: recorded. Anything else is a bug of the helper.
      if (!CLOSED.test(firstLine(e))) throw e;
    }
  });
  page.on('requestfinished', (req) => gate.inFlight.delete(req));
  page.on('requestfailed', (req) => {
    if (gate.inFlight.delete(req)) gate.log.push(`aborted(${req.failure()?.errorText ?? 'unknown'})`);
  });
  page.on('response', (res) => {
    if (isRefresh(res.url())) gate.log.push(String(res.status()));
    // The main document of each load, so the log shows which refresh belongs to which load (`page 502` while the
    // services restart).
    else if (res.request().isNavigationRequest() && res.frame() === page.mainFrame()) {
      gate.log.push(`page ${res.status()}`);
      gate.docArrived = true;
    }
  });
  page.on('framenavigated', (frame) => {
    if (frame !== page.mainFrame() || !gate.docArrived) return;
    gate.docArrived = false;
    if (gate.loading) gate.log.push('commit');
    gate.loading = false;
  });
  return gate;
}

/**
 * Loads the page again, or opens `path`, without cutting off a refresh. The refresh token rotates: the server spends
 * the cookie when it answers, and the browser keeps the new cookie only if the answer arrives. A load that cuts a
 * refresh off leaves a spent cookie, and the next load's refresh gets 401 and signs the user out (likely the host
 * run of 2026-12-31; `src/auth/session.test.ts`, "a reload that cuts off a refresh"). Any request of the page can
 * start a refresh: a guest page that holds the marker, or a signed-in page whose 15-min access token has run out
 * (the arbitration spec runs 25 min). So: hold back new refreshes, wait for the ones on their way, then load.
 */
async function loadWithoutCuttingRefresh(page: Page, path: string | undefined): Promise<void> {
  const gate = await refreshGate(page);
  gate.loading = true;
  gate.docArrived = false;
  try {
    await expect
      .poll(() => gate.inFlight.size, {
        message: 'a refresh of this page is still in flight',
        timeout: 30_000,
      })
      .toBe(0);
    if (path === undefined) await page.reload();
    else await page.goto(path);
  } finally {
    gate.loading = false;
  }
}

/**
 * Loads the page again (or opens `path`) as the signed-in user. The load restores the session through refresh (the
 * cookie); when refresh meets the rate limit or a 5xx the site keeps `yt.session_user` and shows the guest header
 * (`src/auth/session.ts`), so this waits 7 s and loads again, at most 4 times, until the header shows the user. Use
 * it for every reload of a signed-in page instead of a bare `page.reload()`: it never cuts off a refresh (see
 * `loadWithoutCuttingRefresh`). On failure the message lists what became of every refresh of these loads (status,
 * cut off, held back), whether the marker and the cookie were still there, and the page's origin.
 */
export async function reloadSignedIn(page: Page, path?: string): Promise<void> {
  const user = page.getByTestId('user-entry');
  const settled = user.or(page.getByTestId('guest-entry'));
  const gate = await refreshGate(page);
  const from = gate.log.length;
  const loads = RATE_LIMIT_RETRIES + 1;
  for (let load = 1; load <= loads; load++) {
    await loadWithoutCuttingRefresh(page, path);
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
 * The query is dropped whole (a keyword, a URL being looked up); ids are replaced so lines compare across runs.
 */
export function pathShape(url: string): string {
  let pathname: string;
  try {
    pathname = new URL(url).pathname;
  } catch {
    return '(not a URL)';
  }
  return pathname
    .split('/')
    .map((seg) => (ULID.test(seg) ? ':id' : /^\d+$/.test(seg) ? ':n' : seg))
    .join('/');
}

/** The API requests of a page that failed, in order, as `GET /api/v1/claims/:id 503 SERVICE_UNAVAILABLE`. */
const failedApi = new WeakMap<Page, FailedRequest[]>();
/** One failed API request; `code` is filled in when the error body has been read. */
interface FailedRequest {
  line: string;
  code?: string;
}
/** At most this many failures are kept per page, and at most `FAILURES_SHOWN` of them are printed. */
const FAILURES_KEPT = 50;
const FAILURES_SHOWN = 12;
const API_PATH = /^\/(admin\/)?api\//;

/**
 * Starts recording the page's failed API requests: every answer with status >= 400 and every request that failed
 * without one (`requestfailed`), under `/api/` or `/admin/api/`. Only the method, the path shape (no ids, no query),
 * the status and the error `code` of the body are kept: never a header, a cookie, a token or a request body.
 * `signIn` and `reloadSignedIn` call it; call it yourself on a guest page whose failures should be listed. Once per
 * page; later calls do nothing.
 */
export function watchPage(page: Page): void {
  if (failedApi.has(page)) return;
  const list: FailedRequest[] = [];
  failedApi.set(page, list);
  const isApi = (url: string) => {
    try {
      return API_PATH.test(new URL(url).pathname);
    } catch {
      return false;
    }
  };
  const push = (line: string): FailedRequest => {
    const entry: FailedRequest = { line };
    list.push(entry);
    if (list.length > FAILURES_KEPT) list.shift();
    return entry;
  };
  page.on('response', (res) => {
    if (res.status() < 400 || !isApi(res.url())) return;
    const entry = push(`${res.request().method()} ${pathShape(res.url())} ${res.status()}`);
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
  page.on('requestfailed', (req) => {
    if (!isApi(req.url())) return;
    // A refresh the gate held back before a load never reached the server; the gate's log says `held back`.
    if (new URL(req.url()).pathname === REFRESH_PATH && refreshGates.get(page)?.loading) return;
    push(`${req.method()} ${pathShape(req.url())} failed(${req.failure()?.errorText ?? 'unknown'})`);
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
 * page's failed API requests (`watchPage`), the refresh gate's log (since `gateFrom`, else its last 20 entries: main
 * document statuses, refresh statuses, `aborted(…)`, `held back`, `route error(…)`) and the refreshes in flight, the
 * session marker, the `yt_rt` cookie (present or missing, never its value), whether the app shell rendered, the title
 * and the origin. Never throws: a probe that fails says so. Reads no token, cookie value or password.
 *
 * Two probes, run at once and each cut off after 2 s (so a hung page costs 2 s, not the test's remaining time): one
 * `evaluate` reads everything in the page, the other asks the context whether the cookie is there.
 */
export async function describePage(page: Page, gateFrom?: number): Promise<string> {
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
  const failed = failedApi.get(page);
  if (failed === undefined) parts.push('failed API requests: not watched');
  else {
    const shown = failed.slice(-FAILURES_SHOWN).map((f) => (f.code ? `${f.line} ${f.code}` : f.line));
    const earlier = failed.length - shown.length;
    parts.push(
      `failed API requests: [${shown.join(', ') || 'none'}]` +
        (earlier > 0 ? ` (and ${earlier} earlier)` : ''),
    );
  }
  const gate = refreshGates.get(page);
  if (gate) {
    const log = gateFrom === undefined ? gate.log.slice(-20) : gate.log.slice(gateFrom);
    parts.push(
      `loads and refreshes: [${log.join(', ') || 'none'}]; refreshes in flight: ${gate.inFlight.size}`,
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
  await refreshGate(page);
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
    await expect(async () => {
      if (!CLAIM_URL.test(new URL(page.url()).pathname)) {
        await main.getByRole('button', { name: /^(仍然)?发起$/ }).click({ timeout: 2_000 });
      }
      await expect(page).toHaveURL(CLAIM_URL, { timeout: 3_000 });
    }).toPass({ timeout: 20_000 });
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
