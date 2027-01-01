import { expect, test, type Page } from '@playwright/test';
import {
  bountyStatus,
  confirmBountyAction,
  createClaimThroughPage,
  needsBackend,
  newBrowserContext,
  publishHumanBounty,
  registerByApi,
  expectOnPage,
  reloadSignedIn,
  runToken,
  signIn,
  takeAndSubmitEvidence,
  topUpThroughPages,
  waitForPrecheck,
} from './support';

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
  await expectOnPage(page, () => expect(card.getByTestId('rating-done')).toContainText(`已评价 ${stars} 星`));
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
  }) => {
    // Two registrations that may each wait out Nginx's `Retry-After: 60` up to 4 times, plus the AI pre-check.
    test.setTimeout(900_000);
    const token = runToken();
    const title = `悬赏测试 ${token} 某地自来水检出超标`;
    const criteria = `需要供水单位的公告或检测报告，附原始链接（端到端测试 ${token}）`;
    const poster = await registerByApi(page, 'poster');

    await test.step('发起人登录（接口注册后恢复会话）', () => signIn(page, poster));
    await topUpThroughPages(page);
    await createClaimThroughPage(page, { title, domain: '民生' });
    const bountyPath = await publishHumanBounty(page, { claimTitle: title, criteria, reward: 10 });

    const other = await newBrowserContext(browser);
    try {
      const takerPage = await other.newPage();
      const taker = await registerByApi(takerPage, 'taker');
      await test.step('接单人登录（接口注册后恢复会话）', () => signIn(takerPage, taker));
      await takeAndSubmitEvidence(takerPage, {
        token,
        path: bountyPath,
        note: `供水单位已发布检测公告（端到端测试 ${token}）`,
      });
      await waitForPrecheck(takerPage);
      await test.step('接单人看到自己提交的证据', async () => {
        await expect(takerPage.getByTestId('submission').first()).toContainText('供水单位已发布检测公告');
      });

      await test.step('发起人刷新悬赏页，看到提交的证据，点「验收通过」并确认', async () => {
        await reloadSignedIn(page);
        await expectOnPage(page, () => expect(bountyStatus(page)).toHaveText('待验收'));
        await expect(page.getByTestId('submission').first()).toContainText('供水单位已发布检测公告');
        await confirmBountyAction(page, '验收通过');
        await expectOnPage(page, () =>
          expect(page.getByTestId('action-alert')).toContainText('已验收通过，赏金已结算给接单人'),
        );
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
        await expectOnPage(takerPage, () => expect(bountyStatus(takerPage)).toHaveText('已完成'));
        await rate(takerPage, 4, `验收及时（端到端测试 ${token}）`);
        await expect(takerPage.getByTestId('rating-theirs')).toContainText('对方的评价：5 星');
      });
    } finally {
      await other.close();
    }

    await test.step('发起人刷新，看到接单人的评价', async () => {
      await reloadSignedIn(page);
      // The detail first: a failure here means the bounty did not load, one on the card that it loaded without it
      // (the card shows only to a party of a completed bounty). Each failure says what the page showed.
      await expectOnPage(page, async () => {
        await expect(bountyStatus(page)).toHaveText('已完成');
        await expect(page.getByTestId('rating-card')).toBeVisible();
        await expect(page.getByTestId('rating-theirs')).toContainText('对方的评价：4 星');
      });
    });
  });
});
