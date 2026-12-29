import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter, useNavigate } from 'react-router-dom';
import { beforeEach, describe, expect, it } from 'vitest';
import { AppRoutes, Providers } from '../App';
import type { components } from '../api/schema';
import { routerFuture } from '../routes';
import { REFRESH_TOKEN_KEY } from '../auth/session';
import {
  AI_RATES_NOBODY,
  THEIRS_HIDDEN,
  THEIRS_NONE,
  ratingState,
  serviceRatingText,
} from '../lib/ratingRules';
import { BOUNTY_ID, bounty, bountyDetail } from '../test/bounties';
import { apiError, json, mockFetch, tokenPair, USER, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);

type BountyDetail = components['schemas']['BountyDetail'];

const DETAIL = `GET /api/v1/bounties/${BOUNTY_ID}`;
const RATE = `POST /api/v1/bounties/${BOUNTY_ID}/ratings`;
const RATE_PATH = `/api/v1/bounties/${BOUNTY_ID}/ratings`;
const KEY = /^[0-9a-f-]{36}$/;
const DAY = 24 * 3600 * 1000;
const inDays = (n: number) => new Date(Date.now() + n * DAY).toISOString();
const TAKER = { id: '01HZ8K3M5Q7R9T1V3X5Z7B9T77', nickname: '周记者' };

/** A completed bounty seen by its poster; the rating fields as each case sets them. */
function completed(over: Partial<BountyDetail> = {}): BountyDetail {
  const b = bounty(1, { status: 'completed', poster: { id: USER.id, nickname: USER.nickname } });
  return {
    ...bountyDetail(b),
    taker: TAKER,
    hold_state: 'released',
    allowed_actions: [],
    my_rating: null,
    their_rating: null,
    rating_closes_at: inDays(5),
    ...over,
  };
}

/** The five fixtures of the brief. */
const MAY_RATE = completed();
const HAS_RATED = completed({ my_rating: { stars: 4, comment: '证据充分', created_at: inDays(-1) } });
const BOTH_RATED = completed({
  my_rating: { stars: 4, created_at: inDays(-1) },
  their_rating: { stars: 5, comment: '验收标准写得清楚', created_at: inDays(-1) },
});
const WINDOW_CLOSED = completed({ rating_closes_at: inDays(-1) });
const NOT_A_PARTY = completed({ my_role: 'other', rating_closes_at: null });

function signedIn(handlers: Record<string, Handler | Handler[]> = {}) {
  localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
  return mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    ...handlers,
  });
}

/** A response that the test releases by hand. */
function deferred() {
  let release!: (r: Response) => void;
  const promise = new Promise<Response>((r) => (release = r));
  return { promise, release };
}

const card = () => screen.findByTestId('rating-card');
const star = (n: number) => screen.getByRole('button', { name: `${n} 星` });
const submitButton = () => screen.getByRole('button', { name: /提交评价$/ });

describe('FR-BT-8', () => {
  describe('the bounty page', () => {
    it('may rate: the form (five stars, comment, 提交评价), the deadline, and the other side hidden until later', async () => {
      signedIn({ [DETAIL]: () => json(200, MAY_RATE) });
      renderApp(`/bounties/${BOUNTY_ID}`);
      const c = await card();
      expect(c).toHaveAttribute('data-state', 'open');
      expect(within(c).getByRole('heading', { level: 2, name: '验收后评价回访' })).toBeInTheDocument();
      expect(screen.getByTestId('rating-intro')).toHaveTextContent(
        '悬赏已完成，接单人：周记者。评价计入对方的服务评分，不影响核实信誉分。',
      );
      expect(within(c).getAllByRole('button', { name: /^\d 星$/ })).toHaveLength(5);
      expect(within(c).getByRole('textbox', { name: '补充评价' })).toBeInTheDocument();
      expect(screen.getByTestId('rating-closes')).toHaveTextContent(
        /^评价截止 \d{4}\/\d{2}\/\d{2} \d{2}:\d{2}$/,
      );
      expect(screen.getByTestId('rating-theirs')).toHaveTextContent(THEIRS_HIDDEN);
    });

    it('rating sends the stars and the comment with an Idempotency-Key, then shows 已评价 N 星 and reads the bounty again', async () => {
      const api = signedIn({
        [DETAIL]: [
          () => json(200, MAY_RATE),
          () => json(200, completed({ my_rating: { stars: 4, comment: '很及时', created_at: inDays(0) } })),
        ],
        [RATE]: () => json(201, { ok: true }),
      });
      renderApp(`/bounties/${BOUNTY_ID}`);
      await card();
      fireEvent.click(star(4));
      expect(star(4)).toHaveAttribute('aria-pressed', 'true');
      fireEvent.change(screen.getByRole('textbox', { name: '补充评价' }), {
        target: { value: '  很及时  ' },
      });
      fireEvent.click(submitButton());
      expect(await screen.findByTestId('rating-done')).toHaveTextContent('已评价 4 星，谢谢反馈。');
      const sent = api.to('POST', RATE_PATH);
      expect(sent).toHaveLength(1);
      expect(sent[0]!.body).toEqual({ stars: 4, comment: '很及时' });
      expect(sent[0]!.headers.get('Idempotency-Key')).toMatch(KEY);
      await waitFor(() =>
        expect(api.to('GET', `/api/v1/bounties/${BOUNTY_ID}`).length).toBeGreaterThanOrEqual(2),
      );
      expect(await screen.findByTestId('rating-my-comment')).toHaveTextContent('你的评价：很及时');
      expect(screen.queryByTestId('rating-form')).toBeNull();
    });

    it('an empty comment is not sent; no star: 请先打分 and nothing is sent', async () => {
      const api = signedIn({ [DETAIL]: () => json(200, MAY_RATE), [RATE]: () => json(201, { ok: true }) });
      renderApp(`/bounties/${BOUNTY_ID}`);
      await card();
      fireEvent.click(submitButton());
      expect(await screen.findByTestId('rating-error')).toHaveTextContent('请先打分');
      expect(api.to('POST', RATE_PATH)).toHaveLength(0);
      fireEvent.click(star(2));
      expect(screen.queryByTestId('rating-error')).toBeNull();
      fireEvent.change(screen.getByRole('textbox', { name: '补充评价' }), { target: { value: '   ' } });
      fireEvent.click(submitButton());
      await waitFor(() => expect(api.to('POST', RATE_PATH)).toHaveLength(1));
      expect(api.to('POST', RATE_PATH)[0]!.body).toEqual({ stars: 2 });
    });

    it('a comment over 500 characters cannot be sent', async () => {
      const api = signedIn({ [DETAIL]: () => json(200, MAY_RATE) });
      renderApp(`/bounties/${BOUNTY_ID}`);
      await card();
      fireEvent.click(star(5));
      fireEvent.change(screen.getByRole('textbox', { name: '补充评价' }), {
        target: { value: '字'.repeat(501) },
      });
      expect(submitButton()).toBeDisabled();
      fireEvent.change(screen.getByRole('textbox', { name: '补充评价' }), {
        target: { value: '字'.repeat(500) },
      });
      expect(submitButton()).toBeEnabled();
      expect(api.to('POST', RATE_PATH)).toHaveLength(0);
    });

    it('a double click sends one rating', async () => {
      const d = deferred();
      const api = signedIn({ [DETAIL]: () => json(200, MAY_RATE), [RATE]: () => d.promise });
      renderApp(`/bounties/${BOUNTY_ID}`);
      await card();
      fireEvent.click(star(3));
      fireEvent.click(submitButton());
      fireEvent.click(submitButton());
      await waitFor(() => expect(api.to('POST', RATE_PATH)).toHaveLength(1));
      d.release(json(201, { ok: true }));
      expect(await screen.findByTestId('rating-done')).toHaveTextContent('已评价 3 星');
      expect(api.to('POST', RATE_PATH)).toHaveLength(1);
    });

    it('409 ILLEGAL_STATE_TRANSITION (rated elsewhere, or the window closed): the server message, and the bounty is read again', async () => {
      const api = signedIn({
        [DETAIL]: [() => json(200, MAY_RATE), () => json(200, WINDOW_CLOSED)],
        [RATE]: () => apiError(409, 'ILLEGAL_STATE_TRANSITION', '评价期已结束'),
      });
      renderApp(`/bounties/${BOUNTY_ID}`);
      await card();
      fireEvent.click(star(5));
      fireEvent.click(submitButton());
      expect(await screen.findByTestId('rating-error')).toHaveTextContent('评价期已结束');
      await waitFor(() => expect(api.to('GET', `/api/v1/bounties/${BOUNTY_ID}`)).toHaveLength(2));
      await waitFor(() => expect(screen.getByTestId('rating-card')).toHaveAttribute('data-state', 'closed'));
      expect(screen.queryByTestId('rating-form')).toBeNull();
      expect(screen.getByTestId('rating-error')).toHaveTextContent('评价期已结束');
    });

    it('403 FORBIDDEN: the server message, the form stays', async () => {
      signedIn({
        [DETAIL]: () => json(200, MAY_RATE),
        [RATE]: () => apiError(403, 'FORBIDDEN', '没有权限执行该操作'),
      });
      renderApp(`/bounties/${BOUNTY_ID}`);
      await card();
      fireEvent.click(star(1));
      fireEvent.click(submitButton());
      expect(await screen.findByTestId('rating-error')).toHaveTextContent('没有权限执行该操作');
      expect(screen.getByTestId('rating-form')).toBeInTheDocument();
    });

    it('has rated: 已评价 N 星 with the own comment, no form; the other side still hidden while the window is open', async () => {
      signedIn({ [DETAIL]: () => json(200, HAS_RATED) });
      renderApp(`/bounties/${BOUNTY_ID}`);
      const c = await card();
      expect(c).toHaveAttribute('data-state', 'rated');
      expect(screen.getByTestId('rating-done')).toHaveTextContent(
        '已评价 4 星，谢谢反馈。你的评价：证据充分',
      );
      expect(screen.queryByTestId('rating-form')).toBeNull();
      expect(screen.getByTestId('rating-theirs')).toHaveTextContent(THEIRS_HIDDEN);
    });

    it('both rated: the other party’s stars and comment', async () => {
      signedIn({ [DETAIL]: () => json(200, BOTH_RATED) });
      renderApp(`/bounties/${BOUNTY_ID}`);
      await card();
      expect(screen.getByTestId('rating-done')).toHaveTextContent('已评价 4 星');
      expect(screen.queryByTestId('rating-my-comment')).toBeNull();
      expect(screen.getByTestId('rating-theirs')).toHaveTextContent('对方的评价：5 星：验收标准写得清楚');
    });

    it('window closed without my rating: no form, a line with the end; the other side shown if it came, else that none came', async () => {
      signedIn({
        [DETAIL]: [
          () => json(200, WINDOW_CLOSED),
          () =>
            json(
              200,
              completed({ rating_closes_at: inDays(-1), their_rating: { stars: 2, created_at: inDays(-3) } }),
            ),
        ],
      });
      const { unmount } = renderApp(`/bounties/${BOUNTY_ID}`);
      const c = await card();
      expect(c).toHaveAttribute('data-state', 'closed');
      expect(screen.queryByTestId('rating-form')).toBeNull();
      expect(screen.getByTestId('rating-closed')).toHaveTextContent(/^评价期已于 .+ 结束，你没有评价。$/);
      expect(screen.getByTestId('rating-theirs')).toHaveTextContent(THEIRS_NONE);
      unmount();
      renderApp(`/bounties/${BOUNTY_ID}`);
      await waitFor(() => expect(screen.getByTestId('rating-theirs')).toHaveTextContent('对方的评价：2 星'));
    });

    it('not a party: no card', async () => {
      const api = signedIn({ [DETAIL]: () => json(200, NOT_A_PARTY) });
      renderApp(`/bounties/${BOUNTY_ID}`);
      expect(await screen.findByTestId('bounty-detail')).toBeInTheDocument();
      expect(screen.queryByTestId('rating-card')).toBeNull();
      expect(api.to('POST', RATE_PATH)).toHaveLength(0);
    });

    it('a server without FR-BT-8 (the three fields absent) or a bounty not completed: no card', async () => {
      const older: BountyDetail = { ...MAY_RATE };
      delete older.my_rating;
      delete older.their_rating;
      delete older.rating_closes_at;
      signedIn({ [DETAIL]: () => json(200, older) });
      renderApp(`/bounties/${BOUNTY_ID}`);
      expect(await screen.findByTestId('bounty-detail')).toBeInTheDocument();
      expect(screen.queryByTestId('rating-card')).toBeNull();
      const open = { ...MAY_RATE, bounty: { ...MAY_RATE.bounty, status: 'pending_acceptance' as const } };
      expect(ratingState(open)).toBe('none');
    });

    it('the taker rates the poster', async () => {
      signedIn({
        [DETAIL]: () =>
          json(
            200,
            completed({
              my_role: 'taker',
              bounty: bounty(1, { status: 'completed', poster: { id: 'p', nickname: '林同学' } }),
            }),
          ),
      });
      renderApp(`/bounties/${BOUNTY_ID}`);
      await card();
      expect(screen.getByTestId('rating-intro')).toHaveTextContent('悬赏已完成，发起人：林同学。');
    });

    it('UTrust AI as taker: the poster rates it, and is told it rates nobody', async () => {
      signedIn({
        [DETAIL]: () =>
          json(
            200,
            completed({
              taker: { id: 'ai', nickname: 'UTrust AI' },
              bounty: bounty(1, {
                status: 'completed',
                mode: 'ai',
                poster: { id: USER.id, nickname: USER.nickname },
              }),
              my_rating: { stars: 5, created_at: inDays(-1) },
            }),
          ),
      });
      renderApp(`/bounties/${BOUNTY_ID}`);
      await card();
      expect(screen.getByTestId('rating-intro')).toHaveTextContent('接单人：UTrust AI');
      expect(screen.getByTestId('rating-theirs')).toHaveTextContent(AI_RATES_NOBODY);
    });
  });

  describe('moving from one bounty to another', () => {
    /** A link-like button inside the router, so the bounty route stays mounted and only its parameter changes. */
    function GoTo({ path, id }: { path: string; id: string }) {
      const navigate = useNavigate();
      return (
        <button type="button" data-testid={id} onClick={() => navigate(path)}>
          go
        </button>
      );
    }

    // B is opened first, so on the way back it comes from the cache: the page renders at once with the card
    // mounted, which is where state of A could leak (an uncached B shows the spinner and remounts anyway).
    it('rating bounty A and then opening bounty B shows B’s own form, not 「已评价」 of A', async () => {
      const B = bounty(2).id;
      signedIn({
        [DETAIL]: [
          () => json(200, MAY_RATE),
          () => json(200, completed({ my_rating: { stars: 5, created_at: inDays(0) } })),
        ],
        [RATE]: () => json(201, { ok: true }),
        [`GET /api/v1/bounties/${B}`]: () =>
          json(200, {
            ...MAY_RATE,
            bounty: { ...MAY_RATE.bounty, id: B, claim: { ...MAY_RATE.bounty.claim, title: '另一条' } },
          }),
      });
      render(
        <Providers>
          <MemoryRouter initialEntries={[`/bounties/${B}`]} future={routerFuture}>
            <AppRoutes />
            <GoTo id="go-a" path={`/bounties/${BOUNTY_ID}`} />
            <GoTo id="go" path={`/bounties/${B}`} />
          </MemoryRouter>
        </Providers>,
      );
      expect(await screen.findByRole('heading', { level: 1, name: '另一条' })).toBeInTheDocument();
      fireEvent.click(screen.getByTestId('go-a'));
      expect(await screen.findByRole('heading', { level: 1, name: '悬赏说法第 1 条' })).toBeInTheDocument();
      await card();
      fireEvent.click(star(5));
      fireEvent.click(submitButton());
      expect(await screen.findByTestId('rating-done')).toHaveTextContent('已评价 5 星');
      fireEvent.click(screen.getByTestId('go'));
      expect(await screen.findByRole('heading', { level: 1, name: '另一条' })).toBeInTheDocument();
      expect(await screen.findByTestId('rating-form')).toBeInTheDocument();
      expect(screen.queryByTestId('rating-done')).toBeNull();
      expect(star(5)).toHaveAttribute('aria-pressed', 'false');
    });
  });

  describe('the profile (我发起的, 公开主页)', () => {
    const PROFILE = `GET /api/v1/users/${USER.id}`;
    const publicProfile = (over: Partial<components['schemas']['PublicProfile']> = {}) => ({
      id: USER.id,
      nickname: USER.nickname,
      reputation: [],
      claims_count: 0,
      evidences_count: 0,
      certifications: [],
      ...over,
    });
    const page = <T,>(items: T[]) => ({
      items,
      page: 1,
      page_size: 20,
      total: items.length,
      has_more: false,
    });
    const id = (n: number) => bounty(n).id;
    const detailOf = (n: number, over: Partial<BountyDetail>) => {
      const d = completed(over);
      return {
        ...d,
        bounty: { ...d.bounty, id: id(n), claim: { ...d.bounty.claim, title: `悬赏说法第 ${n} 条` } },
      };
    };

    it('验收后评价回访 reads the 3 newest completed bounties I posted and shows a card for each open window', async () => {
      const api = signedIn({
        [PROFILE]: () => json(200, publicProfile()),
        'GET /api/v1/bounties': (c) =>
          c.query.get('status') === 'completed'
            ? json(
                200,
                page([
                  bounty(1, { status: 'completed' }),
                  bounty(2, { status: 'completed' }),
                  bounty(3, { status: 'completed' }),
                ]),
              )
            : json(200, page([])),
        [`GET /api/v1/bounties/${id(1)}`]: () => json(200, detailOf(1, {})),
        [`GET /api/v1/bounties/${id(2)}`]: () => json(200, detailOf(2, { rating_closes_at: inDays(-1) })),
        [`GET /api/v1/bounties/${id(3)}`]: () =>
          json(200, detailOf(3, { my_rating: { stars: 3, created_at: inDays(-1) } })),
      });
      renderApp(`/users/${USER.id}?tab=created`);
      const section = await screen.findByTestId('profile-ratings');
      await waitFor(() => expect(within(section).getAllByTestId('rating-card')).toHaveLength(2));
      const cards = within(section).getAllByTestId('rating-card');
      expect(within(cards[0]!).getByRole('link', { name: '悬赏说法第 1 条' })).toHaveAttribute(
        'href',
        `/bounties/${id(1)}`,
      );
      expect(cards[0]).toHaveAttribute('data-state', 'open');
      expect(cards[1]).toHaveAttribute('data-state', 'rated');
      // one heading for the section, none per card
      expect(within(section).getAllByRole('heading', { name: '验收后评价回访' })).toHaveLength(1);
      const list = api.to('GET', '/api/v1/bounties').find((c) => c.query.get('status') === 'completed')!;
      expect(list.query.get('mine')).toBe('posted');
      expect(list.query.get('page_size')).toBe('3');
    });

    it('rating from the profile card posts for that bounty', async () => {
      const api = signedIn({
        [PROFILE]: () => json(200, publicProfile()),
        'GET /api/v1/bounties': (c) =>
          c.query.get('status') === 'completed'
            ? json(200, page([bounty(1, { status: 'completed' })]))
            : json(200, page([])),
        [`GET /api/v1/bounties/${id(1)}`]: () => json(200, detailOf(1, {})),
        [`POST /api/v1/bounties/${id(1)}/ratings`]: () => json(201, { ok: true }),
      });
      renderApp(`/users/${USER.id}?tab=created`);
      await screen.findByTestId('rating-form');
      fireEvent.click(star(5));
      fireEvent.click(submitButton());
      expect(await screen.findByTestId('rating-done')).toHaveTextContent('已评价 5 星');
      expect(api.to('POST', `/api/v1/bounties/${id(1)}/ratings`)[0]!.body).toEqual({ stars: 5 });
    });

    it('409 on the profile card (the window closed meanwhile): the card stays with the server message and no form', async () => {
      const api = signedIn({
        [PROFILE]: () => json(200, publicProfile()),
        'GET /api/v1/bounties': (c) =>
          c.query.get('status') === 'completed'
            ? json(200, page([bounty(1, { status: 'completed' })]))
            : json(200, page([])),
        [`GET /api/v1/bounties/${id(1)}`]: [
          () => json(200, detailOf(1, {})),
          () => json(200, detailOf(1, { rating_closes_at: inDays(-1) })),
        ],
        [`POST /api/v1/bounties/${id(1)}/ratings`]: () =>
          apiError(409, 'ILLEGAL_STATE_TRANSITION', '评价期已结束'),
      });
      renderApp(`/users/${USER.id}?tab=created`);
      await screen.findByTestId('rating-form');
      fireEvent.click(star(2));
      fireEvent.click(submitButton());
      expect(await screen.findByTestId('rating-error')).toHaveTextContent('评价期已结束');
      await waitFor(() => expect(api.to('GET', `/api/v1/bounties/${id(1)}`)).toHaveLength(2));
      await waitFor(() => expect(screen.getByTestId('rating-card')).toHaveAttribute('data-state', 'closed'));
      expect(screen.getByTestId('rating-error')).toHaveTextContent('评价期已结束');
      expect(screen.queryByTestId('rating-form')).toBeNull();
      expect(screen.queryByTestId('ratings-empty')).toBeNull();
    });

    it('nothing to rate: one line', async () => {
      signedIn({
        [PROFILE]: () => json(200, publicProfile()),
        'GET /api/v1/bounties': () => json(200, page([])),
      });
      renderApp(`/users/${USER.id}?tab=created`);
      expect(await screen.findByTestId('ratings-empty')).toHaveTextContent('没有待评价的悬赏。');
    });

    it('公开主页 shows 服务评价 (mean and count) when count is above 0', async () => {
      signedIn({
        [PROFILE]: () => json(200, publicProfile({ service_rating: { count: 12, average: 4.6 } })),
      });
      renderApp(`/users/${USER.id}`);
      const s = await screen.findByTestId('profile-service-rating');
      expect(s.textContent).toBe('服务评价\u30004.6 / 5（12 单）服务评价与核实信誉分开计算。');
    });

    it('count 0 or absent: 还没有服务评价, no number', () => {
      expect(serviceRatingText({ count: 0 })).toBeNull();
      expect(serviceRatingText(undefined)).toBeNull();
      expect(serviceRatingText({ count: 3, average: 4 })).toBe('4.0 / 5（3 单）');
    });

    it('a guest reading the public profile sees 服务评价 too', async () => {
      mockFetch({
        [PROFILE]: () => json(200, publicProfile({ service_rating: { count: 2, average: 3.5 } })),
      });
      renderApp(`/users/${USER.id}`);
      expect(await screen.findByTestId('profile-service-rating')).toHaveTextContent('3.5 / 5（2 单）');
    });
  });
});
