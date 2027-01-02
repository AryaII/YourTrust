import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { adminSession } from '../admin/client';
import { ADMIN_SESSION_KEY } from '../admin/adminSession';
import { ADMIN, adminTokenPair, rememberAdmin } from '../test/admins';
import { apiError, json, mockFetch, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

const LOGIN = 'POST /admin/api/v1/auth/login';
const VERIFY = 'POST /admin/api/v1/auth/verify-2fa';
const REFRESH = 'POST /admin/api/v1/auth/refresh';
const LOGOUT = 'POST /admin/api/v1/auth/logout';
const ME = 'GET /admin/api/v1/me';

beforeEach(resetAll);

function type(label: string, value: string) {
  fireEvent.change(screen.getByLabelText(label), { target: { value } });
}
const click = (name: RegExp) => fireEvent.click(screen.getByRole('button', { name }));
const location = () => screen.getByTestId('location').textContent;

function server(handlers: Record<string, Handler | Handler[]>) {
  return mockFetch({
    [ME]: (c) => (c.auth === null ? apiError(401, 'UNAUTHENTICATED', '请重新登录') : json(200, ADMIN)),
    ...handlers,
  });
}

async function step1(account = 'mod@example.com') {
  await screen.findByTestId('admin-step1');
  type('邮箱或手机号', `  ${account} `);
  type('密码', 'admin-pass-1'); // gitleaks:allow
  click(/下一步/);
  await screen.findByTestId('admin-step2');
}

function step2(code: string) {
  type('验证码', code);
  click(/登\s*录/);
}

describe('NFR-SEC admin sign-in, two steps (CI-A-035 (2), CI-A-038)', { timeout: 20_000 }, () => {
  it('trusted device: password, then the code; cookie mode; lands on ?redirect= with the menu from menus', async () => {
    const m = server({
      [LOGIN]: () => json(200, { challenge_id: 'ch-1', device_trusted: true }),
      [VERIFY]: () => json(200, adminTokenPair(1)),
    });
    renderApp('/admin/login?redirect=%2Fadmin%2Fcontent');
    await step1();
    expect(screen.getByTestId('device-trusted')).toHaveTextContent('这台设备已受信任');
    expect(screen.queryByTestId('trust-device')).toBeNull();
    step2('123456');
    await waitFor(() => expect(location()).toBe('/admin/content'));

    const login = m.to('POST', '/admin/api/v1/auth/login')[0]!;
    expect(login.body).toEqual({ account: 'mod@example.com', password: 'admin-pass-1' }); // gitleaks:allow
    expect(login.headers.get('X-YT-Client')).toBe('web');
    expect(login.credentials).toBe('same-origin');
    expect(login.auth).toBeNull();
    const verify = m.to('POST', '/admin/api/v1/auth/verify-2fa')[0]!;
    expect(verify.body).toEqual({ challenge_id: 'ch-1', code: '123456' });
    expect(verify.headers.get('X-YT-Client')).toBe('web');
    expect(verify.auth).toBeNull();

    // Only the admin id is kept; no token in web storage.
    expect(localStorage.getItem(ADMIN_SESSION_KEY)).toBe(ADMIN.id);
    expect(JSON.stringify({ ...localStorage })).not.toContain('admin-access');
    // The website's session is untouched.
    expect(localStorage.getItem('yt.session_user')).toBeNull();

    const menu = await screen.findByTestId('admin-menu');
    expect([...menu.querySelectorAll('.ant-menu-item')].map((e) => e.textContent)).toEqual([
      '工单',
      '内容管理',
      '仲裁调度',
    ]);
    expect(screen.getByTestId('admin-header')).toHaveTextContent('值班审核');
    expect(screen.getByTestId('admin-header')).toHaveTextContent('审核员');
    // adminMe is read with the admin access token, never the website's header.
    await waitFor(() => expect(m.to('GET', '/admin/api/v1/me')).toHaveLength(1));
    const me = m.to('GET', '/admin/api/v1/me')[0]!;
    expect(me.auth).toBe('Bearer admin-access-1');
    expect(me.headers.get('X-YT-Client')).toBeNull();
  });

  it('device not trusted: step 2 says so; without 「信任这台设备」 403 UNTRUSTED_DEVICE is explained; with it, a new code signs in', async () => {
    const m = server({
      [LOGIN]: () => json(200, { challenge_id: 'ch-2', device_trusted: false }),
      [VERIFY]: [() => apiError(403, 'UNTRUSTED_DEVICE', '设备未被信任'), () => json(200, adminTokenPair(2))],
    });
    renderApp('/admin/login');
    await step1();
    expect(screen.getByTestId('device-new')).toHaveTextContent('勾选「信任这台设备」才能登录');

    step2('111111');
    const note = await screen.findByTestId('untrusted-device');
    expect(note).toHaveTextContent('设备未被信任');
    expect(note).toHaveTextContent('后台只能在受信任的设备上登录');
    expect(m.to('POST', '/admin/api/v1/auth/verify-2fa')[0]!.body).toEqual({
      challenge_id: 'ch-2',
      code: '111111',
      trust_device: false,
    });
    expect(adminSession.getState().status).toBe('guest');
    await waitFor(() => expect((screen.getByLabelText('验证码') as HTMLInputElement).value).toBe(''));

    fireEvent.click(screen.getByRole('checkbox', { name: '信任这台设备' }));
    step2('222222');
    // No page of the menu is asked for: /admin goes to the first page of menus.
    await waitFor(() => expect(location()).toBe('/admin/tickets'));
    expect(m.to('POST', '/admin/api/v1/auth/verify-2fa')[1]!.body).toEqual({
      challenge_id: 'ch-2',
      code: '222222',
      trust_device: true,
    });
  });

  it('a wrong code shows the server message; an ended challenge (401 UNAUTHENTICATED) goes back to step 1', async () => {
    server({
      [LOGIN]: () => json(200, { challenge_id: 'ch-3', device_trusted: true }),
      [VERIFY]: [
        () => apiError(401, 'INVALID_CREDENTIALS', '验证码错误'),
        () => apiError(401, 'UNAUTHENTICATED', '请重新登录'),
      ],
    });
    renderApp('/admin/login');
    await step1();
    step2('000000');
    expect(await screen.findByTestId('form-alert')).toHaveTextContent('验证码错误');
    expect(screen.getByTestId('admin-step2')).toBeInTheDocument();

    step2('000001');
    await screen.findByTestId('admin-step1');
    expect(screen.getByTestId('form-alert')).toHaveTextContent('验证已失效，请重新输入账号和密码');
  });

  it('a code that is not 6 digits is not sent', async () => {
    const m = server({ [LOGIN]: () => json(200, { challenge_id: 'ch-4', device_trusted: true }) });
    renderApp('/admin/login');
    await step1();
    step2('12ab');
    expect(await screen.findByText('验证码是 6 位数字')).toBeInTheDocument();
    expect(m.to('POST', '/admin/api/v1/auth/verify-2fa')).toHaveLength(0);
  });

  it.each([
    [401, 'INVALID_CREDENTIALS', '账号或密码错误'],
    [429, 'LOGIN_LOCKED', '登录失败次数过多，账号已锁定 15 分钟'],
    [403, 'ACCOUNT_BANNED', '账号已被封禁'],
  ])('step 1 %i %s shows the server message and stays on step 1', async (status, code, message) => {
    server({ [LOGIN]: () => apiError(status, code, message) });
    renderApp('/admin/login');
    await screen.findByTestId('admin-step1');
    type('邮箱或手机号', 'x@example.com');
    type('密码', 'whatever-1'); // gitleaks:allow
    click(/下一步/);
    expect(await screen.findByTestId('form-alert')).toHaveTextContent(message);
    expect(screen.getByTestId('admin-step1')).toBeInTheDocument();
  });
});

describe('NFR-SEC admin console session and navigation (CI-A-035 (2), (3))', { timeout: 20_000 }, () => {
  it('a guest opening a console page goes to the login page with ?redirect=, and no admin call is sent', async () => {
    const m = server({});
    renderApp('/admin/tickets');
    await screen.findByTestId('admin-step1');
    expect(location()).toBe('/admin/login?redirect=%2Fadmin%2Ftickets');
    expect(m.calls.filter((c) => c.path.startsWith('/admin/'))).toHaveLength(0);
  });

  it('a reload refreshes from the cookie (empty refresh_token, X-YT-Client web); the menu follows adminMe', async () => {
    const m = server({
      [REFRESH]: () => json(200, adminTokenPair(3)),
      [ME]: () => json(200, { ...ADMIN, roles: ['moderator', 'finance'], menus: ['tickets', 'ledger'] }),
    });
    rememberAdmin();
    renderApp('/admin/tickets');
    await screen.findByTestId('admin-layout');
    const refresh = m.to('POST', '/admin/api/v1/auth/refresh')[0]!;
    expect(refresh.body).toEqual({ refresh_token: '' });
    expect(refresh.headers.get('X-YT-Client')).toBe('web');
    expect(refresh.credentials).toBe('same-origin');
    expect(refresh.auth).toBeNull();
    await waitFor(() =>
      expect(
        [...screen.getByTestId('admin-menu').querySelectorAll('.ant-menu-item')].map((e) => e.textContent),
      ).toEqual(['工单', '对账与调账']),
    );
    expect(screen.getByTestId('admin-header')).toHaveTextContent('财务');
  });

  it("a console page outside the admin's menus shows 403; the menu link opens a page it has", async () => {
    server({ [REFRESH]: () => json(200, adminTokenPair(4)) });
    rememberAdmin();
    renderApp('/admin/config');
    expect(await screen.findByTestId('admin-no-access')).toHaveTextContent('你的角色不能使用这个页面');
    fireEvent.click(within(screen.getByTestId('admin-menu')).getByText('内容管理'));
    await waitFor(() => expect(location()).toBe('/admin/content'));
    expect(screen.queryByTestId('admin-no-access')).toBeNull();
  });

  it('a refused refresh (the 8 hours are over) shows the login page with 「后台登录已过期」', async () => {
    server({ [REFRESH]: () => apiError(401, 'UNAUTHENTICATED', '请重新登录') });
    rememberAdmin();
    renderApp('/admin/tickets');
    expect(await screen.findByTestId('admin-notice')).toHaveTextContent('后台登录已过期，请重新登录');
    expect(localStorage.getItem(ADMIN_SESSION_KEY)).toBeNull();
  });

  it('a refresh refused with 403 ACCOUNT_BANNED shows 「账号已被封禁」 on the login page', async () => {
    server({ [REFRESH]: () => apiError(403, 'ACCOUNT_BANNED', '账号已被封禁') });
    rememberAdmin();
    renderApp('/admin/tickets');
    expect(await screen.findByTestId('admin-notice')).toHaveTextContent('账号已被封禁');
    expect(localStorage.getItem(ADMIN_SESSION_KEY)).toBeNull();
  });

  it('an expired access token while refresh answers 503: the admin stays signed in (the cookie still holds)', async () => {
    let now = Date.now();
    const realNow = Date.now;
    Date.now = () => now;
    try {
      const m = server({
        [REFRESH]: [
          () => json(200, adminTokenPair(8)),
          () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用'),
        ],
        [ME]: (c) =>
          c.auth === 'Bearer admin-access-8' && now < expiresAt
            ? json(200, ADMIN)
            : apiError(401, 'UNAUTHENTICATED', '请重新登录'),
      });
      const expiresAt = now + 900_000;
      rememberAdmin();
      const view = renderApp('/admin/tickets');
      await screen.findByTestId('admin-layout');
      await waitFor(() => expect(m.to('GET', '/admin/api/v1/me')).toHaveLength(1));
      // 16 minutes later the token has expired and refresh is down; a new adminMe read fails with 401.
      now += 16 * 60_000;
      view.unmount();
      renderApp('/admin/content');
      await waitFor(() => expect(m.to('POST', '/admin/api/v1/auth/refresh').length).toBeGreaterThan(1));
      await screen.findByTestId('admin-layout');
      expect(screen.queryByTestId('admin-notice')).toBeNull();
      expect(localStorage.getItem(ADMIN_SESSION_KEY)).toBe(ADMIN.id);
    } finally {
      Date.now = realNow;
    }
  });

  it("another tab signs in as another admin: this tab follows, with that admin's menu", async () => {
    const OTHER = {
      ...ADMIN,
      id: '01HZ8K3M5Q7R9T1V3X5Z7B9B2B',
      nickname: '财务小李',
      roles: ['finance' as const],
      menus: ['ledger'],
    };
    const m = server({
      [REFRESH]: [() => json(200, adminTokenPair(9)), () => json(200, adminTokenPair(10, OTHER))],
      [ME]: (c) => json(200, c.auth === 'Bearer admin-access-10' ? OTHER : ADMIN),
    });
    rememberAdmin();
    renderApp('/admin/tickets');
    await screen.findByTestId('admin-layout');
    localStorage.setItem(ADMIN_SESSION_KEY, OTHER.id);
    adminSession.syncFromStorage(ADMIN_SESSION_KEY);
    await waitFor(() => expect(screen.getByTestId('admin-header')).toHaveTextContent('财务小李'));
    expect(screen.getByTestId('admin-no-access')).toBeInTheDocument();
    await waitFor(() =>
      expect(m.to('GET', '/admin/api/v1/me').some((c) => c.auth === 'Bearer admin-access-10')).toBe(true),
    );
  });

  it('adminMe 403 FORBIDDEN (no admin role left) signs out', async () => {
    server({
      [REFRESH]: () => json(200, adminTokenPair(5)),
      [ME]: () => apiError(403, 'FORBIDDEN', '没有权限'),
    });
    rememberAdmin();
    renderApp('/admin/tickets');
    expect(await screen.findByTestId('admin-notice')).toHaveTextContent('这个账号已没有后台角色');
    expect(localStorage.getItem(ADMIN_SESSION_KEY)).toBeNull();
  });

  it('退出登录 revokes with the admin token in cookie mode and goes back to the login page', async () => {
    const m = server({
      [REFRESH]: () => json(200, adminTokenPair(6)),
      [LOGOUT]: () => json(200, { ok: true }),
    });
    rememberAdmin();
    renderApp('/admin/tickets');
    fireEvent.click(await screen.findByTestId('admin-logout'));
    await screen.findByTestId('admin-step1');
    const logout = m.to('POST', '/admin/api/v1/auth/logout')[0]!;
    expect(logout.auth).toBe('Bearer admin-access-6');
    expect(logout.headers.get('X-YT-Client')).toBe('web');
    expect(logout.body).toEqual({ refresh_token: '' });
    expect(localStorage.getItem(ADMIN_SESSION_KEY)).toBeNull();
    expect(screen.queryByTestId('admin-notice')).toBeNull();
  });

  it('an admin already signed in who opens /admin/login goes to the console', async () => {
    server({ [REFRESH]: () => json(200, adminTokenPair(7)) });
    rememberAdmin();
    renderApp('/admin/login?redirect=%2Fadmin%2Farbitrations');
    await waitFor(() => expect(location()).toBe('/admin/arbitrations'));
  });
});
