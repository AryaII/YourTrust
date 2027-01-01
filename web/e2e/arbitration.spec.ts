import { expect, test, type Browser, type Page } from '@playwright/test';
import { DOMAIN_LABEL, type Domain } from '../src/lib/claimLabels';
import { readSeedFile, type SeededUser } from './seedFile';
import {
  bountyStatus,
  confirmBountyAction,
  createClaimThroughPage,
  expectOnPage,
  loginByApi,
  needsBackend,
  newBrowserContext,
  publishHumanBounty,
  registerByApi,
  reloadSignedIn,
  runToken,
  signIn,
  takeAndSubmitEvidence,
  topUpThroughPages,
  userMenu,
  waitForPrecheck,
} from './support';

const ARBITRATION_URL = /\/arbitrations\/[0-9A-HJKMNP-TV-Z]{26}$/;

/**
 * Reloads the case page and says what it shows, never throwing (so `expect.poll` keeps trying and reports the last
 * state): `assigned` once the 仲裁组 box lists 3 arbitrators, else how many it lists, or that the page did not settle.
 */
async function assignmentState(page: Page): Promise<string> {
  try {
    await reloadSignedIn(page);
    const members = page.getByTestId('arb-members');
    await members.or(page.getByTestId('query-error')).first().waitFor({ timeout: 10_000 });
    if (!(await members.isVisible())) return 'the case page shows the error box';
    const n = await members.getByTestId('arb-member').count();
    return n >= 3 ? 'assigned' : `${n} arbitrators listed (the worker assigns once a minute)`;
  } catch (e) {
    return `unexpected: ${e instanceof Error ? e.message.split('\n')[0] : String(e)}`;
  }
}

/** The nicknames in the 仲裁组 box (each row starts with the nickname, then its tag). */
async function memberNicknames(page: Page): Promise<string[]> {
  const rows = await page.getByTestId('arb-members').getByTestId('arb-member').allInnerTexts();
  return rows.map((r) => r.trim().split(/\s+/)[0] ?? '');
}

/** One mediation answer on the case page: 「拒绝，继续仲裁」, then the page says the caller has rejected. */
async function rejectMediation(page: Page, round: number): Promise<void> {
  const box = page.getByTestId('arb-mediation');
  await expect(box).toContainText(`第 ${round} / 3 次调解方案`);
  await box.getByRole('button', { name: '拒绝，继续仲裁' }).click();
}

/**
 * A seeded arbitrator in a browser of their own: logs in through the public API (the password comes from the seed
 * file, never from a person), opens 我的主页 → 「仲裁」 → 我担任仲裁员的案件, opens the case by the claim title and votes
 * 支持接单人 with a signed reason.
 */
async function arbitratorVotes(
  browser: Browser,
  who: SeededUser,
  claimTitle: string,
  statements: { taker: string; poster: string },
  reason: string,
  last: boolean,
): Promise<void> {
  const ctx = await newBrowserContext(browser);
  try {
    const page = await ctx.newPage();
    await test.step(`仲裁员 ${who.nickname} 登录（接口登录后恢复会话，账号来自种子文件）`, async () => {
      await loginByApi(page, who);
      await signIn(page, who);
    });
    await test.step('从用户菜单打开「我的主页」，点「仲裁」，在「我担任仲裁员的案件」里打开这个案件', async () => {
      await userMenu(page, '我的主页');
      await page.getByTestId('profile-arbitration-entry').click();
      const list = page.getByTestId('profile-arbitrations-arbitrator');
      await expect(list).toContainText('我担任仲裁员的案件');
      const row = list.getByTestId('profile-arbitration').filter({ hasText: claimTitle });
      await expect(
        row,
        'the case is not on page 1 of the list: earlier failed runs may have left this arbitrator many open cases ' +
          '(make infra-reset clears them), or the case was not assigned to this user',
      ).toContainText('待你处理');
      await row.getByRole('link', { name: claimTitle }).click();
      await expect(page).toHaveURL(ARBITRATION_URL);
      await expect(page.getByTestId('arb-meta')).toContainText('你的身份：仲裁员');
    });
    await test.step('看到双方陈述，选「支持接单人」，写裁决理由，点「提交裁决」', async () => {
      await expect(page.getByTestId('arb-statement-applicant')).toContainText(statements.taker);
      await expect(page.getByTestId('arb-statement-respondent')).toContainText(statements.poster);
      const form = page.getByTestId('arb-vote');
      await form.getByRole('group', { name: '裁决' }).getByRole('button', { name: '支持接单人' }).click();
      await form.getByRole('textbox', { name: '裁决理由' }).fill(reason);
      await form.getByRole('button', { name: '提交裁决' }).click();
      await expectOnPage(page, async () => {
        if (last) {
          // The second identical vote closes the case (A7, 2 of 3): the answer is the closed case.
          await expect(page.getByTestId('arb-result')).toContainText('仲裁组裁决支持接单人');
        } else {
          await expect(page.getByTestId('arb-vote')).toBeHidden();
          await expect(page.getByTestId('arb-member').filter({ hasText: who.nickname })).toContainText(
            '已投票',
          );
        }
      });
    });
  } finally {
    await ctx.close();
  }
}

/**
 * Arbitration path (FR-AR-1, FR-AR-2, FR-AR-3, FR-AR-5; docs/state-machines.md B11, B13, A2, A3, A5, A6, A7, B14):
 * the shortest path the PRD gives from the request for arbitration to a decision by the arbitrators. A human bounty
 * whose evidence passed the AI pre-check is rejected by the poster; the taker requests arbitration; the worker
 * assigns 3 seeded arbitrators (once a minute); both parties submit a statement; both reject the three mediation
 * proposals (70 %, 60 %, 50 %); two arbitrators vote 支持接单人 with a signed reason; the parties see the result, each
 * vote and reason, and the bounty is 已完成.
 *
 * Needs the users of `make seed-reviewers` in `web/e2e/.data/seed-reviewers.txt` (see `seedFile.ts`): without the
 * file the spec fails and names the command. The claim is made in the seeded domain, so those users are eligible.
 */
test.describe('仲裁：验收不通过、申请仲裁、指派、陈述、三次调解都拒绝、仲裁员裁决', () => {
  needsBackend();

  test('接单人申请仲裁，双方陈述并拒绝三次调解，两名仲裁员支持接单人，双方看到裁决', async ({
    page,
    browser,
  }) => {
    // Two registrations and two logins that may each wait out Nginx's `Retry-After: 60`, the AI pre-check (120 s),
    // the assignment (worker, once a minute) and about 20 signed-in loads.
    test.setTimeout(1_500_000);
    const seed = readSeedFile();
    const label = DOMAIN_LABEL[seed.domain as Domain];
    if (!label) throw new Error(`the seed file names domain ${seed.domain}, which the site does not know`);
    const token = runToken();
    const title = `仲裁测试 ${token} 某手机品牌电池存在安全隐患`;
    const posterStatement = `接单人只提交了一条转载链接，没有原始检测报告，不满足验收标准（端到端测试 ${token}）`;
    const takerStatement = `提交的链接是厂商发布的召回公告原文，满足验收标准中的原始来源要求（端到端测试 ${token}）`;

    const poster = await registerByApi(page, 'arbposter');
    await test.step('发起人登录（接口注册后恢复会话）', () => signIn(page, poster));
    await topUpThroughPages(page);
    await createClaimThroughPage(page, { title, domain: label });
    const bountyPath = await publishHumanBounty(page, {
      claimTitle: title,
      criteria: `需要厂商公告或检测机构报告的原文链接（端到端测试 ${token}）`,
      reward: 100,
    });

    const takerCtx = await newBrowserContext(browser);
    try {
      const takerPage = await takerCtx.newPage();
      const taker = await registerByApi(takerPage, 'arbtaker');
      await test.step('接单人登录（接口注册后恢复会话）', () => signIn(takerPage, taker));
      await takeAndSubmitEvidence(takerPage, {
        token,
        path: bountyPath,
        note: `厂商已发布电池召回公告（端到端测试 ${token}）`,
      });
      await waitForPrecheck(takerPage);

      await test.step('发起人刷新悬赏页，点「验收不通过」，写原因，点「提交不通过」', async () => {
        await reloadSignedIn(page);
        await expectOnPage(page, () => expect(bountyStatus(page)).toHaveText('待验收'));
        await page.getByTestId('bounty-actions').getByRole('button', { name: '验收不通过' }).click();
        const form = page.getByTestId('reject-form');
        await form.getByLabel('不通过原因').fill(`只有转载链接，没有原始检测报告（端到端测试 ${token}）`);
        await form.getByRole('button', { name: '提交不通过' }).click();
        await expectOnPage(page, () =>
          expect(page.getByTestId('action-alert')).toContainText('已提交验收不通过，等待接单人回应'),
        );
        await expect(bountyStatus(page)).toHaveText('验收不通过');
      });

      await test.step('接单人刷新，看到不通过的原因，点「申请仲裁」并确认', async () => {
        await reloadSignedIn(takerPage);
        await expectOnPage(takerPage, () => expect(bountyStatus(takerPage)).toHaveText('验收不通过'));
        await expect(takerPage.getByTestId('reject-reason')).toContainText('只有转载链接');
        await confirmBountyAction(takerPage, '申请仲裁');
        await expectOnPage(takerPage, () =>
          expect(takerPage.getByTestId('action-alert')).toContainText('已申请仲裁'),
        );
        await expect(bountyStatus(takerPage)).toHaveText('仲裁中');
      });

      await test.step('接单人点「去仲裁页陈述或查看调解方案」，打开仲裁页', async () => {
        await takerPage.getByTestId('arbitration-link').click();
        await expect(takerPage).toHaveURL(ARBITRATION_URL);
        await expect(takerPage.getByTestId('arb-meta')).toContainText('你的身份：接单人');
      });

      await test.step('等系统指派 3 名仲裁员：刷新仲裁页，直到「仲裁组」列出 3 人（最多 150 秒）', async () => {
        await expect
          .poll(() => assignmentState(takerPage), {
            message:
              '仲裁组没有列出 3 名仲裁员（下面是最后一次打开时页面的样子；种子用户的领域要和说法的领域一致）',
            timeout: 150_000,
            intervals: [8_000],
          })
          .toBe('assigned');
        await expect(takerPage.getByTestId('arb-deadline')).toContainText('当前：双方陈述');
      });
      const names = await memberNicknames(takerPage);
      const arbitrators = seed.users.filter((u) => names.includes(u.nickname));
      if (arbitrators.length < 2)
        throw new Error(
          `only ${arbitrators.length} of the 3 assigned arbitrators are in the seed file (assigned: ${names.join(', ')}); ` +
            'the spec signs in seeded users only',
        );

      await test.step('接单人写陈述，点「提交陈述」', async () => {
        const form = takerPage.getByTestId('arb-statement-form');
        await form.getByRole('textbox', { name: '我的陈述' }).fill(takerStatement);
        await form.getByRole('button', { name: '提交陈述' }).click();
        await expectOnPage(takerPage, () =>
          expect(takerPage.getByTestId('arb-statement-applicant')).toContainText(takerStatement),
        );
        await expect(takerPage.getByTestId('arb-statement-form')).toBeHidden();
      });

      await test.step('发起人刷新悬赏页，点「去仲裁页陈述或查看调解方案」，写陈述，点「提交陈述」', async () => {
        await reloadSignedIn(page);
        await expectOnPage(page, () => expect(bountyStatus(page)).toHaveText('仲裁中'));
        await page.getByTestId('arbitration-link').click();
        await expect(page).toHaveURL(ARBITRATION_URL);
        await expect(page.getByTestId('arb-meta')).toContainText('你的身份：发起人');
        const form = page.getByTestId('arb-statement-form');
        await form.getByRole('textbox', { name: '我的陈述' }).fill(posterStatement);
        await form.getByRole('button', { name: '提交陈述' }).click();
        // Both statements are in: the case moves to mediation round 1 (A3) and both statements are shown.
        await expectOnPage(page, () =>
          expect(page.getByTestId('arb-mediation')).toContainText('第 1 / 3 次调解方案'),
        );
        await expect(page.getByTestId('arb-mediation')).toContainText('接单人分得赏金的 70%');
        await expect(page.getByTestId('arb-statement-applicant')).toContainText(takerStatement);
      });

      for (const [round, ratio] of [
        [1, 70],
        [2, 60],
        [3, 50],
      ] as const) {
        await test.step(`第 ${round} 次调解（接单人分得 ${ratio}%）：接单人刷新，点「拒绝，继续仲裁」`, async () => {
          await reloadSignedIn(takerPage);
          await expectOnPage(takerPage, () =>
            expect(takerPage.getByTestId('arb-mediation')).toContainText(`接单人分得赏金的 ${ratio}%`),
          );
          await rejectMediation(takerPage, round);
          await expectOnPage(takerPage, () =>
            expect(takerPage.getByTestId('arb-mediation')).toContainText('你：已拒绝'),
          );
        });
        await test.step(`第 ${round} 次调解：发起人刷新，也点「拒绝，继续仲裁」`, async () => {
          await reloadSignedIn(page);
          await expectOnPage(page, () =>
            expect(page.getByTestId('arb-mediation')).toContainText('对方：已拒绝'),
          );
          await rejectMediation(page, round);
          await expectOnPage(page, async () => {
            if (round < 3) {
              await expect(page.getByTestId('arb-mediation')).toContainText(`第 ${round + 1} / 3 次调解方案`);
            } else {
              // A6: the third round rejected by both goes to the arbitrators.
              await expect(page.getByTestId('arb-mediation')).toBeHidden();
              await expect(page.getByTestId('arb-deadline')).toContainText('当前：仲裁组裁决');
            }
          });
        });
      }

      const [first, second] = arbitrators as [SeededUser, SeededUser];
      const reasons = [
        `接单人提交的是厂商召回公告原文，满足验收标准（端到端测试 ${token}，第一位仲裁员）`,
        `发起人没有说明公告原文哪里不满足标准，支持接单人（端到端测试 ${token}，第二位仲裁员）`,
      ] as const;
      const statements = { taker: takerStatement, poster: posterStatement };
      await arbitratorVotes(browser, first, title, statements, reasons[0], false);
      await arbitratorVotes(browser, second, title, statements, reasons[1], true);

      for (const [who, p] of [
        ['发起人', page],
        ['接单人', takerPage],
      ] as const) {
        await test.step(`${who}刷新仲裁页，看到「仲裁组裁决支持接单人」、补偿和两位仲裁员署名的理由`, async () => {
          await reloadSignedIn(p);
          const result = p.getByTestId('arb-result');
          await expectOnPage(p, () => expect(result).toContainText('仲裁组裁决支持接单人'));
          await expect(result).toContainText(/支付补偿 \d+ 积分/);
          const members = p.getByTestId('arb-members');
          for (const [i, a] of [first, second].entries()) {
            const row = members.getByTestId('arb-member').filter({ hasText: a.nickname });
            await expect(row).toContainText('支持接单人');
            await expect(row).toContainText(`理由：${reasons[i]}`);
          }
        });
      }

      await test.step('接单人点仲裁页标题回到悬赏页，状态是「已完成」，有「查看仲裁」', async () => {
        await takerPage.getByRole('heading', { level: 1 }).getByRole('link').click();
        await expect(takerPage).toHaveURL(new RegExp(`${bountyPath}$`));
        await expect(bountyStatus(takerPage)).toHaveText('已完成');
        await expect(takerPage.getByTestId('arbitration-link')).toHaveText('查看仲裁');
      });
    } finally {
      await takerCtx.close();
    }
  });
});
