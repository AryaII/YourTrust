import { act, fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { session } from '../api/client';
import type { components } from '../api/schema';
import { REFRESH_TOKEN_KEY } from '../auth/session';
import { FAV_UNKNOWN } from '../components/FavouriteButton';
import { BOUNTY_ID, bounty, bountyDetail } from '../test/bounties';
import { CLAIM_ID, comment, detail, evidence, page } from '../test/claims';
import { apiError, json, mockFetch, tokenPair, USER, type Call, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);

type FavouriteRow = components['schemas']['FavouritePage']['items'][number];

const LIST = 'GET /api/v1/favourites';
const ADD = 'POST /api/v1/favourites';
const FAV_ID = '01HZ8K3M5Q7R9T1V3X5Z7B9F01';
const REMOVE = `DELETE /api/v1/favourites/${FAV_ID}`;
const CLAIM_DETAIL = `GET /api/v1/claims/${CLAIM_ID}`;
const BOUNTY_DETAIL = `GET /api/v1/bounties/${BOUNTY_ID}`;
const KEY = /^[0-9a-f-]{36}$/;

function fav(n: number, over: Partial<FavouriteRow> = {}): FavouriteRow {
  return {
    id: `01HZ8K3M5Q7R9T1V3X5Z7B9F${String(n).padStart(2, '0')}`,
    target_type: 'claim',
    target_id: `01HZ8K3M5Q7R9T1V3X5Z7B9C${String(n).padStart(2, '0')}`,
    title: `收藏的标题 ${n}`,
    created_at: '2026-12-27T08:00:00Z',
    ...over,
  };
}

const saved = (over: Partial<components['schemas']['Favourite']> = {}) => ({
  id: FAV_ID,
  target_type: 'claim' as const,
  target_id: CLAIM_ID,
  created_at: '2026-12-28T08:00:00Z',
  ...over,
});

function claimPage(d = detail(), extra: Record<string, Handler | Handler[]> = {}) {
  return {
    [CLAIM_DETAIL]: () => json(200, d),
    [`GET /api/v1/claims/${CLAIM_ID}/evidences`]: () => json(200, page([evidence(1)], 1, false, 1)),
    [`GET /api/v1/claims/${CLAIM_ID}/comments`]: () => json(200, page([comment(1)], 1, false, 1)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    ...extra,
  };
}

function signedIn(handlers: Record<string, Handler | Handler[]>) {
  localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
  return mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    ...handlers,
  });
}

function loginPrompts(calls: Call[]) {
  return calls
    .filter((c) => c.path === '/api/v1/events')
    .flatMap((c) => (c.body as { events: Record<string, unknown>[] }).events)
    .filter((e) => e.event_name === 'login_prompted');
}

const button = () => screen.findByTestId('favourite-button');

/** A response that the test releases by hand. */
function deferred() {
  let release!: (r: Response) => void;
  const promise = new Promise<Response>((r) => (release = r));
  return { promise, release };
}

describe('FR-CL-7', () => {
  describe('the button on the claim page', () => {
    it('shows 已收藏 (pressed) when my_favourite_id is set', async () => {
      signedIn(claimPage(detail({ my_favourite_id: FAV_ID })));
      renderApp(`/claims/${CLAIM_ID}`);
      const b = await button();
      await waitFor(() => expect(b).toHaveTextContent('已收藏'));
      expect(b).toHaveAttribute('aria-pressed', 'true');
    });

    it('a save sends target and an Idempotency-Key, turns the button into 已收藏 and shows the note', async () => {
      const m = signedIn(claimPage(detail(), { [ADD]: () => json(201, saved()) }));
      renderApp(`/claims/${CLAIM_ID}`);
      const b = await button();
      expect(b).toHaveTextContent('收藏');
      expect(b).toHaveAttribute('aria-pressed', 'false');
      fireEvent.click(b);
      await waitFor(() => expect(b).toHaveTextContent('已收藏'));
      expect(screen.getByTestId('favourite-note')).toHaveTextContent('已收藏，可在个人主页查看进展');
      const add = m.to('POST', '/api/v1/favourites');
      expect(add).toHaveLength(1);
      expect(add[0]!.body).toEqual({ target_type: 'claim', target_id: CLAIM_ID });
      expect(add[0]!.headers.get('Idempotency-Key')).toMatch(KEY);
      // the claim is read again, so the page has the server's my_favourite_id
      await waitFor(() => expect(m.to('GET', `/api/v1/claims/${CLAIM_ID}`).length).toBeGreaterThan(1));
    });

    it('取消 sends removeFavourite with the id the server gave, and the button turns back', async () => {
      const m = signedIn(
        claimPage(detail({ my_favourite_id: FAV_ID }), { [REMOVE]: () => json(200, { ok: true }) }),
      );
      renderApp(`/claims/${CLAIM_ID}`);
      const b = await button();
      await waitFor(() => expect(b).toHaveTextContent('已收藏'));
      // the next read of the claim says it is no longer saved
      m.calls.length = 0;
      fireEvent.click(b);
      await waitFor(() => expect(b).toHaveTextContent(/^收藏$/));
      expect(m.to('DELETE', `/api/v1/favourites/${FAV_ID}`)).toHaveLength(1);
    });

    it('a remove that answers 404 (removed in another tab) is shown as not saved', async () => {
      signedIn(
        claimPage(detail({ my_favourite_id: FAV_ID }), {
          [REMOVE]: () => apiError(404, 'NOT_FOUND', '内容不存在'),
        }),
      );
      renderApp(`/claims/${CLAIM_ID}`);
      const b = await button();
      await waitFor(() => expect(b).toHaveTextContent('已收藏'));
      fireEvent.click(b);
      await waitFor(() => expect(b).toHaveTextContent(/^收藏$/));
      expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    });

    it('a guest gets the login prompt and nothing is sent', async () => {
      const m = mockFetch(claimPage());
      renderApp(`/claims/${CLAIM_ID}`);
      fireEvent.click(await button());
      expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
      expect(m.to('POST', '/api/v1/favourites')).toHaveLength(0);
      await waitFor(() => expect(loginPrompts(m.calls)).toHaveLength(1));
      expect(loginPrompts(m.calls)[0]!.props).toEqual({ trigger: 'favourite' });
    });

    it('a 5xx keeps the key: pressing again resends the same Idempotency-Key, so nothing is saved twice', async () => {
      const m = signedIn(
        claimPage(detail(), {
          [ADD]: [() => apiError(503, 'INTERNAL', '服务暂不可用'), () => json(201, saved())],
        }),
      );
      renderApp(`/claims/${CLAIM_ID}`);
      const b = await button();
      fireEvent.click(b);
      expect(await screen.findByTestId('favourite-note')).toHaveTextContent(FAV_UNKNOWN);
      expect(b).toHaveTextContent(/^收藏$/);
      fireEvent.click(b);
      await waitFor(() => expect(b).toHaveTextContent('已收藏'));
      const keys = m.to('POST', '/api/v1/favourites').map((c) => c.headers.get('Idempotency-Key'));
      expect(keys).toHaveLength(2);
      expect(keys[0]).toBe(keys[1]);
    });

    it('a network error keeps the key too, and the note is an alert', async () => {
      const m = signedIn(
        claimPage(detail(), {
          [ADD]: [
            () => {
              throw new TypeError('Failed to fetch');
            },
            () => json(201, saved()),
          ],
        }),
      );
      renderApp(`/claims/${CLAIM_ID}`);
      const b = await button();
      fireEvent.click(b);
      expect(await screen.findByRole('alert')).toHaveTextContent(FAV_UNKNOWN);
      fireEvent.click(b);
      await waitFor(() => expect(b).toHaveTextContent('已收藏'));
      const keys = m.to('POST', '/api/v1/favourites').map((c) => c.headers.get('Idempotency-Key'));
      expect(keys).toHaveLength(2);
      expect(keys[0]).toBe(keys[1]);
    });

    it('a 400 (a folded claim, target_id exists) shows the server message and a new press gets a new key', async () => {
      const m = signedIn(
        claimPage(detail(), {
          [ADD]: () =>
            apiError(400, 'VALIDATION_FAILED', '参数校验失败', {
              details: { fields: [{ field: 'target_id', rule: 'exists' }] },
            }),
        }),
      );
      renderApp(`/claims/${CLAIM_ID}`);
      const b = await button();
      fireEvent.click(b);
      expect(await screen.findByTestId('favourite-note')).toHaveTextContent('参数校验失败');
      fireEvent.click(b);
      await waitFor(() => expect(m.to('POST', '/api/v1/favourites')).toHaveLength(2));
      const keys = m.to('POST', '/api/v1/favourites').map((c) => c.headers.get('Idempotency-Key'));
      expect(keys[0]).not.toBe(keys[1]);
    });

    it('two quick presses send one request', async () => {
      const slow = deferred();
      const m = signedIn(claimPage(detail(), { [ADD]: () => slow.promise }));
      renderApp(`/claims/${CLAIM_ID}`);
      const b = await button();
      fireEvent.click(b);
      fireEvent.click(b);
      await waitFor(() => expect(m.to('POST', '/api/v1/favourites')).toHaveLength(1));
      await act(async () => slow.release(json(201, saved())));
      await waitFor(() => expect(b).toHaveTextContent('已收藏'));
      expect(m.to('POST', '/api/v1/favourites')).toHaveLength(1);
    });

    it('an answer that arrives after a sign-out is dropped', async () => {
      const slow = deferred();
      const m = signedIn(
        claimPage(detail(), {
          [ADD]: () => slow.promise,
          'POST /api/v1/auth/logout': () => json(200, { ok: true }),
        }),
      );
      renderApp(`/claims/${CLAIM_ID}`);
      const b = await button();
      await waitFor(() => expect(session.getState().status).toBe('user'));
      fireEvent.click(b);
      await waitFor(() => expect(m.to('POST', '/api/v1/favourites')).toHaveLength(1));
      await act(() => session.logout());
      await act(async () => slow.release(json(201, saved())));
      await act(() => new Promise((r) => setTimeout(r, 50)));
      expect(screen.getByTestId('favourite-button')).toHaveTextContent(/^收藏$/);
      expect(screen.queryByTestId('favourite-note')).not.toBeInTheDocument();
    });
  });

  describe('the button on the bounty page', () => {
    it('CI-C-017 (1) my_favourite_id set: starts as 已收藏; 取消收藏 removes that row and the bounty is read again', async () => {
      let favId: string | null = FAV_ID;
      const m = signedIn({
        [BOUNTY_DETAIL]: () =>
          json(200, { ...bountyDetail(bounty(1, { id: BOUNTY_ID })), my_favourite_id: favId }),
        [REMOVE]: () => {
          favId = null;
          return json(200, { ok: true });
        },
      });
      renderApp(`/bounties/${BOUNTY_ID}`);
      const b = await button();
      await waitFor(() => expect(b).toHaveTextContent('已收藏'));
      expect(b).toHaveAttribute('aria-pressed', 'true');
      fireEvent.click(b);
      await waitFor(() => expect(b).toHaveTextContent(/^收藏$/));
      expect(m.to('DELETE', `/api/v1/favourites/${FAV_ID}`)).toHaveLength(1);
      expect(m.to('POST', '/api/v1/favourites')).toHaveLength(0);
      await waitFor(() => expect(m.to('GET', `/api/v1/bounties/${BOUNTY_ID}`)).toHaveLength(2));
      expect(b).toHaveTextContent(/^收藏$/);
    });

    it('CI-C-017 (1) my_favourite_id null: starts as 收藏', async () => {
      signedIn({
        [BOUNTY_DETAIL]: () =>
          json(200, { ...bountyDetail(bounty(1, { id: BOUNTY_ID })), my_favourite_id: null }),
      });
      renderApp(`/bounties/${BOUNTY_ID}`);
      const b = await button();
      expect(b).toHaveTextContent(/^收藏$/);
      expect(b).toHaveAttribute('aria-pressed', 'false');
    });

    it('my_favourite_id absent (older server) starts as 收藏; a save of a saved bounty answers the row and shows 已收藏', async () => {
      const m = signedIn({
        [BOUNTY_DETAIL]: () => json(200, bountyDetail(bounty(1, { id: BOUNTY_ID }))),
        [ADD]: () => json(201, saved({ target_type: 'bounty', target_id: BOUNTY_ID })),
        [REMOVE]: () => json(200, { ok: true }),
      });
      renderApp(`/bounties/${BOUNTY_ID}`);
      const b = await button();
      expect(b).toHaveTextContent(/^收藏$/);
      fireEvent.click(b);
      await waitFor(() => expect(b).toHaveTextContent('已收藏'));
      expect(screen.getByTestId('favourite-note')).toHaveTextContent('已收藏，可在个人主页查看进度');
      expect(m.to('POST', '/api/v1/favourites')[0]!.body).toEqual({
        target_type: 'bounty',
        target_id: BOUNTY_ID,
      });
      fireEvent.click(b);
      await waitFor(() => expect(b).toHaveTextContent(/^收藏$/));
      expect(m.to('DELETE', `/api/v1/favourites/${FAV_ID}`)).toHaveLength(1);
    });
  });

  describe('the list (/favourites and the profile tab 我的收藏)', () => {
    const rows = [
      fav(1),
      fav(2, { target_type: 'bounty', target_id: BOUNTY_ID, title: '悬赏所属说法的标题' }),
      fav(3, { title: undefined }),
    ];

    it('splits one page into 收藏的说法 and 收藏的悬赏, titles link to the target, no request per row', async () => {
      const m = signedIn({ [LIST]: () => json(200, page(rows, 1, false, 3)) });
      renderApp('/favourites');
      const claims = await screen.findByTestId('favourites-claim');
      const bounties = screen.getByTestId('favourites-bounty');
      expect(within(claims).getByRole('link', { name: '收藏的标题 1' })).toHaveAttribute(
        'href',
        `/claims/${rows[0]!.target_id}`,
      );
      expect(within(claims).getByRole('link', { name: '（未取到标题的说法）' })).toBeInTheDocument();
      expect(within(bounties).getByRole('link', { name: '悬赏所属说法的标题' })).toHaveAttribute(
        'href',
        `/bounties/${BOUNTY_ID}`,
      );
      expect(within(claims).getAllByRole('button', { name: /^取消收藏/ })).toHaveLength(2);
      expect(m.to('GET', '/api/v1/favourites')[0]!.query.get('page_size')).toBe('20');
      expect(m.calls.some((c) => c.path.startsWith('/api/v1/claims/'))).toBe(false);
      expect(m.calls.some((c) => c.path.startsWith('/api/v1/bounties/'))).toBe(false);
    });

    it('empty: one line per column', async () => {
      signedIn({ [LIST]: () => json(200, page([], 1, false, 0)) });
      renderApp('/favourites');
      expect(await screen.findByTestId('favourites-claim-empty')).toHaveTextContent('还没有收藏的说法');
      expect(screen.getByTestId('favourites-bounty-empty')).toHaveTextContent('还没有收藏的悬赏');
      expect(screen.queryByRole('button', { name: '下一页' })).not.toBeInTheDocument();
    });

    it('取消收藏 removes the row and reads the list again', async () => {
      const m = signedIn({
        [LIST]: [() => json(200, page([rows[0]!], 1, false, 1)), () => json(200, page([], 1, false, 0))],
        [`DELETE /api/v1/favourites/${rows[0]!.id}`]: () => json(200, { ok: true }),
      });
      renderApp('/favourites');
      fireEvent.click(await screen.findByRole('button', { name: '取消收藏：收藏的标题 1' }));
      expect(await screen.findByTestId('favourites-claim-empty')).toBeInTheDocument();
      expect(m.to('DELETE', `/api/v1/favourites/${rows[0]!.id}`)).toHaveLength(1);
      expect(m.to('GET', '/api/v1/favourites')).toHaveLength(2);
    });

    it('a failed 取消收藏 shows the server message and keeps the row', async () => {
      signedIn({
        [LIST]: () => json(200, page([rows[0]!], 1, false, 1)),
        [`DELETE /api/v1/favourites/${rows[0]!.id}`]: () => apiError(403, 'ACCOUNT_BANNED', '账号已被封禁'),
      });
      renderApp('/favourites');
      fireEvent.click(await screen.findByRole('button', { name: '取消收藏：收藏的标题 1' }));
      expect(await screen.findByRole('alert')).toHaveTextContent('账号已被封禁');
      expect(screen.getByRole('link', { name: '收藏的标题 1' })).toBeInTheDocument();
    });

    it('pages with ?page= and 下一页', async () => {
      const m = signedIn({
        [LIST]: (c) =>
          json(
            200,
            page(
              [fav(Number(c.query.get('page')))],
              Number(c.query.get('page')),
              c.query.get('page') === '1',
            ),
          ),
      });
      renderApp('/favourites');
      fireEvent.click(await screen.findByRole('button', { name: '下一页' }));
      expect(await screen.findByRole('link', { name: '收藏的标题 2' })).toBeInTheDocument();
      expect(screen.getByTestId('location')).toHaveTextContent('/favourites?page=2');
      expect(m.to('GET', '/api/v1/favourites').map((c) => c.query.get('page'))).toEqual(['1', '2']);
    });

    it('a later page that became empty (its last row removed) goes back one page', async () => {
      signedIn({
        [LIST]: (c) =>
          c.query.get('page') === '2' ? json(200, page([], 2, false)) : json(200, page([fav(1)], 1, true)),
      });
      renderApp('/favourites?page=2');
      expect(await screen.findByRole('link', { name: '收藏的标题 1' })).toBeInTheDocument();
      expect(screen.getByTestId('location')).toHaveTextContent(/^\/favourites$/);
    });

    it('a guest gets the login prompt instead of the page', async () => {
      const m = mockFetch({ 'POST /api/v1/events': () => json(202, { accepted: 1 }) });
      renderApp('/favourites');
      expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
      expect(m.to('GET', '/api/v1/favourites')).toHaveLength(0);
    });

    it('the profile tab 我的收藏 shows the same two lists', async () => {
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
        [LIST]: () => json(200, page(rows, 1, false, 3)),
      });
      renderApp(`/users/${USER.id}?tab=favs`);
      expect(await screen.findByTestId('favourites-claim')).toBeInTheDocument();
      expect(screen.getByTestId('profile-tab-favs')).toHaveAttribute('data-built', 'true');
      expect(
        within(screen.getByTestId('favourites-bounty')).getByText('悬赏所属说法的标题'),
      ).toBeInTheDocument();
    });
  });
});
