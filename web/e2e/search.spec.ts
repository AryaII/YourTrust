import { expect, test, type Page } from '@playwright/test';
import {
  createClaimThroughPage,
  expectOnPage,
  nav,
  needsBackend,
  newBrowserContext,
  registerByApi,
  reloadSignedIn,
  runToken,
  signIn,
} from './support';

/** The heading of a finished search (「匹配到 N 条说法」, 「和“q”相关的说法」 or 「没有找到和“q”相关的说法」). */
function resultHeading(page: Page) {
  return page.getByRole('heading', { level: 2, name: /匹配到 \d+ 条说法|相关的说法/ });
}

/**
 * Opens the search for `q` once and says what the page shows: `found` when the claim titled `title` is in the
 * results; otherwise whether the page was still loading (「正在查找…」), showed the error box, or answered without
 * that claim (not indexed yet). Never throws, so `expect.poll` keeps trying and reports the last state.
 */
async function searchState(page: Page, q: string, title: string): Promise<string> {
  // Any throw (a re-render between two reads, a closed page) becomes a state too (review finding 1).
  return readSearchState(page, q, title).catch(
    (e: unknown) => `unexpected: ${e instanceof Error ? e.message.split('\n')[0] : String(e)}`,
  );
}

async function readSearchState(page: Page, q: string, title: string): Promise<string> {
  try {
    await page.goto(`/?q=${encodeURIComponent(q)}`);
  } catch (e) {
    return `load failed: ${e instanceof Error ? e.message.split('\n')[0] : String(e)}`;
  }
  const errorBox = page.getByTestId('query-error');
  const settled = resultHeading(page).or(errorBox);
  try {
    await settled.first().waitFor({ timeout: 5_000 });
  } catch {
    const busy = await page.getByRole('heading', { level: 2, name: '正在查找…' }).isVisible();
    return busy ? 'still loading after 5 s (正在查找…)' : 'neither results nor the error box after 5 s';
  }
  if (await errorBox.isVisible()) return `error box: ${(await errorBox.innerText()).replace(/\s+/g, ' ')}`;
  const hits = await page.getByTestId('claim-card').getByRole('link', { name: title }).count();
  if (hits > 0) return 'found';
  return `not indexed yet: ${(await resultHeading(page).first().innerText()).trim()}`;
}

async function searchFromBox(page: Page, q: string): Promise<void> {
  await page.getByLabel('按说法关键词搜索').fill(q);
  await page.getByLabel('按说法关键词搜索').press('Enter');
  await expect(resultHeading(page)).toBeVisible();
}

/**
 * Search path (FR-CL-1, FR-CL-2 no-match guide): a claim whose title holds a token unique to the run is found by that
 * token once it is indexed (asynchronous: the claim goes to Elasticsearch through the outbox), and a query that
 * matches nothing shows the empty state.
 */
test.describe('搜索：找到新发起的说法，查不到时显示空状态', () => {
  needsBackend();

  test('用本次运行的标记搜到刚发起的说法；一个什么都匹配不到的词显示空状态', async ({ browser, page }) => {
    const token = runToken();
    const title = `端到端搜索测试 ${token} 某品牌奶粉全国召回`;
    const user = await registerByApi(page, 'searcher');

    await test.step('用户登录（接口注册后恢复会话）', () => signIn(page, user));
    await createClaimThroughPage(page, { title, domain: '健康' });

    await test.step('回到首页，在搜索框输入本次运行的标记，按回车', async () => {
      await nav(page, '热点');
      await searchFromBox(page, token);
      await expect(page).toHaveURL(new RegExp(`[?&]q=${token}`));
    });

    await test.step('等索引完成：访客页反复打开这个搜索，直到出现刚发起的说法（最多 30 秒）', async () => {
      // A visitor's page: a guest load calls no refresh, so polling here does not use up the rate-limited zone
      // (yt_login) that every load of the signed-in page needs. Search results are public.
      const visitor = await newBrowserContext(browser);
      try {
        const guestPage = await visitor.newPage();
        // The callback returns what the page showed and never throws: a throw inside `expect.poll` ends the poll
        // at once (host run 2026-12-31), and the last value is what a failure reports.
        await expect
          .poll(() => searchState(guestPage, token, title), {
            message: '访客页的搜索结果里没有出现刚发起的说法（下面是最后一次打开时页面的样子）',
            timeout: 30_000,
            intervals: [1_000, 2_000, 3_000],
          })
          .toBe('found');
      } finally {
        await visitor.close();
      }
    });

    await test.step('用户刷新自己的搜索结果，看到这条说法', async () => {
      await reloadSignedIn(page);
      await expectOnPage(page, () => expect(resultHeading(page)).toBeVisible());
      await expect(page.getByTestId('claim-card').getByRole('link', { name: title })).toBeVisible();
    });

    await test.step('点结果里的标题，打开这条说法', async () => {
      await page.getByTestId('claim-card').getByRole('link', { name: title }).click();
      await expect(page.getByRole('heading', { level: 1, name: title })).toBeVisible();
    });

    await test.step('回到首页，搜一个什么都匹配不到的词，看到空状态和「发起核实」的引导', async () => {
      const nothing = `wupipei${runToken()}${runToken()}`;
      await nav(page, '热点');
      await searchFromBox(page, nothing);
      await expect(
        page.getByRole('heading', { level: 2, name: `没有找到和“${nothing}”相关的说法` }),
      ).toBeVisible();
      await expect(page.getByText('可以在右侧把它提交为新的核实。')).toBeVisible();
      await expect(page.getByTestId('claim-card')).toHaveCount(0);
    });
  });
});
