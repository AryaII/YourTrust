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
 * Nginx; CI-O-011 (4)). Every run makes its own users and data; nothing depends on seed data or on another spec.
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
 * Registers through the public API (`register`), to save the form steps in every spec but the account spec.
 *
 * It registers as the website does (`X-YT-Client: web`, CI-O-012 (2)) through `page.request`, which shares its
 * cookies with the page's browser context: the refresh-token cookie `yt_rt` lands in the browser that will use it.
 * So register each user from the page (and context) it signs in with; a user registered in one context cannot sign
 * in from another. Nothing of the answer but the user id is kept.
 *
 * One run of all five specs registers 8 users (7 here, 1 through the account spec's form), against the server's 10 a
 * minute (`auth.ip_per_minute`) and the Nginx zone above. On 429 it waits (`Retry-After`, else 7 s) and tries again,
 * at most 4 times; then it fails with the last answer. Nginx's own 429 always says `Retry-After: 60`
 * (`@yt_rate_limited`), so against the zone one retry costs a minute; the test timeouts in `playwright.config.ts`
 * leave room for that.
 */
export async function registerByApi(page: Page, role: string): Promise<TestUser> {
  const request: APIRequestContext = page.request;
  const id = newIdentity(role);
  for (let attempt = 0; ; attempt++) {
    const res = await request.post('/api/v1/auth/register', {
      headers: { 'X-YT-Client': 'web' },
      data: { nickname: id.nickname, email: id.email, password: id.password, channel: 'web' },
    });
    if (res.status() === 201) {
      const body = (await res.json()) as { refresh_token: string; user: { id: string } };
      if (body.refresh_token !== '') {
        // Says which mode, never the token.
        throw new Error(
          'register answered with a refresh token in the body: the server is not in cookie mode',
        );
      }
      const cookies = await page.context().cookies();
      if (!cookies.some((c) => c.name === 'yt_rt')) {
        throw new Error(
          'register set no yt_rt cookie in the browser context (Secure cookie over plain http?)',
        );
      }
      return { ...id, id: body.user.id };
    }
    if (res.status() !== 429 || attempt === RATE_LIMIT_RETRIES) {
      // The error body only: a 201 body holds tokens and is never printed.
      throw new Error(`register ${id.nickname} answered ${res.status()}: ${await res.text()}`);
    }
    await backOff(retryAfterMs(res.headers()['retry-after']) ?? RATE_LIMIT_BACKOFF_MS);
  }
}

/**
 * Loads the page again (or opens `path`) as the signed-in user. The load restores the session through refresh (the
 * cookie); when refresh meets the rate limit or a 5xx the site keeps `yt.session_user` and shows the guest header
 * (`src/auth/session.ts`), so this waits 7 s and loads again, at most 4 times, until the header shows the user. Use
 * it for every reload of a signed-in page instead of a bare `page.reload()`. On failure the message lists every
 * refresh answer status of these loads, and whether the marker and the cookie were still there.
 */
export async function reloadSignedIn(page: Page, path?: string): Promise<void> {
  const user = page.getByTestId('user-entry');
  const settled = user.or(page.getByTestId('guest-entry'));
  const refreshes: number[] = [];
  const onResponse = (res: { url(): string; status(): number }) => {
    if (new URL(res.url()).pathname === '/api/v1/auth/refresh') refreshes.push(res.status());
  };
  page.on('response', onResponse);
  try {
    for (let attempt = 0; attempt < RATE_LIMIT_RETRIES; attempt++) {
      if (path === undefined) await page.reload();
      else await page.goto(path);
      await expect(settled).toBeVisible();
      if (await user.isVisible()) return;
      await backOff(RATE_LIMIT_BACKOFF_MS);
      // A guest that still holds the marker tries refresh again on its next API request; if that one got through,
      // the page is signed in already, and another load would only spend one more refresh.
      if (await user.isVisible()) return;
    }
    if (path === undefined) await page.reload();
    else await page.goto(path);
    await expect(settled).toBeVisible();
    if (await user.isVisible()) return;
    const marker = await page.evaluate(() => localStorage.getItem('yt.session_user') !== null);
    const cookie = (await page.context().cookies()).some((c) => c.name === 'yt_rt');
    await expect(
      user,
      `still the guest header after 5 loads; refresh answers: [${refreshes.join(', ') || 'none sent'}]; ` +
        `yt.session_user ${marker ? 'present' : 'missing'}; yt_rt cookie ${cookie ? 'present' : 'missing'}`,
    ).toBeVisible();
  } finally {
    page.off('response', onResponse);
  }
}

/**
 * Signs the page in as `user` the way a reload after login does: the refresh token is the `HttpOnly` cookie `yt_rt`
 * that `registerByApi(page, …)` left in this browser context, and the site keeps only the user id `yt.session_user`
 * in local storage (`src/auth/session.ts`, CI-O-012 (2)); a load with that marker restores the session. Set once,
 * then the site rotates the cookie itself. Ends on `path` (default the home page), signed in: opening another page
 * afterwards would cost one more refresh.
 */
export async function signIn(page: Page, user: TestUser, path = '/'): Promise<void> {
  await page.goto(path);
  await page.evaluate((userId) => localStorage.setItem('yt.session_user', userId), user.id);
  await reloadSignedIn(page);
  await expect(page.getByTestId('user-entry')).toContainText(user.nickname);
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
    await expect(page.getByText('充值成功')).toBeVisible({ timeout: 15_000 });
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
    await expect(page.getByRole('heading', { level: 1, name: claim.title })).toBeVisible();
  });
  return new URL(page.url()).pathname;
}
