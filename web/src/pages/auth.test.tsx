import { fireEvent, screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { session } from '../api/client';
import { SESSION_USER_KEY } from '../auth/session';
import { rememberSession } from '../test/users';
import { USER, apiError, json, mockFetch, tokenPair } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

function type(label: string, value: string) {
  fireEvent.change(screen.getByLabelText(label), { target: { value } });
}

function submit(name: '登录' | '注册') {
  const btn = screen.getAllByRole('button', { name: new RegExp(name.split('').join('\\s*')) }).at(-1)!;
  fireEvent.click(btn);
}

const location = () => screen.getByTestId('location').textContent;

beforeEach(resetAll);

/** Everything the page keeps in web storage, as one string: a refresh token must never be in it (CI-O-012 (2)). */
function webStorage(): string {
  const all: string[] = [];
  for (const s of [localStorage, sessionStorage]) {
    for (let i = 0; i < s.length; i++) all.push(`${s.key(i)}=${s.getItem(s.key(i)!)}`);
  }
  return all.join('\n');
}

describe('FR-AC-1 login page', () => {
  it('signs in and goes back to the page in ?redirect=', async () => {
    const m = mockFetch({ 'POST /api/v1/auth/login': () => json(200, tokenPair(1)) });
    renderApp('/login?redirect=%2Fsettings');
    await screen.findByLabelText('邮箱或手机号');
    type('邮箱或手机号', '  a@example.com ');
    type('密码', 'abcd1234'); // gitleaks:allow
    submit('登录');
    await waitFor(() => expect(location()).toBe('/settings'));
    expect(m.to('POST', '/api/v1/auth/login')[0]!.body).toEqual({
      account: 'a@example.com',
      password: 'abcd1234', // gitleaks:allow
    });
    const call = m.to('POST', '/api/v1/auth/login')[0]!;
    expect(call.headers.get('X-YT-Client')).toBe('web');
    expect(call.credentials).toBe('same-origin');
    expect(call.auth).toBeNull();
    // Even if a server put a token in the body, the page keeps only the user id.
    expect(localStorage.getItem(SESSION_USER_KEY)).toBe(USER.id);
    expect(webStorage()).not.toContain('refresh-1');
    expect(await screen.findByTestId('user-entry')).toHaveTextContent('小明');
  });

  it('INVALID_CREDENTIALS shows the server message and stays on the page', async () => {
    mockFetch({ 'POST /api/v1/auth/login': () => apiError(401, 'INVALID_CREDENTIALS', '账号或密码错误') });
    renderApp('/login');
    await screen.findByLabelText('邮箱或手机号');
    type('邮箱或手机号', 'a@example.com');
    type('密码', 'wrongpass1'); // gitleaks:allow
    submit('登录');
    expect(await screen.findByTestId('form-alert')).toHaveTextContent('账号或密码错误');
    expect(location()).toBe('/login');
    expect(session.getState().status).toBe('guest');
  });

  it('E40 LOGIN_LOCKED shows the lock', async () => {
    mockFetch({
      'POST /api/v1/auth/login': () => apiError(429, 'LOGIN_LOCKED', '登录失败次数过多，账号已锁定'),
    });
    renderApp('/login');
    await screen.findByLabelText('邮箱或手机号');
    type('邮箱或手机号', 'a@example.com');
    type('密码', 'wrongpass1'); // gitleaks:allow
    submit('登录');
    expect(await screen.findByTestId('form-alert')).toHaveTextContent('登录失败次数过多，账号已锁定');
  });

  it('E40 Retry-After is shown in minutes', async () => {
    mockFetch({
      'POST /api/v1/auth/login': () =>
        json(
          429,
          { code: 'LOGIN_LOCKED', message: '登录失败次数过多，账号已锁定', request_id: 'r' },
          { 'Retry-After': '900' },
        ),
    });
    renderApp('/login');
    await screen.findByLabelText('邮箱或手机号');
    type('邮箱或手机号', 'a@example.com');
    type('密码', 'wrongpass1'); // gitleaks:allow
    submit('登录');
    expect(await screen.findByTestId('form-alert')).toHaveTextContent('请 15 分钟后再试');
  });

  it('E41 ACCOUNT_BANNED shows 账号已被封禁 and does not sign in', async () => {
    mockFetch({ 'POST /api/v1/auth/login': () => apiError(403, 'ACCOUNT_BANNED', '账号已被封禁') });
    renderApp('/login');
    await screen.findByLabelText('邮箱或手机号');
    type('邮箱或手机号', '13800138000');
    type('密码', 'abcd1234'); // gitleaks:allow
    submit('登录');
    expect(await screen.findByTestId('form-alert')).toHaveTextContent('账号已被封禁');
    expect(localStorage.getItem(SESSION_USER_KEY)).toBeNull();
  });

  it('a network failure shows a retry hint', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => {
        throw new TypeError('Failed to fetch');
      }),
    );
    renderApp('/login');
    await screen.findByLabelText('邮箱或手机号');
    type('邮箱或手机号', 'a@example.com');
    type('密码', 'abcd1234'); // gitleaks:allow
    submit('登录');
    expect(await screen.findByTestId('form-alert')).toHaveTextContent('网络连接失败');
  });

  it('does not follow a redirect to another site', async () => {
    mockFetch({ 'POST /api/v1/auth/login': () => json(200, tokenPair(1)) });
    renderApp('/login?redirect=%2F%2Fevil.example');
    await screen.findByLabelText('邮箱或手机号');
    type('邮箱或手机号', 'a@example.com');
    type('密码', 'abcd1234'); // gitleaks:allow
    submit('登录');
    await waitFor(() => expect(location()).toBe('/'));
  });
});

describe('FR-AC-1 register page', () => {
  it('registers with channel web, omits the empty contact field, signs in and goes back', async () => {
    const m = mockFetch({ 'POST /api/v1/auth/register': () => json(201, tokenPair(1)) });
    renderApp('/register?redirect=%2Fclaims%2F01HZ8K3M5Q7R9T1V3X5Z7B9D2F');
    await screen.findByLabelText('昵称');
    type('昵称', '小明');
    type('邮箱', 'a@example.com');
    type('密码', 'abcd1234'); // gitleaks:allow
    submit('注册');
    await waitFor(() => expect(location()).toBe('/claims/01HZ8K3M5Q7R9T1V3X5Z7B9D2F'));
    expect(m.to('POST', '/api/v1/auth/register')[0]!.body).toEqual({
      nickname: '小明',
      email: 'a@example.com',
      password: 'abcd1234', // gitleaks:allow
      channel: 'web',
    });
    expect(session.getState().status).toBe('user');
    expect(m.to('POST', '/api/v1/auth/register')[0]!.headers.get('X-YT-Client')).toBe('web');
    expect(localStorage.getItem(SESSION_USER_KEY)).toBe(USER.id);
    expect(webStorage()).not.toContain('refresh-1');
  });

  it('E39 invalid fields are shown next to the field and nothing is sent', async () => {
    const m = mockFetch({ 'POST /api/v1/auth/register': () => json(201, tokenPair(1)) });
    renderApp('/register');
    await screen.findByLabelText('昵称');
    type('昵称', '小 明');
    type('手机号', '123');
    type('密码', 'abcdefgh');
    submit('注册');
    expect(await screen.findByText('昵称不能包含空格')).toBeInTheDocument();
    expect(await screen.findByText('请输入 11 位大陆手机号')).toBeInTheDocument();
    expect(await screen.findByText('密码须同时包含字母和数字')).toBeInTheDocument();
    expect(m.calls).toHaveLength(0);
  });

  it('E39 neither email nor phone: at least one is required', async () => {
    const m = mockFetch({});
    renderApp('/register');
    await screen.findByLabelText('昵称');
    type('昵称', '小明');
    type('密码', 'abcd1234'); // gitleaks:allow
    submit('注册');
    expect((await screen.findAllByText('邮箱和手机号至少填写一个')).length).toBeGreaterThan(0);
    expect(m.calls).toHaveLength(0);
  });

  it('E37 EMAIL_TAKEN is shown on the email field and no account is signed in', async () => {
    mockFetch({ 'POST /api/v1/auth/register': () => apiError(409, 'EMAIL_TAKEN', '该邮箱已注册') });
    renderApp('/register');
    await screen.findByLabelText('昵称');
    type('昵称', '小明');
    type('邮箱', 'a@example.com');
    type('密码', 'abcd1234'); // gitleaks:allow
    submit('注册');
    expect(await screen.findByText('该邮箱已注册')).toBeInTheDocument();
    expect(screen.queryByTestId('form-alert')).toBeNull();
    expect(session.getState().status).toBe('guest');
  });

  it('E37 PHONE_TAKEN is shown on the phone field', async () => {
    mockFetch({ 'POST /api/v1/auth/register': () => apiError(409, 'PHONE_TAKEN', '该手机号已注册') });
    renderApp('/register');
    await screen.findByLabelText('昵称');
    type('昵称', '小明');
    type('手机号', '13800138000');
    type('密码', 'abcd1234'); // gitleaks:allow
    submit('注册');
    expect(await screen.findByText('该手机号已注册')).toBeInTheDocument();
  });

  it('E38 NICKNAME_TAKEN asks for another nickname', async () => {
    mockFetch({
      'POST /api/v1/auth/register': () => apiError(409, 'NICKNAME_TAKEN', '昵称已被使用，请换一个'),
    });
    renderApp('/register');
    await screen.findByLabelText('昵称');
    type('昵称', '小明');
    type('邮箱', 'a@example.com');
    type('密码', 'abcd1234'); // gitleaks:allow
    submit('注册');
    expect(await screen.findByText('昵称已被使用，请换一个')).toBeInTheDocument();
  });

  it('E39 server VALIDATION_FAILED fields land on their fields', async () => {
    mockFetch({
      'POST /api/v1/auth/register': () =>
        apiError(400, 'VALIDATION_FAILED', '参数不合法', {
          details: { fields: [{ field: 'email', rule: 'email', message: '邮箱格式不正确（服务器）' }] },
        }),
    });
    renderApp('/register');
    await screen.findByLabelText('昵称');
    type('昵称', '小明');
    type('邮箱', 'a@example.com');
    type('密码', 'abcd1234'); // gitleaks:allow
    submit('注册');
    expect(await screen.findByText('邮箱格式不正确（服务器）')).toBeInTheDocument();
  });
});

describe('FR-AC-1 session in the shell', () => {
  it('CI-O-012 restores the user after a reload from the cookie, and stores no token', async () => {
    rememberSession();
    const m = mockFetch({ 'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)) });
    renderApp('/');
    expect(await screen.findByTestId('user-entry')).toHaveTextContent('小明');
    expect(screen.queryByTestId('guest-entry')).toBeNull();
    const call = m.to('POST', '/api/v1/auth/refresh')[0]!;
    expect(call.body).toEqual({ refresh_token: '' });
    expect(call.headers.get('X-YT-Client')).toBe('web');
    expect(call.credentials).toBe('same-origin');
    expect(webStorage()).not.toContain('refresh-2');
  });

  it('CI-O-012 a refresh token left by an older version signs the user out with 登录已过期 and sends nothing', async () => {
    localStorage.setItem('yt.refresh_token', 'refresh-old'); // gitleaks:allow
    rememberSession();
    const m = mockFetch({});
    renderApp('/');
    expect(await screen.findByTestId('guest-entry')).toBeInTheDocument();
    expect(await screen.findByText('登录已过期，请重新登录')).toBeInTheDocument();
    expect(localStorage.getItem('yt.refresh_token')).toBeNull();
    expect(localStorage.getItem(SESSION_USER_KEY)).toBeNull();
    expect(m.calls.filter((c) => c.path.startsWith('/api/v1/auth/'))).toEqual([]);
  });

  it('logout from the user menu returns to guest', async () => {
    rememberSession();
    const m = mockFetch({
      'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
      'POST /api/v1/auth/logout': () => json(200, { ok: true }),
    });
    renderApp('/');
    fireEvent.mouseEnter(await screen.findByTestId('user-entry'));
    fireEvent.click(await screen.findByText('退出登录'));
    expect(await screen.findByTestId('guest-entry')).toBeInTheDocument();
    const call = m.to('POST', '/api/v1/auth/logout')[0]!;
    expect(call.body).toEqual({ refresh_token: '' });
    expect(call.headers.get('X-YT-Client')).toBe('web');
    expect(localStorage.getItem(SESSION_USER_KEY)).toBeNull();
  });

  it('FR-AC-7 「我的主页」 in the user menu opens the own profile', async () => {
    rememberSession();
    mockFetch({ 'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)) });
    renderApp('/');
    fireEvent.mouseEnter(await screen.findByTestId('user-entry'));
    fireEvent.click(await screen.findByText('我的主页'));
    await waitFor(() => expect(location()).toBe(`/users/${USER.id}`));
  });

  it('logout from the own profile page opens no login prompt (first host run of web/e2e)', async () => {
    rememberSession();
    // As the server does: the signed-in user's own routes answer 401 LOGIN_REQUIRED without a token.
    const own =
      (body: unknown): Parameters<typeof mockFetch>[0][string] =>
      (c) =>
        c.auth ? json(200, body) : apiError(401, 'LOGIN_REQUIRED', '请先登录');
    const m = mockFetch({
      'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
      'POST /api/v1/auth/logout': () => json(200, { ok: true }),
      'POST /api/v1/events': () => json(202, { accepted: 1 }),
      [`GET /api/v1/users/${USER.id}`]: () =>
        json(200, {
          id: USER.id,
          nickname: USER.nickname,
          reputation: [],
          claims_count: 0,
          evidences_count: 0,
          certifications: [],
        }),
      'GET /api/v1/me': own({ ...USER, unread_notifications: 0 }),
      'GET /api/v1/arbitrations': own({ items: [], page: 1, page_size: 1, total: 0, has_more: false }),
    });
    renderApp(`/users/${USER.id}`);
    expect(await screen.findByRole('heading', { level: 1, name: USER.nickname })).toBeInTheDocument();
    fireEvent.mouseEnter(screen.getByTestId('user-entry'));
    fireEvent.click(await screen.findByText('退出登录'));
    await waitFor(() => expect(location()).toBe('/'));
    expect(await screen.findByTestId('guest-entry')).toBeInTheDocument();
    // Let any request the logout started come back before looking for the prompt.
    await waitFor(() => expect(m.to('POST', '/api/v1/auth/logout')).toHaveLength(1));
    await new Promise((r) => setTimeout(r, 50));
    const ownCalls = m.calls.filter((c) => c.path === '/api/v1/me' || c.path === '/api/v1/arbitrations');
    expect(screen.queryByText('完整功能请登录')).toBeNull();
    expect(ownCalls.filter((c) => !c.auth)).toEqual([]);
  });

  it('a signed-in user who opens /login is sent on to the target', async () => {
    rememberSession();
    mockFetch({ 'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)) });
    renderApp('/login?redirect=%2Fwallet');
    await waitFor(() => expect(location()).toBe('/wallet'));
  });
});
