import { expect, test } from '@playwright/test';
import { buttonName, expectOnPage, needsBackend, newIdentity, userMenu, watchPage } from './support';

/**
 * Account path (FR-AC-1, FR-AC-7, FR-AC-8) through the forms only: register, the profile shows the nickname, log
 * out, log in, log out, and a login-only page then asks for the login.
 */
test.describe('账号：注册、主页、退出、登录、受保护页面', () => {
  needsBackend();

  test('新用户注册后看到自己的主页，退出再登录，退出后打开钱包页被要求登录', async ({ page }) => {
    const me = newIdentity('account');
    const banner = page.getByRole('banner');
    const form = page.getByRole('main').locator('form');
    watchPage(page);

    await test.step('打开首页，点右上角「注册」', async () => {
      await page.goto('/');
      await banner.getByRole('button', { name: buttonName('注册') }).click();
      await expect(page).toHaveURL(/\/register/);
    });

    await test.step('填写昵称、邮箱、密码，点「注册」', async () => {
      await form.getByLabel('昵称').fill(me.nickname);
      await form.getByLabel('邮箱').fill(me.email);
      await form.getByLabel('密码').fill(me.password);
      await form.getByRole('button', { name: buttonName('注册') }).click();
    });

    await test.step('注册后已登录：右上角显示昵称', async () => {
      await expectOnPage(page, async () => {
        await expect(page).not.toHaveURL(/\/register/);
        await expect(page.getByTestId('user-entry')).toContainText(me.nickname);
      });
    });

    await test.step('从用户菜单打开「我的主页」，标题是自己的昵称', async () => {
      await userMenu(page, '我的主页');
      await expect(page).toHaveURL(/\/users\/[0-9A-Z]{26}$/);
      await expect(page.getByRole('heading', { level: 1, name: me.nickname })).toBeVisible();
      await expect(page.getByRole('button', { name: '我发起的（仅自己可见）' })).toBeVisible();
    });

    await test.step('从用户菜单「退出登录」，右上角回到访客', async () => {
      await userMenu(page, '退出登录');
      await expectOnPage(page, () => expect(page.getByTestId('guest-entry')).toBeVisible());
      await expect(page.getByTestId('user-entry')).toHaveCount(0);
    });

    await test.step('点右上角「登录」，用邮箱和密码登录', async () => {
      await banner.getByRole('button', { name: buttonName('登录') }).click();
      await expect(page).toHaveURL(/\/login/);
      await form.getByLabel('邮箱或手机号').fill(me.email);
      await form.getByLabel('密码').fill(me.password);
      await form.getByRole('button', { name: buttonName('登录') }).click();
      await expectOnPage(page, () => expect(page.getByTestId('user-entry')).toContainText(me.nickname));
    });

    await test.step('再次「退出登录」', async () => {
      await userMenu(page, '退出登录');
      await expect(page.getByTestId('guest-entry')).toBeVisible();
    });

    await test.step('直接打开钱包页（需要登录），页面要求先登录，不显示钱包', async () => {
      await page.goto('/wallet');
      await expect(page.getByText('这个页面需要登录后才能查看。')).toBeVisible();
      await expect(page.getByText('完整功能请登录')).toBeVisible();
      await expect(page.getByText('积分流水')).toHaveCount(0);
    });
  });
});
