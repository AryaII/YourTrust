import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import type { components } from '../api/schema';
import { REFRESH_TOKEN_KEY } from '../auth/session';
import { notificationCategory } from '../lib/notifications';
import { page } from '../test/claims';
import { USER, apiError, json, mockFetch, tokenPair, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';
import { MSG_EMPTY, MSG_NO_UNREAD } from './NotificationsPage';

beforeEach(resetAll);

type Notification = components['schemas']['Notification'];

const LIST = 'GET /api/v1/notifications';
const READ = 'POST /api/v1/notifications/read';

function note(n: number, over: Partial<Notification> = {}): Notification {
  return {
    id: `01HZ8K3M5Q7R9T1V3X5Z7B9N${String(n).padStart(2, '0')}`,
    type: 'bounty.pending_acceptance',
    // `payload: {type: object}` generates `Record<string, never>`; any server payload must stay unshown
    payload: { secret: '<b>不显示</b>' } as unknown as Record<string, never>,
    read_at: null,
    created_at: '2026-12-24T01:30:00Z',
    ...over,
  };
}
const READ_AT = '2026-12-24T02:00:00Z';

function signedIn(handlers: Record<string, Handler | Handler[]>) {
  localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
  return mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    ...handlers,
  });
}

const rows = () => screen.findAllByTestId('notification');
const dot = () => screen.queryByTestId('unread-dot');

describe('FR-AC-5', () => {
  it('a guest gets the login prompt; no list is read and the header has no dot', async () => {
    const m = mockFetch({ 'POST /api/v1/events': () => json(202, { accepted: 1 }) });
    renderApp('/notifications');
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    expect(m.to('GET', '/api/v1/notifications')).toHaveLength(0);
    expect(dot()).toBeNull();
  });

  it('lists newest first: unread rows are marked; the count, the category and the Beijing time are shown', async () => {
    signedIn({
      [LIST]: () =>
        json(
          200,
          page([
            note(1),
            note(2, { type: 'arbitration.assigned' }),
            note(3, { read_at: READ_AT, type: 'x' }),
          ]),
        ),
    });
    renderApp('/notifications');
    const r = await rows();
    expect(r).toHaveLength(3);
    expect(r.map((x) => x.dataset.unread)).toEqual(['true', 'true', 'false']);
    expect(within(r[0]!).getByText('悬赏通知')).toBeInTheDocument();
    expect(within(r[1]!).getByText('仲裁通知')).toBeInTheDocument();
    expect(within(r[2]!).getByText('系统通知')).toBeInTheDocument();
    expect(within(r[0]!).getByText('2026/12/24 09:30')).toBeInTheDocument();
    expect(screen.getByTestId('unread-count')).toHaveTextContent('2 条未读');
    // the payload is not read (its shape is not in the contract, CI-C-016 (4))
    expect(screen.queryByText(/不显示/)).toBeNull();
    expect(within(r[0]!).getByRole('button', { name: '标为已读' })).toBeEnabled();
    expect(within(r[2]!).queryByRole('button', { name: '标为已读' })).toBeNull();
  });

  it('the header shows a red dot while a notification is unread; marking all read sends all and the dot goes', async () => {
    let allRead = false;
    const m = signedIn({
      [LIST]: () =>
        json(200, page([note(1, { read_at: allRead ? READ_AT : null }), note(2, { read_at: READ_AT })])),
      [READ]: () => {
        allRead = true;
        return json(200, { ok: true });
      },
    });
    renderApp('/notifications');
    await rows();
    await waitFor(() => expect(dot()).not.toBeNull());
    fireEvent.click(screen.getByRole('button', { name: '全部标为已读' }));
    await waitFor(() => expect(m.to('POST', '/api/v1/notifications/read')).toHaveLength(1));
    expect(m.to('POST', '/api/v1/notifications/read')[0]!.body).toEqual({ all: true });
    await waitFor(() => expect(screen.getByTestId('unread-count')).toHaveTextContent(MSG_NO_UNREAD));
    await waitFor(() => expect(dot()).toBeNull());
    expect(screen.getByRole('button', { name: '全部标为已读' })).toBeDisabled();
  });

  it('「标为已读」 on one row sends its id and the list is read again', async () => {
    let firstRead = false;
    const m = signedIn({
      [LIST]: () => json(200, page([note(1, { read_at: firstRead ? READ_AT : null }), note(2)])),
      [READ]: () => {
        firstRead = true;
        return json(200, { ok: true });
      },
    });
    renderApp('/notifications');
    const r = await rows();
    fireEvent.click(within(r[0]!).getByRole('button', { name: '标为已读' }));
    await waitFor(() => expect(screen.getByTestId('unread-count')).toHaveTextContent('1 条未读'));
    expect(m.to('POST', '/api/v1/notifications/read')[0]!.body).toEqual({ ids: [note(1).id] });
    expect((await rows())[0]!.dataset.unread).toBe('false');
  });

  it('the 未读 filter shows the unread rows only', async () => {
    signedIn({ [LIST]: () => json(200, page([note(1), note(2, { read_at: READ_AT })])) });
    renderApp('/notifications');
    await rows();
    fireEvent.click(screen.getByText('未读'));
    await waitFor(() => expect(screen.getAllByTestId('notification')).toHaveLength(1));
    expect(screen.getByTestId('notification').dataset.unread).toBe('true');
  });

  it('the 未读 filter with nothing unread reads 没有未读消息', async () => {
    signedIn({ [LIST]: () => json(200, page([note(1, { read_at: READ_AT })])) });
    renderApp('/notifications');
    await rows();
    fireEvent.click(screen.getByText('未读'));
    await waitFor(() => expect(screen.queryAllByTestId('notification')).toHaveLength(0));
    expect(screen.getAllByText(MSG_NO_UNREAD).length).toBeGreaterThanOrEqual(1);
  });

  it('no notification at all: 还没有通知', async () => {
    signedIn({ [LIST]: () => json(200, page([])) });
    renderApp('/notifications');
    expect(await screen.findByText(MSG_EMPTY)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: '全部标为已读' })).toBeDisabled();
  });

  it('more pages: 「加载更多」 asks for page 2; the count says 至少 while pages are left', async () => {
    const m = signedIn({
      [LIST]: (c) =>
        c.query.get('page') === '2'
          ? json(200, page([note(3)], 2, false))
          : json(200, page([note(1), note(2, { read_at: READ_AT })], 1, true)),
    });
    renderApp('/notifications');
    await rows();
    expect(screen.getByTestId('unread-count')).toHaveTextContent('至少 1 条未读');
    fireEvent.click(screen.getByRole('button', { name: '加载更多' }));
    await waitFor(() => expect(screen.getAllByTestId('notification')).toHaveLength(3));
    expect(screen.getByTestId('unread-count')).toHaveTextContent(/^2 条未读$/);
    expect(m.to('GET', '/api/v1/notifications').some((c) => c.query.get('page') === '2')).toBe(true);
  });

  it('a refused mark shows the server message; a failed read has a retry', async () => {
    let up = false;
    signedIn({
      [LIST]: () =>
        up ? json(200, page([note(1)])) : apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用'),
      [READ]: () => apiError(403, 'ACCOUNT_BANNED', '账号已被封禁'),
    });
    renderApp('/notifications');
    const err = await screen.findByTestId('query-error', {}, { timeout: 4000 });
    expect(err).toHaveTextContent('服务暂时不可用');
    up = true;
    fireEvent.click(within(err).getByRole('button'));
    fireEvent.click(within((await rows())[0]!).getByRole('button', { name: '标为已读' }));
    expect(await screen.findByText('账号已被封禁')).toBeInTheDocument();
  });

  it('the own profile page tab 通知 shows the same list (CI-O-004 (5))', async () => {
    signedIn({
      [`GET /api/v1/users/${USER.id}`]: () =>
        json(200, {
          id: USER.id,
          nickname: USER.nickname,
          reputation: [],
          claims_count: 0,
          evidences_count: 0,
          certifications: [],
        }),
      [LIST]: () => json(200, page([note(1)])),
    });
    renderApp(`/users/${USER.id}?tab=notice`);
    expect(await rows()).toHaveLength(1);
    expect(screen.getByText('通知中心')).toBeInTheDocument();
  });

  it('notificationCategory: the module of the type, else 系统', () => {
    expect(notificationCategory('review.assigned')).toBe('评审');
    expect(notificationCategory('certification')).toBe('认证');
    expect(notificationCategory('toString')).toBe('系统');
    expect(notificationCategory('')).toBe('系统');
  });
});
