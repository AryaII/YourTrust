import { expect, test, type Page } from '@playwright/test';
import { createClaimThroughPage, nav, needsBackend, registerByApi, runToken, signIn } from './support';

/** The heading of a finished search (「匹配到 N 条说法」, 「和“q”相关的说法」 or 「没有找到和“q”相关的说法」). */
function resultHeading(page: Page) {
  return page.getByRole('heading', { level: 2, name: /匹配到 \d+ 条说法|相关的说法/ });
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

  test('用本次运行的标记搜到刚发起的说法；一个什么都匹配不到的词显示空状态', async ({ page, request }) => {
    const token = runToken();
    const title = `端到端搜索测试 ${token} 某品牌奶粉全国召回`;
    const user = await registerByApi(request, 'searcher');

    await test.step('用户登录（接口注册后恢复会话）', () => signIn(page, user));
    await createClaimThroughPage(page, { title, domain: '健康' });

    await test.step('回到首页，在搜索框输入本次运行的标记，按回车', async () => {
      await nav(page, '热点');
      await searchFromBox(page, token);
      await expect(page).toHaveURL(new RegExp(`[?&]q=${token}`));
    });

    await test.step('等索引完成：刷新结果，直到列表里出现刚发起的说法（最多 30 秒）', async () => {
      await expect
        .poll(
          async () => {
            await page.goto(`/?q=${token}`);
            await expect(resultHeading(page)).toBeVisible();
            return page.getByTestId('claim-card').getByRole('link', { name: title }).count();
          },
          { timeout: 30_000, intervals: [1_000, 2_000, 3_000] },
        )
        .toBeGreaterThan(0);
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
