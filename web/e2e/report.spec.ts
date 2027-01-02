import { expect, test, type Page } from '@playwright/test';
import {
  buttonName,
  createClaimThroughPage,
  expectOnPage,
  needsBackend,
  newBrowserContext,
  registerByApi,
  reloadSignedIn,
  runToken,
  signIn,
  type TestUser,
} from './support';

const TICKET_ID = /编号 ([0-9A-HJKMNP-TV-Z]{26})/;

/**
 * Report path (FR-MD-1, FR-MD-3; B's features, C's pages): a reader reports a claim from its page (「举报这条说法」),
 * sees the ticket under 「我的工单」, and a second reader's report of the same claim joins that ticket (E16: one open
 * ticket per target), so each of them sees one ticket with the same id.
 *
 * The entry beside the claim title follows `ClaimDetail.allowed_actions` `report`, which the server does not list yet
 * (owner decision CI-C-021 (9): a2 makes it do so). Until then the entry is hidden and the test is skipped with that
 * reason instead of failing at a missing button; it runs by itself once the server lists `report`.
 */
test.describe('举报：从说法页举报，在「我的工单」看到进度，第二人举报合并进同一张工单', () => {
  needsBackend();

  test('两位读者举报同一条说法，各自在「我的工单」里看到同一张工单', async ({ page, browser }) => {
    const token = runToken();
    const title = `端到端测试举报 ${token} 某地出现大面积停电`;
    const creator = await registerByApi(page, 'creator');
    await test.step('发起人登录（接口注册后恢复会话）', () => signIn(page, creator));
    const claimPath = await createClaimThroughPage(page, { title, domain: '民生' });

    const first = await newBrowserContext(browser);
    const second = await newBrowserContext(browser);
    try {
      const firstPage = await first.newPage();
      const reporter1 = await registerByApi(firstPage, 'reporter');
      const ticketId = await reportClaim(
        firstPage,
        reporter1,
        claimPath,
        title,
        `第一位举报人的说明 ${token}`,
      );
      await seeOneTicket(firstPage, ticketId, '第一位举报人');

      const secondPage = await second.newPage();
      const reporter2 = await registerByApi(secondPage, 'reporter');
      const merged = await reportClaim(
        secondPage,
        reporter2,
        claimPath,
        title,
        `第二位举报人的说明 ${token}`,
      );
      await test.step('第二位举报人的举报合并进同一张工单（E16）', () => {
        expect(merged, 'the second report answers with the open ticket of the first').toBe(ticketId);
      });
      await seeOneTicket(secondPage, ticketId, '第二位举报人');

      await test.step('第一位举报人刷新「我的工单」，仍只有这一张工单', async () => {
        await reloadSignedIn(firstPage);
        await seeOneTicket(firstPage, ticketId, '第一位举报人');
      });
    } finally {
      await first.close();
      await second.close();
    }
  });
});

/** Signs in, opens the claim, 「举报这条说法」, picks 虚假或伪造证据, writes `detail`, submits; returns the ticket id. */
async function reportClaim(
  page: Page,
  user: TestUser,
  claimPath: string,
  title: string,
  detail: string,
): Promise<string> {
  // The last signed-in answer of getClaim this page received: its allowed_actions decide the entry.
  const detailPath = `/api/v1${claimPath}`;
  let actions: string[] | null = null;
  page.on('response', (r) => {
    if (r.request().method() !== 'GET' || r.status() !== 200) return;
    if (new URL(r.url()).pathname !== detailPath || !r.request().headers()['authorization']) return;
    r.json()
      .then((b: { allowed_actions?: string[] }) => {
        actions = b.allowed_actions ?? [];
      })
      .catch(() => undefined);
  });
  await test.step(`${user.nickname} 登录，打开这条说法`, async () => {
    await signIn(page, user, claimPath);
    await expectOnPage(page, () =>
      expect(page.getByRole('heading', { level: 1, name: title })).toBeVisible(),
    );
  });
  await expect
    .poll(() => actions, { message: 'a signed-in getClaim answer on the claim page' })
    .not.toBeNull();
  // Skip only when the server leaves `report` out; when it lists `report`, a missing entry is a failure.
  test.skip(
    !(actions as string[] | null)!.includes('report'),
    'CI-C-021 (9): the server does not list `report` in ClaimDetail.allowed_actions yet, so 「举报这条说法」 is hidden',
  );
  const entry = page.getByTestId('report-claim');
  await expectOnPage(page, () => expect(entry).toBeVisible());
  await test.step('点「举报这条说法」，打开举报页，举报对象是这条说法', async () => {
    await entry.click();
    await expect(page).toHaveURL(/\/reports\/new\?type=claim&id=[0-9A-HJKMNP-TV-Z]{26}$/);
    await expect(page.getByTestId('report-target')).toContainText(`说法：${title}`);
  });
  await test.step('选「虚假或伪造证据」，写具体说明，点「提交举报」', async () => {
    const form = page.getByTestId('report-form');
    await form.locator('label', { hasText: '虚假或伪造证据' }).click();
    await form.getByLabel('具体说明').fill(detail);
    await form.getByRole('button', { name: buttonName('提交举报') }).click();
  });
  let ticketId = '';
  await test.step('看到「举报已提交」和工单编号', async () => {
    const done = page.getByTestId('report-done');
    await expectOnPage(page, () => expect(done).toContainText('举报已提交'));
    const text = (await done.textContent()) ?? '';
    const m = TICKET_ID.exec(text);
    expect(m, `a ticket id in 「${text}」`).not.toBeNull();
    ticketId = m![1]!;
  });
  return ticketId;
}

/** From the success view: 「去审核中心查看进度」, then exactly one row of `ticketId` under 「我的工单」, a 举报. */
async function seeOneTicket(page: Page, ticketId: string, who: string): Promise<void> {
  await test.step(`${who}在「我的工单」里看到这张举报工单，只有一张`, async () => {
    const goTo = page.getByRole('button', { name: buttonName('去审核中心查看进度') });
    if (await goTo.isVisible()) await goTo.click();
    await expect(page).toHaveURL(/\/tickets$/);
    const rows = page
      .getByTestId('my-tickets')
      .locator(`[data-testid="ticket-row"][data-ticket-id="${ticketId}"]`);
    await expectOnPage(page, () => expect(rows).toHaveCount(1));
    await expect(rows.first()).toContainText('举报');
  });
}
