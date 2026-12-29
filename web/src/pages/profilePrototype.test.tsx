import { cleanup, fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import type { components } from '../api/schema';
import { REFRESH_TOKEN_KEY } from '../auth/session';
import { PROFILE_FLOW_TEXT, progressFill, scoredDomains, tabParam } from '../lib/profileLabels';
import { bounty } from '../test/bounties';
import { apiError, json, mockFetch, tokenPair, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';
import { USER } from '../test/users';
import { POINTS_RULE_TEXT } from './UserProfilePage';

beforeEach(resetAll);

type PublicProfile = components['schemas']['PublicProfile'];

const OTHER_ID = '01HZ8K3M5Q7R9T1V3X5Z7B9Q01';
const OWN_PATH = `/users/${USER.id}`;
const PROFILE = `GET /api/v1/users/${USER.id}`;
const OTHER = `GET /api/v1/users/${OTHER_ID}`;
const BOUNTIES = 'GET /api/v1/bounties';

function profile(over: Partial<PublicProfile> = {}): PublicProfile {
  return {
    id: USER.id,
    nickname: USER.nickname,
    reputation: [
      { domain: 'health', score: 56 },
      { domain: 'livelihood', score: 82 },
      { domain: 'technology', score: 0 },
    ],
    claims_count: 3,
    evidences_count: 7,
    certifications: ['实名已认证', '民生领域贡献者'],
    ...over,
  };
}

const page = <T,>(items: T[], n = 1, has_more = false) => ({
  items,
  page: n,
  page_size: 20,
  total: items.length,
  has_more,
});

function signedIn(handlers: Record<string, Handler | Handler[]> = {}) {
  localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
  // 验收后评价回访 on 我发起的 (FR-BT-8) reads `status=completed`; these tests are about the lists, so it gets
  // nothing to rate (rating.test.tsx covers the card).
  const lists = handlers[BOUNTIES];
  const bounties: Handler | undefined =
    typeof lists === 'function'
      ? (c) => (c.query.get('status') === 'completed' ? json(200, page([])) : lists(c))
      : undefined;
  return mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    [PROFILE]: () => json(200, profile()),
    [OTHER]: () => json(200, profile({ id: OTHER_ID, nickname: '林同学', certifications: [] })),
    ...handlers,
    ...(bounties ? { [BOUNTIES]: bounties } : {}),
  });
}

/** The calls of the two bounty lists (我发起的悬赏, 我的悬赏接单), without the rating card's `status=completed`. */
const ownLists = (api: ReturnType<typeof signedIn>) =>
  api.to('GET', '/api/v1/bounties').filter((c) => c.query.get('status') === null);

const OWN_TABS = [
  '公开主页',
  '我发起的（仅自己可见）',
  '我的记录（仅自己可见）',
  '我的收藏（仅自己可见）',
  '通知（仅自己可见）',
  '我的账户（仅自己可见）',
  '积分商城（仅自己可见）',
];

const tabLabels = () =>
  within(screen.getByTestId('profile-tabs'))
    .getAllByRole('button')
    .map((b) => b.textContent);

const pressed = () =>
  within(screen.getByTestId('profile-tabs'))
    .getAllByRole('button')
    .filter((b) => b.getAttribute('aria-pressed') === 'true')
    .map((b) => b.textContent);

const location = () => screen.getByTestId('location').textContent;

function follows(a: Element, b: Element) {
  return Boolean(a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING);
}

async function header(nickname = USER.nickname) {
  return screen.findByRole('heading', { level: 1, name: nickname });
}

describe('FR-AC-7 profile page as the prototype Profile.dc.html (CI-O-004)', () => {
  it('own page: nickname, certifications, then the seven tabs in the prototype order, 公开主页 current', async () => {
    signedIn();
    renderApp(OWN_PATH);
    const h1 = await header();
    await waitFor(() => expect(tabLabels()).toEqual(OWN_TABS));
    expect(screen.getByTestId('profile-certifications')).toHaveTextContent(
      '认证：实名已认证 · 民生领域贡献者',
    );
    expect(follows(h1, screen.getByTestId('profile-tabs'))).toBe(true);
    expect(pressed()).toEqual(['公开主页']);
  });

  it('公开主页: one row per scored domain, highest first; 0 is not listed; the counts; 服务评价; the sections not built', async () => {
    signedIn();
    renderApp(OWN_PATH);
    await header();
    const rows = await screen.findAllByTestId('reputation-row');
    expect(rows.map((r) => r.textContent)).toEqual(['民生82', '健康56']);
    expect(screen.queryByText('科技')).toBeNull();
    expect(screen.getByTestId('profile-counts')).toHaveTextContent('发起说法 3 条 · 提交证据 7 条');
    // FR-BT-8: a server without `service_rating` (this fixture) shows that there is none yet.
    expect(screen.getByTestId('profile-service-rating').textContent).toBe(
      '服务评价\u3000还没有服务评价服务评价与核实信誉分开计算。',
    );
    expect(screen.getByTestId('soon-history')).toHaveTextContent('历史贡献即将开放');
    // Nothing that looks like data where the server has none.
    expect(screen.queryByText(/4\.6 \/ 5/)).toBeNull();
  });

  it('公开主页 without any scored domain says so', async () => {
    signedIn({ [PROFILE]: () => json(200, profile({ reputation: [], certifications: [] })) });
    renderApp(OWN_PATH);
    await header();
    expect(screen.getByTestId('profile-reputation')).toHaveTextContent('还没有领域信誉');
    expect(screen.queryAllByTestId('reputation-row')).toHaveLength(0);
    expect(screen.getByTestId('profile-certifications')).toHaveTextContent('认证：暂无');
  });

  it("another user's page shows only 公开主页, ignores ?tab= and asks for no own list", async () => {
    const api = signedIn();
    renderApp(`/users/${OTHER_ID}?tab=created`);
    await header('林同学');
    await waitFor(() => expect(tabLabels()).toEqual(['公开主页']));
    expect(screen.getByTestId('profile-tab-pub')).toBeInTheDocument();
    expect(screen.queryByTestId('profile-posted')).toBeNull();
    expect(api.to('GET', '/api/v1/bounties')).toHaveLength(0);
    expect(api.to('GET', '/api/v1/wallet')).toHaveLength(0);
  });

  it('a guest can open a public profile: only 公开主页, no login prompt, no own list (FR-AC-8)', async () => {
    const api = mockFetch({
      'POST /api/v1/events': () => json(202, { accepted: 1 }),
      [PROFILE]: () => json(200, profile()),
    });
    renderApp(`${OWN_PATH}?tab=mine`);
    await header();
    expect(tabLabels()).toEqual(['公开主页']);
    expect(await screen.findAllByTestId('reputation-row')).toHaveLength(2);
    expect(api.to('GET', `/api/v1/users/${USER.id}`)[0]!.auth).toBeNull();
    expect(api.to('GET', '/api/v1/bounties')).toHaveLength(0);
    expect(api.to('GET', '/api/v1/wallet')).toHaveLength(0);
    expect(screen.queryByText('完整功能请登录')).toBeNull();
  });

  it('a user who does not exist: the 404 page', async () => {
    signedIn({ [OTHER]: () => apiError(404, 'NOT_FOUND', '内容不存在') });
    renderApp(`/users/${OTHER_ID}`);
    expect(await screen.findByText('页面不存在')).toBeInTheDocument();
    expect(screen.queryByTestId('profile-tabs')).toBeNull();
  });

  it('own page: 「设置」 sits in the header right of the name, before the tabs, a link to /settings', async () => {
    signedIn();
    renderApp(OWN_PATH);
    const h1 = await header();
    const link = await screen.findByRole('link', { name: '设置' });
    expect(link).toHaveAttribute('href', '/settings');
    expect(screen.getByTestId('profile-header')).toContainElement(link);
    expect(follows(h1, link)).toBe(true);
    expect(follows(link, screen.getByTestId('profile-tabs'))).toBe(true);
    // 设置 and 仲裁 (FR-AC-7) of the prototype's header links are built (CI-D-010).
    for (const name of ['认证申请', '联系审核团队']) expect(screen.queryByText(name)).toBeNull();
  });

  it('own page: a click on 「设置」 opens the settings page inside the app', async () => {
    signedIn();
    renderApp(OWN_PATH);
    await header();
    fireEvent.click(await screen.findByRole('link', { name: '设置' }), { button: 0 });
    await waitFor(() => expect(location()).toBe('/settings'));
  });

  it('own page: a ctrl-click on 「设置」 is left to the browser (new tab), the app does not move', async () => {
    signedIn();
    renderApp(OWN_PATH);
    await header();
    const link = await screen.findByRole('link', { name: '设置' });
    // Record whether the app prevented the default, then stop jsdom's own navigation (it is not implemented and
    // would log into a later test).
    let preventedByApp: boolean | null = null;
    const probe = (e: Event) => {
      preventedByApp = e.defaultPrevented;
      e.preventDefault();
    };
    window.addEventListener('click', probe);
    try {
      fireEvent.click(link, { button: 0, ctrlKey: true });
    } finally {
      window.removeEventListener('click', probe);
    }
    expect(preventedByApp).toBe(false);
    expect(location()).toBe(OWN_PATH);
  });

  it("another user's page and a guest have no 「设置」", async () => {
    signedIn();
    renderApp(`/users/${OTHER_ID}`);
    await header('林同学');
    expect(screen.queryByRole('link', { name: '设置' })).toBeNull();
    expect(screen.queryByTestId('profile-settings')).toBeNull();
    cleanup();

    resetAll();
    mockFetch({
      'POST /api/v1/events': () => json(202, { accepted: 1 }),
      [PROFILE]: () => json(200, profile()),
    });
    renderApp(OWN_PATH);
    await header();
    expect(screen.queryByRole('link', { name: '设置' })).toBeNull();
    expect(screen.queryByTestId('profile-settings')).toBeNull();
  });

  it('another failure is an error with 重试, not the 404 page', async () => {
    signedIn({ [OTHER]: () => apiError(500, 'INTERNAL', '服务器开小差了') });
    renderApp(`/users/${OTHER_ID}`);
    expect(await screen.findByTestId('query-error', {}, { timeout: 3000 })).toHaveTextContent(
      '服务器开小差了',
    );
    expect(screen.queryByText('页面不存在')).toBeNull();
  });

  it('我发起的: 我发起的悬赏 from mine=posted, each row with the bar, the flow line and 当前：<state>', async () => {
    const api = signedIn({
      [BOUNTIES]: () =>
        json(
          200,
          page([
            bounty(1, { status: 'pending_acceptance', reward: 200 }),
            bounty(2, { status: 'refunded', reward: 60 }),
          ]),
        ),
    });
    renderApp(OWN_PATH);
    await header();
    fireEvent.click(screen.getByRole('button', { name: '我发起的（仅自己可见）' }));
    expect(location()).toBe(`${OWN_PATH}?tab=created`);
    const rows = await screen.findAllByTestId('profile-bounty');
    const call = ownLists(api)[0]!;
    expect(call.query.get('mine')).toBe('posted');
    expect(call.query.get('page')).toBe('1');
    expect(call.query.get('page_size')).toBe('20');
    expect(call.query.get('status')).toBeNull();

    const first = rows[0]!;
    expect(within(first).getByRole('link', { name: '悬赏说法第 1 条' })).toHaveAttribute(
      'href',
      `/bounties/${bounty(1).id}`,
    );
    expect(within(first).getByText(PROFILE_FLOW_TEXT)).toBeInTheDocument();
    expect(within(first).getByTestId('bounty-now').textContent).toBe('当前：待验收　200 积分');
    const bar = within(first).getByTestId('bounty-progress');
    expect(bar).toHaveAttribute('aria-hidden', 'true');
    expect(bar.querySelectorAll('[data-filled="true"]')).toHaveLength(4);
    expect(bar).toHaveAttribute('data-muted', 'false');
    expect(within(rows[1]!).getByTestId('bounty-now').textContent).toBe('当前：已退款　60 积分');
    // An end that is not 已完成 fills the bar muted (the list has no timeline to tell how far it got).
    const ended = within(rows[1]!).getByTestId('bounty-progress');
    expect(ended.querySelectorAll('[data-filled="true"]')).toHaveLength(5);
    expect(ended).toHaveAttribute('data-muted', 'true');
    // The section headings are h2, so a screen reader can jump to them.
    expect(screen.getByRole('heading', { level: 2, name: '我发起的悬赏' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { level: 2, name: '我发起的说法' })).toBeInTheDocument();

    // FR-BT-8: 验收后评价回访 is built; nothing completed to rate here.
    expect(await screen.findByTestId('ratings-empty')).toHaveTextContent('没有待评价的悬赏。');
    expect(screen.getByRole('heading', { level: 2, name: '验收后评价回访' })).toBeInTheDocument();
  });

  it('我发起的 paging asks for page 2 and keeps the tab; another tab starts on page 1', async () => {
    const api = signedIn({
      [BOUNTIES]: (c) =>
        c.query.get('page') === '2'
          ? json(200, page([bounty(21)], 2, false))
          : json(200, page([bounty(1)], 1, true)),
    });
    renderApp(`${OWN_PATH}?tab=created`);
    await screen.findAllByTestId('profile-bounty');
    fireEvent.click(screen.getByRole('button', { name: '下一页' }));
    expect(await screen.findByText('悬赏说法第 21 条')).toBeInTheDocument();
    expect(location()).toBe(`${OWN_PATH}?tab=created&page=2`);
    expect(ownLists(api).map((c) => c.query.get('page'))).toEqual(['1', '2']);
    expect(screen.getByRole('button', { name: '下一页' })).toBeDisabled();
    // Another tab starts on its first page.
    fireEvent.click(screen.getByRole('button', { name: '我的记录（仅自己可见）' }));
    expect(location()).toBe(`${OWN_PATH}?tab=records`);
  });

  it('我发起的 empty', async () => {
    signedIn({ [BOUNTIES]: () => json(200, page([])) });
    renderApp(`${OWN_PATH}?tab=created`);
    expect(await screen.findByTestId('profile-bounties-empty')).toHaveTextContent('还没有发起过悬赏。');
    expect(screen.queryAllByTestId('profile-bounty')).toHaveLength(0);
  });

  it('我的记录: 我的悬赏接单 (mine=taken, no flow line); 我的评论 is 即将开放', async () => {
    const api = signedIn({
      [BOUNTIES]: () => json(200, page([bounty(3, { status: 'in_progress', reward: 90 })])),
    });
    renderApp(`${OWN_PATH}?tab=records`);
    const [row] = await screen.findAllByTestId('profile-bounty');
    expect(api.to('GET', '/api/v1/bounties')[0]!.query.get('mine')).toBe('taken');
    expect(within(row!).getByTestId('bounty-now').textContent).toBe('当前：进行中　90 积分');
    expect(within(row!).queryByText(PROFILE_FLOW_TEXT)).toBeNull();
    expect(within(screen.getByTestId('profile-taken')).getByText('我的悬赏接单')).toBeInTheDocument();
    expect(screen.getByTestId('soon-my-comments')).toHaveTextContent('我的评论即将开放');
  });

  it('我的记录 empty', async () => {
    signedIn({ [BOUNTIES]: () => json(200, page([])) });
    renderApp(`${OWN_PATH}?tab=records`);
    expect(await screen.findByTestId('profile-bounties-empty')).toHaveTextContent('还没有接过悬赏。');
  });

  it('我的账户: the balance, 冻结中, 去充值 to the top-up page, the rule line, and a link to the wallet entries', async () => {
    const api = signedIn({
      'GET /api/v1/wallet': () =>
        json(200, { available: 520, frozen: 260, updated_at: '2026-12-22T09:00:00Z' }),
    });
    renderApp(`${OWN_PATH}?tab=mine`);
    expect(await screen.findByTestId('profile-available')).toHaveTextContent('520');
    expect(screen.getByTestId('profile-frozen')).toHaveTextContent('冻结中 260');
    const account = screen.getByTestId('profile-account');
    expect(within(account).getByText(POINTS_RULE_TEXT)).toBeInTheDocument();
    expect(screen.getByRole('link', { name: '在我的积分页查看积分流水' })).toHaveAttribute('href', '/wallet');
    // No second ledger list on this page.
    expect(api.to('GET', '/api/v1/wallet/ledger')).toHaveLength(0);
    fireEvent.click(within(account).getByRole('button', { name: /去充值/ }));
    await waitFor(() => expect(location()).toBe('/wallet/topup'));
  });

  it('我的账户 with zero points', async () => {
    signedIn({
      'GET /api/v1/wallet': () => json(200, { available: 0, frozen: 0, updated_at: '2026-12-22T09:00:00Z' }),
    });
    renderApp(`${OWN_PATH}?tab=mine`);
    expect(await screen.findByTestId('profile-available')).toHaveTextContent('0');
    expect(screen.getByTestId('profile-frozen')).toHaveTextContent('冻结中 0');
  });

  it.each([['shop', '积分商城（仅自己可见）']])(
    'the tab %s is built now (FR-AC-4): the shop, and only its three reads',
    async (id, label) => {
      const api = signedIn({
        'GET /api/v1/wallet': () =>
          json(200, { available: 520, frozen: 0, updated_at: '2026-12-22T09:00:00Z' }),
        'GET /api/v1/shop': () => json(200, []),
        'GET /api/v1/shop/orders': () => json(200, page([])),
      });
      renderApp(`${OWN_PATH}?tab=${id}`);
      await header();
      await waitFor(() => expect(pressed()).toEqual([label]));
      expect(await screen.findByTestId('shop-orders-empty')).toBeInTheDocument();
      expect(screen.queryByTestId(`soon-tab-${id}`)).toBeNull();
      expect(screen.getByTestId(`profile-tab-${id}`)).toHaveAttribute('data-built', 'true');
      // the header's red dot (FR-AC-5) reads the notifications on every signed-in page; the own page's 仲裁 entry
      // reads getMe and one row of listMyArbitrations (FR-AC-7)
      const own = (p: string) =>
        ![
          '/api/v1/events',
          '/api/v1/auth/refresh',
          '/api/v1/notifications',
          '/api/v1/me',
          '/api/v1/arbitrations',
        ].includes(p);
      expect(
        api.calls
          .filter((c) => own(c.path))
          .map((c) => c.path)
          .sort(),
      ).toEqual([`/api/v1/users/${USER.id}`, '/api/v1/wallet', '/api/v1/shop', '/api/v1/shop/orders'].sort());
    },
  );
});

describe('FR-AC-7 profile helpers', () => {
  it('tabParam: unknown or foreign tabs fall back to 公开主页', () => {
    expect(tabParam('created', true)).toBe('created');
    expect(tabParam('created', false)).toBe('pub');
    expect(tabParam('toString', true)).toBe('pub');
    expect(tabParam(null, true)).toBe('pub');
  });

  it('progressFill: the happy path fills step by step; a send-back state fills four; an end fills five', () => {
    expect(progressFill('open')).toEqual({ filled: 1, muted: false });
    expect(progressFill('ai_precheck')).toEqual({ filled: 3, muted: false });
    expect(progressFill('rejected')).toEqual({ filled: 4, muted: false });
    expect(progressFill('arbitrating')).toEqual({ filled: 4, muted: false });
    expect(progressFill('completed')).toEqual({ filled: 5, muted: false });
    expect(progressFill('refunded')).toEqual({ filled: 5, muted: true });
    expect(progressFill('cancelled')).toEqual({ filled: 5, muted: true });
  });

  it('scoredDomains drops 0 and sorts highest first', () => {
    expect(
      scoredDomains([
        { domain: 'health', score: 0 },
        { domain: 'finance', score: 10 },
        { domain: 'other', score: 30 },
      ]).map((r) => r.domain),
    ).toEqual(['other', 'finance']);
  });
});
