import { expect, test } from '@playwright/test';
import {
  expectOnPage,
  needsBackend,
  registerByApi,
  runToken,
  signIn,
  topUpThroughPages,
  userMenu,
} from './support';

/** A 1×1 PNG, the smallest image the certification upload accepts (image/png). */
const PNG_1X1 = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==', // gitleaks:allow
  'base64',
);

/**
 * Shop (FR-AC-4) and certification (FR-AC-2, CI-B-030) paths. Two tests, each with its own user. The shop items come
 * from the platform's configuration (migration 0002), so the test takes whichever item is listed first and reads its
 * name from the page.
 */
test.describe('积分商城与认证申请', () => {
  needsBackend();

  test('充值后兑换一件商品，在「兑换记录」里看到这笔订单', async ({ page }) => {
    const user = await registerByApi(page, 'shopper');
    await test.step('用户登录（接口注册后恢复会话）', () => signIn(page, user));
    await topUpThroughPages(page);

    await test.step('从用户菜单打开「我的主页」→「积分商城」', async () => {
      await userMenu(page, '我的主页');
      await page.getByRole('button', { name: '积分商城（仅自己可见）' }).click();
      await expect(page.getByTestId('shop-available')).toHaveText('1000');
      await expect(page.getByTestId('shop-orders-empty')).toHaveText('还没有兑换过商品。');
    });

    let itemName = '';
    await test.step('在第一件商品上点「兑换」', async () => {
      const buy = page.getByRole('button', { name: /^兑换「.+」$/ }).first();
      const label = (await buy.getAttribute('aria-label')) ?? '';
      itemName = label.replace(/^兑换「/, '').replace(/」$/, '');
      expect(itemName, 'the first shop item has a name').not.toBe('');
      await buy.click();
      await expectOnPage(page, () =>
        expect(page.getByTestId('shop-note')).toContainText(`已兑换「${itemName}」`),
      );
    });

    await test.step('「兑换记录」里出现这笔订单，可用积分减少', async () => {
      await expect(page.getByTestId('shop-order').first()).toContainText(`兑换「${itemName}」`);
      await expect(page.getByTestId('shop-available')).not.toHaveText('1000');
    });
  });

  test('提交一份带图片的实名认证申请；再提交一份相同的，提示已有相同的申请', async ({ page }) => {
    const user = await registerByApi(page, 'certify');
    const detail = `端到端测试 ${runToken()}`;
    const form = page.getByTestId('certification-form');

    await test.step('用户登录（接口注册后恢复会话）', () => signIn(page, user));

    await test.step('从用户菜单打开「认证申请」', async () => {
      await userMenu(page, '认证申请');
      await expect(page.getByRole('heading', { name: '认证申请' })).toBeVisible();
      await expect(page.getByText('还没有提交过申请')).toBeVisible();
    });

    const fillAndSubmit = async () => {
      await expect(form.getByRole('radio', { name: '实名认证' })).toBeChecked();
      await form.getByLabel('真实姓名和证明材料说明（可选）').fill(detail);
      const chooser = page.waitForEvent('filechooser');
      await form.getByRole('button', { name: '选择文件' }).click();
      await (await chooser).setFiles({ name: 'id-card.png', mimeType: 'image/png', buffer: PNG_1X1 });
      await expect(form.getByText('id-card.png')).toBeVisible();
      await form.getByRole('button', { name: '提交申请' }).click();
    };

    await test.step('类型保持「实名认证」，填写说明，上传一张图片，点「提交申请」', async () => {
      await fillAndSubmit();
      await expectOnPage(page, () =>
        expect(page.getByRole('status').filter({ hasText: '已提交，审核结果会发到通知中心' })).toBeVisible(),
      );
    });

    await test.step('「我的申请」里出现这份申请，状态「审核中」', async () => {
      const row = page.getByTestId('certification-row').first();
      await expect(row).toContainText('实名认证');
      await expect(row).toContainText('审核中');
    });

    await test.step('再提交一份相同的申请（同类型、再传一张图），提示「你已有相同的认证申请或认证」，填写的内容保留', async () => {
      await fillAndSubmit();
      await expectOnPage(page, () =>
        expect(page.getByTestId('certification-alert')).toContainText('你已有相同的认证申请或认证'),
      );
      await expect(form.getByLabel('真实姓名和证明材料说明（可选）')).toHaveValue(detail);
      await expect(page.getByTestId('certification-row')).toHaveCount(1);
    });
  });
});
