import { expect, test, type Page } from '@playwright/test';
import {
  BOUNTY_URL,
  buttonName,
  createClaimThroughPage,
  nav,
  needsBackend,
  newBrowserContext,
  registerByApi,
  reloadSignedIn,
  runToken,
  signIn,
  topUpThroughPages,
} from './support';

/** The state heading of the bounty page (待接单, 进行中, AI 初审, 待验收, 已完成 …). */
function bountyStatus(page: Page) {
  return page.getByTestId('bounty-status');
}

/** Presses `label` and then 「确定」 in its confirmation (Ant Design Popconfirm). */
async function confirmAction(page: Page, label: string): Promise<void> {
  await page
    .getByTestId('bounty-actions')
    .getByRole('button', { name: buttonName(label) })
    .click();
  await page
    .getByRole('tooltip')
    .getByRole('button', { name: buttonName('确定') })
    .click();
}

/** Rates the other party on the bounty page: stars, an optional comment, 「提交评价」. */
async function rate(page: Page, stars: number, comment: string): Promise<void> {
  const card = page.getByTestId('rating-card');
  await expect(card.getByRole('heading', { name: '验收后评价回访' })).toBeVisible();
  await card
    .getByRole('group', { name: '服务评分' })
    .getByRole('button', { name: `${stars} 星` })
    .click();
  await card.getByLabel('补充评价').fill(comment);
  await card.getByRole('button', { name: '提交评价' }).click();
  await expect(card.getByTestId('rating-done')).toContainText(`已评价 ${stars} 星`);
}

/**
 * Bounty path (FR-AC-3, FR-BT-1, FR-BT-3, FR-BT-4, FR-BT-5, FR-BT-6, FR-BT-8), two users in two browsers: the poster
 * tops up through the mock gateway, publishes a human bounty on a new claim; the taker takes it from the hall and
 * submits evidence; the AI pre-check passes (the fake model answers `pass` in dev; asynchronous, so the page is
 * reloaded until the state changes); the poster accepts; both rate each other and then see the other's rating.
 */
test.describe('悬赏：充值、发布、接单、提交证据、AI 初审、验收、互评', () => {
  needsBackend();

  test('发起人充值并发布悬赏，接单人接单并提交证据，初审通过后发起人验收，双方互评', async ({
    page,
    browser,
    request,
  }) => {
    // Two registrations that may each wait out Nginx's `Retry-After: 60` up to 4 times, plus the AI pre-check.
    test.setTimeout(900_000);
    const token = runToken();
    const title = `悬赏测试 ${token} 某地自来水检出超标`;
    const criteria = `需要供水单位的公告或检测报告，附原始链接（端到端测试 ${token}）`;
    const poster = await registerByApi(request, 'poster');
    const taker = await registerByApi(request, 'taker');

    await test.step('发起人登录（接口注册后恢复会话）', () => signIn(page, poster));
    await topUpThroughPages(page);
    await createClaimThroughPage(page, { title, domain: '民生' });

    await test.step('在说法页点「发悬赏」', async () => {
      await page.getByRole('button', { name: '发悬赏' }).click();
      await expect(page).toHaveURL(/\/bounties\/new\?claim_id=/);
      await expect(page.getByTestId('publish-claim')).toContainText(title);
    });

    await test.step('填写验收标准、悬赏 10 积分、信誉门槛 0，截止时间用默认值，选真人核实', async () => {
      await page.getByLabel('验收标准').fill(criteria);
      await expect(
        page.getByRole('radiogroup', { name: '谁来核实' }).getByRole('radio', { name: /真人核实/ }),
      ).toBeChecked();
      await page.getByLabel('悬赏积分').fill('10');
      await page.getByLabel('接单信誉门槛').fill('0');
      await expect(page.getByTestId('available-points')).toHaveText('可用积分 1000');
    });

    await test.step('勾选「不涉及人肉搜索或他人隐私」，点「冻结 N 积分并发布」', async () => {
      await page.getByRole('checkbox', { name: /不涉及人肉搜索或他人隐私/ }).check();
      await page.getByRole('button', { name: /^冻结 \d+ 积分并发布/ }).click();
      await expect(page).toHaveURL(BOUNTY_URL);
      await expect(bountyStatus(page)).toHaveText('待接单');
    });
    const bountyPath = new URL(page.url()).pathname;

    const other = await newBrowserContext(browser);
    try {
      const takerPage = await other.newPage();
      await test.step('接单人登录，打开「悬赏广场」', async () => {
        await signIn(takerPage, taker);
        await nav(takerPage, '悬赏广场');
      });

      await test.step('在这条悬赏上点「接单」并确认，再点「去提交证据」', async () => {
        const row = takerPage.getByTestId('bounty-card').filter({ hasText: token });
        await row.getByRole('button', { name: buttonName('接单') }).click();
        await takerPage
          .getByRole('tooltip')
          .getByRole('button', { name: buttonName('确定') })
          .click();
        // The hall lists 待接单 by default and reads the list again after taking, so the row goes away and
        // 「去提交证据」 moves to the note above the list: look for it on the whole page.
        await takerPage.getByRole('main').getByRole('button', { name: '去提交证据' }).click();
        await expect(takerPage).toHaveURL(new RegExp(`${bountyPath}$`));
        await expect(bountyStatus(takerPage)).toHaveText('进行中');
      });

      await test.step('填写一条证据：立场「支持」、证据说明、来源链接，点「提交证据」', async () => {
        const form = takerPage.getByTestId('submit-form');
        await form.getByRole('radio', { name: '支持' }).check();
        await form.getByLabel('证据说明').fill(`供水单位已发布检测公告（端到端测试 ${token}）`);
        await form.getByLabel('来源链接').fill(`https://example.com/e2e/${token}/notice`);
        await form.getByRole('button', { name: '提交证据' }).click();
        await expect(takerPage.getByTestId('action-alert')).toContainText('证据已提交，等待 AI 初审');
      });

      await test.step('等 AI 初审（异步）：刷新页面，直到状态变为「待验收」（最多 120 秒）', async () => {
        // Every reload costs one refresh from the rate-limited zone (10 a minute for the whole run), so the page is
        // loaded every 8 s at most. 120 s: the poll stops one interval before its deadline and each reload may back
        // off up to 28 s, so this still leaves the AI pre-check at least the 60 s of the first version.
        await expect
          .poll(
            async () => {
              await reloadSignedIn(takerPage);
              return (await bountyStatus(takerPage).textContent()) ?? '';
            },
            { timeout: 120_000, intervals: [8_000] },
          )
          .toBe('待验收');
        await expect(takerPage.getByTestId('submission').first()).toContainText('供水单位已发布检测公告');
      });

      await test.step('发起人刷新悬赏页，看到提交的证据，点「验收通过」并确认', async () => {
        await reloadSignedIn(page);
        await expect(bountyStatus(page)).toHaveText('待验收');
        await expect(page.getByTestId('submission').first()).toContainText('供水单位已发布检测公告');
        await confirmAction(page, '验收通过');
        await expect(page.getByTestId('action-alert')).toContainText('已验收通过，赏金已结算给接单人');
        await expect(bountyStatus(page)).toHaveText('已完成');
      });

      await test.step('发起人评价接单人：5 星和一句话；对方的评价暂不可见', async () => {
        await rate(page, 5, `证据清楚（端到端测试 ${token}）`);
        await expect(page.getByTestId('rating-theirs')).toHaveText(
          '对方的评价在双方都评价后，或评价期结束后显示。',
        );
      });

      await test.step('接单人刷新，评价发起人 4 星，然后看到发起人的评价', async () => {
        await reloadSignedIn(takerPage);
        await expect(bountyStatus(takerPage)).toHaveText('已完成');
        await rate(takerPage, 4, `验收及时（端到端测试 ${token}）`);
        await expect(takerPage.getByTestId('rating-theirs')).toContainText('对方的评价：5 星');
      });
    } finally {
      await other.close();
    }

    await test.step('发起人刷新，看到接单人的评价', async () => {
      await reloadSignedIn(page);
      await expect(page.getByTestId('rating-theirs')).toContainText('对方的评价：4 星');
    });
  });
});
