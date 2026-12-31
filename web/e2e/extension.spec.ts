import { readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { chromium, expect, test, type BrowserContext, type Response } from '@playwright/test';
import { createClaimThroughPage, needsBackend, registerByApi, runToken, signIn } from './support';

/** The unpacked build of `extension/` (`npm run build` there). */
const EXT_DIR = resolve(dirname(fileURLToPath(import.meta.url)), '../../extension/dist');

/** The command that builds the extension for the system of `make up` (the API origin the manifest grants). */
const BUILD =
  '(cd extension && VITE_API_BASE_URL=https://localhost:8443 VITE_WEB_BASE_URL=https://localhost:8443 npm run build)';

/**
 * The origin the extension may call and read: the manifest's only host permission (CI-C-006 (1)), the Nginx of
 * `make up` (`https://localhost:8443`). The page the panel reads must be on it too: opened from a test, the panel has
 * no `activeTab` grant (that comes only from a click on the toolbar icon), so it reads the tab through this host
 * permission.
 */
function extensionOrigin(): string {
  let manifest: { host_permissions?: unknown };
  try {
    manifest = JSON.parse(readFileSync(resolve(EXT_DIR, 'manifest.json'), 'utf8')) as typeof manifest;
  } catch {
    throw new Error(`no extension build in ${EXT_DIR}. At the root of the clone run: ${BUILD}`);
  }
  const first = Array.isArray(manifest.host_permissions) ? manifest.host_permissions[0] : undefined;
  if (typeof first !== 'string' || !first.endsWith('/*'))
    throw new Error(`${EXT_DIR}/manifest.json has no host permission to read the site with`);
  return new URL(first.slice(0, -2)).origin;
}

/**
 * Chromium with the unpacked extension. Extensions need a persistent context; headless they need the new headless
 * mode, which Playwright 1.49 gives with `channel: 'chromium'` (the full Chromium of the Playwright image, not the
 * headless shell). The dev certificate of Nginx is self-signed, also for the panel's own requests.
 */
async function launchWithExtension(): Promise<BrowserContext> {
  return chromium.launchPersistentContext('', {
    channel: 'chromium',
    headless: true,
    ignoreHTTPSErrors: true,
    locale: 'zh-CN',
    args: [
      `--disable-extensions-except=${EXT_DIR}`,
      `--load-extension=${EXT_DIR}`,
      '--ignore-certificate-errors',
    ],
  });
}

/**
 * Extension side panel (FR-PL-1, FR-PL-2; deferred row 60): a user starts a verification on the site with the
 * address of a page of the site as its source; Chromium loads the unpacked build of `extension/`; the side panel,
 * opened while that page is the active tab, reads it, calls `lookupClaims` on the system of `make up` and shows the
 * claim under 「已匹配说法」.
 *
 * How the panel is opened: Playwright cannot click the browser's toolbar icon, and `chrome.sidePanel.open` needs that
 * click (a user gesture). So the panel's own page, `chrome-extension://<id>/sidepanel.html`, is opened in a second tab
 * of the same window, the site's tab is brought to the front, and the panel page is loaded again: on load the panel
 * reads the active tab of its window, as it does in the side panel. Its first load, while it is the active tab
 * itself, shows 「当前页面不支持查询」, which the spec checks too (E23).
 *
 * Needs the build above: `extension/dist` built with `VITE_API_BASE_URL=https://localhost:8443`, and the browser must
 * reach that address (the Playwright container on the host network).
 */
test.describe('插件侧边栏：加载未打包的插件，打开侧边栏，查到网页关联的说法', () => {
  needsBackend();

  test('在网站上用本站网页的网址发起核实；插件侧边栏打开这个网页时显示「已匹配说法」和这条说法', async ({
    page,
  }) => {
    // One registration that may wait out Nginx's `Retry-After: 60` up to 4 times.
    test.setTimeout(600_000);
    const origin = extensionOrigin();
    const token = runToken();
    const title = `插件测试 ${token} 某市地铁票价下月上调`;
    const pageUrl = `${origin}/rules?e2e=${token}`;

    const creator = await registerByApi(page, 'extuser');
    await test.step('用户登录（接口注册后恢复会话）', () => signIn(page, creator));
    await createClaimThroughPage(page, { title, domain: '民生', sourceUrl: pageUrl });

    const ctx = await test.step('启动带未打包插件的 Chromium，等插件的后台脚本启动', async () => {
      const c = await launchWithExtension();
      try {
        if (c.serviceWorkers().length === 0) await c.waitForEvent('serviceworker', { timeout: 15_000 });
      } catch {
        await c.close();
        throw new Error(
          `the extension in ${EXT_DIR} did not start (no service worker within 15 s): ` +
            'this Chromium may not load extensions headless (channel chromium, Playwright 1.49)',
        );
      }
      return c;
    });
    try {
      const extensionId = new URL(ctx.serviceWorkers()[0]!.url()).host;
      const site = ctx.pages()[0] ?? (await ctx.newPage());

      await test.step('在这个浏览器里打开发起核实时填的本站网页（社区规则）', async () => {
        await site.goto(pageUrl);
        await expect(site.getByRole('heading', { level: 1 })).toBeVisible();
      });

      const panel = await ctx.newPage();
      await test.step('打开插件侧边栏的页面；它自己是当前标签页时显示「当前页面不支持查询」', async () => {
        await panel.goto(`chrome-extension://${extensionId}/sidepanel.html`);
        await expect(panel.getByText('当前页面不支持查询')).toBeVisible();
      });

      await test.step('切回本站网页，侧边栏重新加载：读这个网页并查询，显示「已匹配说法」和这条说法', async () => {
        const lookup = panel.waitForResponse(
          (r: Response) => r.request().method() === 'POST' && r.url().endsWith('/api/v1/claims/lookup'),
        );
        await site.bringToFront();
        await panel.reload();
        const res = await lookup;
        expect(
          new URL(res.url()).origin,
          `the extension calls ${new URL(res.url()).origin}; build it for the system: ${BUILD}`,
        ).toBe(origin);
        expect(res.status()).toBe(200);
        expect(((await res.json()) as { result_type: string }).result_type).toBe('exact');
        await expect(panel.getByText('已匹配说法')).toBeVisible();
        await expect(panel.getByText(title).first()).toBeVisible();
      });
    } finally {
      await ctx.close();
    }
  });
});
