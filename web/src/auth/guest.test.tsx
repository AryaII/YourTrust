import { act, fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { api } from '../api/client';
import { ANON_ID_KEY, getAnonId, guestShortId, isUuidV4 } from '../lib/anonId';
import { trackLoginPrompted } from '../lib/telemetry';
import { memoryStore } from '../lib/storage';
import { apiError, json, mockFetch, tokenPair, type Call } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';
import { REFRESH_TOKEN_KEY } from './session';

const ANON = '3fa91c2e-1b4d-4c8e-9f00-0123456789ab';

function loginPrompts(calls: Call[]) {
  return calls
    .filter((c) => c.method === 'POST' && c.path === '/api/v1/events')
    .flatMap((c) => (c.body as { events: Record<string, unknown>[] }).events)
    .filter((e) => e.event_name === 'login_prompted');
}

beforeEach(() => {
  resetAll();
  localStorage.setItem(ANON_ID_KEY, ANON);
});

describe('FR-AC-8 guest mode', () => {
  it('the personal entry shows 访客 + the first 6 characters of anon_id, and no points or reputation', async () => {
    const m = mockFetch({});
    renderApp('/');
    const entry = await screen.findByTestId('guest-entry');
    expect(entry).toHaveTextContent('访客 3fa91c');
    expect(screen.queryByText(/积分|信誉/)).toBeNull();
    expect(screen.queryByTestId('user-entry')).toBeNull();
    // A guest is local only: nothing asks the server who the visitor is.
    expect(m.calls.filter((c) => c.path.startsWith('/api/v1/auth') || c.path === '/api/v1/me')).toHaveLength(
      0,
    );
  });

  it('clicking the personal entry opens the login prompt and records login_prompted(profile)', async () => {
    const m = mockFetch({ 'POST /api/v1/events': () => json(202, { accepted: 1 }) });
    renderApp('/');
    fireEvent.click(await screen.findByTestId('guest-entry'));
    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByText('完整功能请登录')).toBeInTheDocument();
    expect(within(dialog).getByRole('button', { name: /登\s*录/ })).toBeInTheDocument();
    expect(within(dialog).getByRole('button', { name: /注\s*册/ })).toBeInTheDocument();
    await waitFor(() => expect(loginPrompts(m.calls)).toHaveLength(1));
    const ev = loginPrompts(m.calls)[0]!;
    expect(ev).toMatchObject({ client: 'web', anon_id: ANON, props: { trigger: 'profile' } });
    expect(m.to('POST', '/api/v1/events')[0]!.auth).toBeNull();
  });

  it('the prompt leads to login and back to the current page', async () => {
    mockFetch({ 'POST /api/v1/events': () => json(202, { accepted: 1 }) });
    renderApp('/?q=%E7%96%AB%E8%8B%97');
    fireEvent.click(await screen.findByTestId('guest-entry'));
    const dialog = await screen.findByRole('dialog');
    fireEvent.click(within(dialog).getByRole('button', { name: /登\s*录/ }));
    await waitFor(() =>
      expect(screen.getByTestId('location').textContent).toBe(
        `/login?redirect=${encodeURIComponent('/?q=%E7%96%AB%E8%8B%97')}`,
      ),
    );
  });

  it.each([
    ['/', '查一查，这件事核实了吗'],
    ['/search?q=x', '按说法关键词搜索'],
    ['/bounties', '悬赏广场'],
    // No handler: the page itself renders (here its 404 state), not the login gate. claim.test.tsx reads a claim.
    ['/claims/01HZ8K3M5Q7R9T1V3X5Z7B9D2F', '说法不存在'],
  ])('a guest can open the read-only page %s', async (path, title) => {
    mockFetch({});
    renderApp(path);
    expect((await screen.findAllByText(title)).length).toBeGreaterThan(0);
    expect(screen.queryByText('这个页面需要登录后才能查看。')).toBeNull();
  });

  it.each([
    ['/bounties/01HZ8K3M5Q7R9T1V3X5Z7B9D2F', 'bounty_detail'],
    ['/bounties/new', 'bounty'],
    ['/settings', 'profile'],
    ['/wallet', 'other'],
    ['/notifications', 'other'],
    ['/shop', 'other'],
    ['/favourites', 'other'],
  ])(
    'E14 a guest who opens %s sees the login prompt instead of the page (trigger %s)',
    async (path, trigger) => {
      const m = mockFetch({ 'POST /api/v1/events': () => json(202, { accepted: 1 }) });
      renderApp(path);
      expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
      await waitFor(() => expect(loginPrompts(m.calls)).toHaveLength(1));
      expect(loginPrompts(m.calls)[0]).toMatchObject({ props: { trigger } });
      // The gated page sent nothing but the telemetry event.
      expect(m.calls.every((c) => c.path === '/api/v1/events')).toBe(true);
    },
  );

  it('E14 the nav item 发布悬赏 opens the prompt for a guest and does not navigate', async () => {
    const m = mockFetch({ 'POST /api/v1/events': () => json(202, { accepted: 1 }) });
    renderApp('/');
    fireEvent.click(await screen.findByRole('menuitem', { name: '发布悬赏' }));
    expect(await screen.findByRole('dialog')).toBeInTheDocument();
    expect(screen.getByTestId('location').textContent).toBe('/');
    await waitFor(() => expect(loginPrompts(m.calls)[0]).toMatchObject({ props: { trigger: 'bounty' } }));
  });

  it('E14 the nav item 发起核实 opens the prompt (trigger create_claim) for a guest and does not navigate', async () => {
    const m = mockFetch({ 'POST /api/v1/events': () => json(202, { accepted: 1 }) });
    renderApp('/');
    fireEvent.click(await screen.findByRole('menuitem', { name: '发起核实' }));
    expect(await screen.findByRole('dialog')).toBeInTheDocument();
    expect(screen.getByTestId('location').textContent).toBe('/');
    await waitFor(() =>
      expect(loginPrompts(m.calls)[0]).toMatchObject({ props: { trigger: 'create_claim' } }),
    );
  });

  it('the nav item 发起核实 opens the create form for a signed-in user', async () => {
    localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
    mockFetch({ 'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)) });
    renderApp('/');
    await screen.findByTestId('user-entry');
    fireEvent.click(screen.getByRole('menuitem', { name: '发起核实' }));
    expect(await screen.findByRole('textbox', { name: '说法标题' })).toBeInTheDocument();
    expect(screen.getByTestId('location').textContent).toBe('/claims/new');
  });

  it('E14 a LOGIN_REQUIRED answer from the API opens the login prompt', async () => {
    mockFetch({
      'GET /api/v1/wallet': () => apiError(401, 'LOGIN_REQUIRED', '完整功能请登录'),
      'POST /api/v1/events': () => json(202, { accepted: 1 }),
    });
    renderApp('/');
    await screen.findByTestId('guest-entry');
    await act(async () => {
      await api.GET('/api/v1/wallet');
    });
    expect(await screen.findByRole('dialog')).toHaveTextContent('完整功能请登录');
  });

  it('a signed-in user opens the same pages without a prompt', async () => {
    localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1');
    mockFetch({ 'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)) });
    renderApp('/settings');
    expect(await screen.findByTestId('user-entry')).toBeInTheDocument();
    expect(screen.queryByText('完整功能请登录')).toBeNull();
  });

  it('anon_id is never sent with a signed-in event (not merged with the account)', async () => {
    localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1');
    const m = mockFetch({
      'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
      'POST /api/v1/events': () => json(202, { accepted: 1 }),
    });
    renderApp('/');
    await screen.findByTestId('user-entry');
    trackLoginPrompted('other');
    await waitFor(() => expect(m.to('POST', '/api/v1/events')).toHaveLength(1));
    const call = m.to('POST', '/api/v1/events')[0]!;
    expect(call.auth).toBe('Bearer access-2');
    expect((call.body as { events: Record<string, unknown>[] }).events[0]).not.toHaveProperty('anon_id');
  });

  it('anon_id never travels with a token, even while a stored session could not be restored', async () => {
    localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1');
    const m = mockFetch({
      'POST /api/v1/auth/refresh': () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用'),
      'GET /api/v1/claims/hot': () => json(200, { items: [], page: 1, page_size: 20, has_more: false }),
      'POST /api/v1/events': () => json(202, { accepted: 1 }),
    });
    renderApp('/');
    // The hot list loaded (its request also tried to restore the session, and failed again).
    expect(await screen.findByText('暂时没有热点')).toBeInTheDocument();
    const refreshes = m.to('POST', '/api/v1/auth/refresh').length;
    fireEvent.click(await screen.findByTestId('guest-entry'));
    await waitFor(() => expect(m.to('POST', '/api/v1/events')).toHaveLength(1));
    const call = m.to('POST', '/api/v1/events')[0]!;
    expect(call.auth).toBeNull();
    expect((call.body as { events: Record<string, unknown>[] }).events[0]).toMatchObject({ anon_id: ANON });
    // The event did not trigger a refresh.
    expect(m.to('POST', '/api/v1/auth/refresh')).toHaveLength(refreshes);
  });

  it('E14 several LOGIN_REQUIRED answers from one action record one login_prompted', async () => {
    const m = mockFetch({
      'GET /api/v1/wallet': () => apiError(401, 'LOGIN_REQUIRED', '完整功能请登录'),
      'POST /api/v1/events': () => json(202, { accepted: 1 }),
    });
    renderApp('/');
    await screen.findByTestId('guest-entry');
    await act(async () => {
      await Promise.all([api.GET('/api/v1/wallet'), api.GET('/api/v1/wallet'), api.GET('/api/v1/wallet')]);
    });
    expect(await screen.findByRole('dialog')).toBeInTheDocument();
    await waitFor(() => expect(loginPrompts(m.calls)).toHaveLength(1));
  });

  it('a telemetry failure never reaches the user', async () => {
    mockFetch({ 'POST /api/v1/events': () => apiError(429, 'RATE_LIMITED', '请求过于频繁') });
    renderApp('/');
    fireEvent.click(await screen.findByTestId('guest-entry'));
    expect(await screen.findByRole('dialog')).toBeInTheDocument();
    expect(screen.queryByText('请求过于频繁')).toBeNull();
  });
});

describe('NFR-EVT postEvents 401 (CI-D-013 (7))', () => {
  const events = (c: Call) => (c.body as { events: Record<string, unknown>[] }).events;

  it('a token the server refuses after the refresh: the batch is sent once more without it, unchanged', async () => {
    localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1');
    const m = mockFetch({
      'POST /api/v1/auth/refresh': [
        () => json(200, tokenPair(2)),
        () => apiError(401, 'UNAUTHENTICATED', '登录已过期'),
      ],
      'POST /api/v1/events': (c) =>
        c.auth ? apiError(401, 'UNAUTHENTICATED', '登录已过期') : json(202, { accepted: 1, dropped: 0 }),
    });
    renderApp('/');
    await screen.findByTestId('user-entry');
    trackLoginPrompted('other');
    await waitFor(() => expect(m.to('POST', '/api/v1/events').filter((c) => !c.auth)).toHaveLength(1));
    const sent = m.to('POST', '/api/v1/events');
    expect(sent[0]!.auth).toBe('Bearer access-2');
    const resent = sent.filter((c) => !c.auth);
    expect(resent).toHaveLength(1);
    // same event_id and event_time (the server dedupes by them), and no anon_id joins a signed-in event
    expect(events(resent[0]!)).toEqual(events(sent[0]!));
    expect(events(resent[0]!)[0]).not.toHaveProperty('anon_id');
  });

  it('a guest batch answered 401 is not sent again', async () => {
    const m = mockFetch({ 'POST /api/v1/events': () => apiError(401, 'UNAUTHENTICATED', '登录已过期') });
    renderApp('/');
    await screen.findByTestId('guest-entry');
    trackLoginPrompted('other');
    await waitFor(() => expect(m.to('POST', '/api/v1/events')).toHaveLength(1));
    await act(async () => new Promise((r) => setTimeout(r, 20)));
    expect(m.to('POST', '/api/v1/events')).toHaveLength(1);
  });

  it('a signed-in batch answered 429 is not sent again', async () => {
    localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1');
    const m = mockFetch({
      'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
      'POST /api/v1/events': () => apiError(429, 'RATE_LIMITED', '请求过于频繁'),
    });
    renderApp('/');
    await screen.findByTestId('user-entry');
    trackLoginPrompted('other');
    await waitFor(() => expect(m.to('POST', '/api/v1/events')).toHaveLength(1));
    await act(async () => new Promise((r) => setTimeout(r, 20)));
    expect(m.to('POST', '/api/v1/events')).toHaveLength(1);
  });
});

describe('FR-AC-8 anon_id', () => {
  it('falls back to memory when storage is blocked (private mode, spec 13.3)', () => {
    const mem = memoryStore();
    const a = getAnonId(mem);
    expect(isUuidV4(a)).toBe(true);
    expect(getAnonId(mem)).toBe(a);
    expect(guestShortId(a)).toBe(a.slice(0, 6));
    expect(guestShortId(a)).toMatch(/^[0-9a-f]{6}$/);
  });
});
