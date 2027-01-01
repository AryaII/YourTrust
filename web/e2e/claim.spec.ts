import { expect, test } from '@playwright/test';
import {
  buttonName,
  createClaimThroughPage,
  needsBackend,
  newBrowserContext,
  registerByApi,
  expectOnPage,
  reloadSignedIn,
  runToken,
  signIn,
  userMenu,
} from './support';

/**
 * Claim path (FR-CL-2, FR-CL-3, FR-CL-4, FR-CL-6, FR-AC-7): start a verification with a source URL, land on the claim
 * page, vote, comment, then reach the same claim again from the creator's own page (「我发起的」).
 * The creator may not cast a credibility vote on their own claim (CI-B-003 (1)), so the creator likes it and a
 * second user casts the credibility vote and writes the comment.
 */
test.describe('说法：发起、投票、评论、从我的主页再找到它', () => {
  needsBackend();

  test('发起人带网址发起核实，另一位用户投票并评论，发起人从「我发起的」回到这条说法', async ({
    page,
    browser,
  }) => {
    const token = runToken();
    const title = `端到端测试说法 ${token} 本市本周末全城停水`;
    const sourceUrl = `https://example.com/e2e/${token}`;
    const comment = `端到端测试评论 ${token}`;
    const creator = await registerByApi(page, 'creator');

    await test.step('发起人登录（接口注册后恢复会话）', () => signIn(page, creator));

    const claimPath = await createClaimThroughPage(page, { title, domain: '民生', sourceUrl });

    await test.step('说法页显示领域、关联的网页和发起人', async () => {
      const header = page.getByTestId('claim-header');
      await expect(header).toContainText('民生');
      await expect(header).toContainText('关联网页 1 个');
      await expect(header.getByRole('link', { name: creator.nickname })).toBeVisible();
    });

    await test.step('发起人点「喜欢」（发起人不能给自己的说法投可信度票）', async () => {
      await expect(page.getByText('发起人不能给自己的说法投可信度票')).toBeVisible();
      const like = page.getByTestId('like-column').getByRole('button', { name: buttonName('喜欢') });
      await like.click();
      await expectOnPage(page, () => expect(like).toHaveAttribute('aria-pressed', 'true'));
    });

    const other = await newBrowserContext(browser);
    try {
      const voterPage = await other.newPage();
      const voter = await registerByApi(voterPage, 'voter');
      await test.step('另一位用户登录，打开这条说法的链接', async () => {
        await signIn(voterPage, voter, claimPath);
        await expect(voterPage.getByRole('heading', { level: 1, name: title })).toBeVisible();
      });

      await test.step('另一位用户投「可信」，看到投票统计', async () => {
        const column = voterPage.getByTestId('credibility-column');
        const credible = column.getByRole('button', { name: buttonName('可信') });
        await credible.click();
        await expectOnPage(voterPage, () => expect(credible).toHaveAttribute('aria-pressed', 'true'));
        await expect(voterPage.getByTestId('vote-stats')).toBeVisible();
        await expect(voterPage.getByTestId('credibility-bar')).toContainText('可信度 · 1 人');
      });

      await test.step('另一位用户打开「观点」，写一条评论并发表', async () => {
        await voterPage.getByRole('tab', { name: /^观点/ }).click();
        await voterPage.getByLabel('评论内容').fill(comment);
        await voterPage.getByRole('button', { name: '发表评论' }).click();
        await expectOnPage(voterPage, () =>
          expect(voterPage.getByTestId('comment-section').getByText(comment)).toBeVisible(),
        );
      });
    } finally {
      await other.close();
    }

    await test.step('发起人从用户菜单打开「我的主页」→「我发起的」', async () => {
      await userMenu(page, '我的主页');
      await page.getByRole('button', { name: '我发起的（仅自己可见）' }).click();
    });

    await test.step('在「我发起的说法」里点这条说法，回到同一个说法页', async () => {
      await page.getByTestId('profile-claim').getByRole('link', { name: title }).click();
      await expect(page).toHaveURL(new RegExp(`${claimPath}$`));
      await expect(page.getByRole('heading', { level: 1, name: title })).toBeVisible();
    });

    await test.step('刷新说法页，看到另一位用户的评论，「喜欢」仍是按下的', async () => {
      // The comment list of the first visit is still cached (30 s): a reload reads it again, as a user would.
      await reloadSignedIn(page);
      await expectOnPage(page, async () => {
        await page.getByRole('tab', { name: /^观点/ }).click({ timeout: 5_000 });
        await expect(page.getByTestId('comment-section').getByText(comment)).toBeVisible();
      });
      await expect(
        page.getByTestId('like-column').getByRole('button', { name: buttonName('喜欢') }),
      ).toHaveAttribute('aria-pressed', 'true');
    });
  });
});
