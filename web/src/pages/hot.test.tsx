import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { bounty } from '../test/bounties';
import { claim, page } from '../test/claims';
import { REFRESH_TOKEN_KEY } from '../auth/session';
import { apiError, json, mockFetch, tokenPair } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);

const HOT = 'GET /api/v1/claims/hot';

describe('FR-CL-1 hot list', () => {
  it('a guest sees the list in the server order, without a token', async () => {
    // The server sorts by hot_score (ties newest first); the page must not re-sort, even by hot_score.
    const items = [claim(3, { hot_score: 1 }), claim(1, { hot_score: 50 }), claim(2, { hot_score: 50 })];
    const m = mockFetch({ [HOT]: () => json(200, page(items, 1, false)) });
    renderApp('/');
    const cards = await screen.findAllByTestId('claim-card');
    expect(cards.map((c) => within(c).getByRole('link').textContent)).toEqual([
      '说法标题第 3 条',
      '说法标题第 1 条',
      '说法标题第 2 条',
    ]);
    expect(within(cards[0]!).getByRole('link')).toHaveAttribute('href', `/claims/${items[0]!.id}`);
    // Laid out as the prototype Home.dc.html: heading, the two boxes, the sort switch, the list heading.
    expect(screen.getByRole('heading', { name: '查一查，这件事核实了吗' })).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: '按说法关键词搜索' })).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: '按网页地址查找' })).toBeInTheDocument();
    expect(
      screen.getByRole('heading', { name: '热点说法（按近期参与增长和新证据排序）' }),
    ).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /排序：热度/ })).toBeInTheDocument();
    expect(screen.getByTestId('result-title')).toHaveTextContent('热点说法（按近期参与增长和新证据排序）');
    const call = m.to('GET', '/api/v1/claims/hot')[0]!;
    expect(call.query.get('page')).toBe('1');
    expect(call.auth).toBeNull();
  });

  it('cards show evidence and comment counts but no vote numbers (no statistics before voting)', async () => {
    mockFetch({ [HOT]: () => json(200, page([claim(7, { vote_count: 987 })])) });
    renderApp('/');
    const card = await screen.findByTestId('claim-card');
    expect(card).toHaveTextContent('健康 · 证据 7 条 · 评论 14 条');
    expect(card).toHaveTextContent('健康');
    expect(card).toHaveTextContent('尚无定论');
    expect(card.textContent).not.toContain('987');
    expect(card.textContent).not.toMatch(/票|%/);
  });

  it('shows the verdict of a claim that has one', async () => {
    mockFetch({ [HOT]: () => json(200, page([claim(1, { verdict_state: 'final', verdict: 'refuted' })])) });
    renderApp('/');
    expect(await screen.findByText('定论：不实')).toBeInTheDocument();
  });

  it('an empty list shows 暂时没有热点 and the entry to start one; a guest gets the login prompt', async () => {
    const m = mockFetch({
      [HOT]: () => json(200, page([])),
      'POST /api/v1/events': () => json(202, { accepted: 1 }),
    });
    renderApp('/');
    expect(await screen.findByText('暂时没有热点')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: '发起核实' }));
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    await waitFor(() => expect(m.to('POST', '/api/v1/events')).toHaveLength(1));
    expect(m.to('POST', '/api/v1/events')[0]!.body).toMatchObject({
      events: [{ event_name: 'login_prompted', props: { trigger: 'create_claim' } }],
    });
    expect(screen.getByTestId('location').textContent).toBe('/');
  });

  it('发起核实 above a full list opens the create form for a signed-in user', async () => {
    localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
    mockFetch({
      'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
      [HOT]: () => json(200, page([claim(1), claim(2)])),
    });
    renderApp('/');
    await screen.findAllByTestId('claim-card');
    await screen.findByTestId('user-entry');
    fireEvent.click(screen.getByRole('button', { name: '发起核实' }));
    expect(await screen.findByRole('textbox', { name: '说法标题' })).toBeInTheDocument();
    expect(screen.getByTestId('location').textContent).toBe('/claims/new');
  });

  it('pages through the list with ?page=, at most 5 pages of 20', async () => {
    const m = mockFetch({
      [HOT]: (c) => json(200, page([claim(Number(c.query.get('page')))], Number(c.query.get('page')), true)),
    });
    renderApp('/?page=4');
    expect(await screen.findByText('说法标题第 4 条')).toBeInTheDocument();
    expect(screen.getByText('第 4 页')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /下一页/ }));
    expect(await screen.findByText('说法标题第 5 条')).toBeInTheDocument();
    expect(screen.getByTestId('location').textContent).toBe('/?page=5');
    // has_more is still true, but the list holds only the top 100.
    expect(screen.getByRole('button', { name: /下一页/ })).toBeDisabled();
    fireEvent.click(screen.getByRole('button', { name: /上一页/ }));
    expect(await screen.findByText('说法标题第 4 条')).toBeInTheDocument();
    expect(m.to('GET', '/api/v1/claims/hot').map((c) => c.query.get('page'))).toEqual(['4', '5']);
  });

  it('E35 a snapshot answer (Redis down, served from PostgreSQL) is shown the same way', async () => {
    // The server answers the same ClaimPage shape from its snapshot; the client cannot tell and must not need to.
    mockFetch({ [HOT]: () => json(200, page([claim(1), claim(2)], 1, false, null)) });
    renderApp('/');
    expect(await screen.findAllByTestId('claim-card')).toHaveLength(2);
    expect(screen.getByTestId('result-title')).toHaveTextContent('热点说法');
    expect(screen.queryByTestId('query-error')).toBeNull();
  });

  it('a page number out of range is clamped', async () => {
    const m = mockFetch({ [HOT]: () => json(200, page([claim(1)], 5, false)) });
    renderApp('/?page=99');
    await screen.findByText('说法标题第 1 条');
    expect(m.to('GET', '/api/v1/claims/hot')[0]!.query.get('page')).toBe('5');
  });

  it('a failed load shows the error and can retry', async () => {
    mockFetch({
      [HOT]: [
        () => apiError(500, 'INTERNAL', '服务器出错了'),
        () => apiError(500, 'INTERNAL', '服务器出错了'),
        () => json(200, page([claim(1)])),
      ],
    });
    renderApp('/');
    // App retries a 5xx once before showing the error.
    expect(await screen.findByText('服务器出错了', {}, { timeout: 3000 })).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /重\s*试/ }));
    expect(await screen.findByText('说法标题第 1 条')).toBeInTheDocument();
  });
});

describe('FR-CL-1 home page as the prototype (Home.dc.html)', () => {
  const LATEST = 'GET /api/v1/claims';

  it('排序：最新 lists the latest claims (searchClaims without a keyword) and pages without the 5-page cap', async () => {
    const m = mockFetch({
      [HOT]: () => json(200, page([claim(1)])),
      [LATEST]: (c) => {
        const p = Number(c.query.get('page'));
        return json(200, page([claim(10 + p)], p, true));
      },
    });
    renderApp('/');
    await screen.findByText('说法标题第 1 条');
    fireEvent.click(screen.getByRole('button', { name: /排序：热度/ }));
    expect(await screen.findByText('说法标题第 11 条')).toBeInTheDocument();
    expect(screen.getByTestId('location').textContent).toBe('/?sort=new');
    expect(screen.getByRole('button', { name: /排序：最新/ })).toBeInTheDocument();
    expect(screen.getByTestId('result-title')).toHaveTextContent('最新说法（按发起时间排序）');
    const call = m.to('GET', '/api/v1/claims')[0]!;
    expect(call.query.has('q')).toBe(false);
    expect(call.query.get('page_size')).toBe('20');
    expect(call.auth).toBeNull();
  });

  it('?sort=new&page=6 is not capped; switching back to 热度 starts on page 1', async () => {
    const m = mockFetch({
      [HOT]: () => json(200, page([claim(1)])),
      [LATEST]: (c) =>
        json(200, page([claim(Number(c.query.get('page')))], Number(c.query.get('page')), true)),
    });
    renderApp('/?sort=new&page=6');
    expect(await screen.findByText('说法标题第 6 条')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /下一页/ }));
    expect(await screen.findByText('说法标题第 7 条')).toBeInTheDocument();
    expect(screen.getByTestId('location').textContent).toBe('/?sort=new&page=7');
    fireEvent.click(screen.getByRole('button', { name: /排序：最新/ }));
    expect(await screen.findByText('说法标题第 1 条')).toBeInTheDocument();
    expect(screen.getByTestId('location').textContent).toBe('/');
    expect(m.to('GET', '/api/v1/claims/hot')[0]!.query.get('page')).toBe('1');
  });

  it('an empty latest list says 还没有说法', async () => {
    mockFetch({ [LATEST]: () => json(200, page([])) });
    renderApp('/?sort=new');
    expect(await screen.findByText('还没有说法')).toBeInTheDocument();
  });

  it('the 悬赏广场 box lists the newest 3 bounties of every state, with reward and state, for a guest', async () => {
    const m = mockFetch({
      [HOT]: () => json(200, page([claim(1)])),
      'GET /api/v1/bounties': () =>
        json(
          200,
          page([
            bounty(1, { status: 'pending_acceptance', reward: 200 }),
            bounty(2, { claim: { id: 'x', title: '长'.repeat(45), domain: 'health' } }),
            bounty(3, { status: 'in_progress', reward: 80 }),
          ]),
        ),
    });
    renderApp('/');
    const box = await screen.findByTestId('home-bounties');
    expect(box).toHaveTextContent('悬赏广场');
    const rows = await within(box).findAllByTestId('home-bounty');
    expect(rows).toHaveLength(3);
    expect(rows[0]).toHaveTextContent('悬赏说法第 1 条');
    expect(rows[0]).toHaveTextContent('200 积分 · 待验收');
    // Card titles over 40 characters are cut (spec 13.4 悬赏卡片).
    expect(rows[1]).toHaveTextContent(`${'长'.repeat(40)}…`);
    expect(rows[2]).toHaveTextContent('80 积分 · 进行中');
    expect(within(rows[0]!).getByRole('link')).toHaveAttribute('href', `/bounties/${bounty(1).id}`);
    expect(within(box).getByRole('link', { name: '查看全部悬赏' })).toHaveAttribute('href', '/bounties');
    const call = m.to('GET', '/api/v1/bounties')[0]!;
    expect(call.query.get('page_size')).toBe('3');
    expect(call.query.has('status')).toBe(false);
    expect(call.auth).toBeNull();
  });

  it('a failed or empty 悬赏广场 box never hides the claim list', async () => {
    mockFetch({
      [HOT]: () => json(200, page([claim(1)])),
      'GET /api/v1/bounties': () => apiError(400, 'VALIDATION_FAILED', '参数错误'),
    });
    renderApp('/');
    expect(await screen.findByText('悬赏暂时加载不出来，请稍后刷新')).toBeInTheDocument();
    expect(screen.getByText('说法标题第 1 条')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: '查看全部悬赏' })).toBeInTheDocument();
  });

  it('the side column stays mounted while the list loads, so a click on 发起核实 is not lost', async () => {
    let release!: () => void;
    const held = new Promise<void>((r) => (release = r));
    mockFetch({
      [HOT]: async () => {
        await held;
        return json(200, page([claim(1)]));
      },
      'GET /api/v1/bounties': () => json(200, page([bounty(1)])),
    });
    renderApp('/');
    const guide = await screen.findByTestId('start-claim');
    const box = await screen.findByTestId('home-bounties');
    expect(screen.getByTestId('result-title')).toHaveTextContent('正在查找…');
    release();
    expect(await screen.findByText('说法标题第 1 条')).toBeInTheDocument();
    expect(guide.isConnected).toBe(true);
    expect(box.isConnected).toBe(true);
    expect(screen.getByTestId('start-claim')).toBe(guide);
  });

  it('an empty 悬赏广场 box says 还没有悬赏', async () => {
    mockFetch({
      [HOT]: () => json(200, page([claim(1)])),
      'GET /api/v1/bounties': () => json(200, page([])),
    });
    renderApp('/');
    expect(await screen.findByText('还没有悬赏')).toBeInTheDocument();
  });

  it('the state badge of each verdict state', async () => {
    mockFetch({
      [HOT]: () =>
        json(
          200,
          page([
            claim(1),
            claim(2, { verdict_state: 'in_review' }),
            claim(3, { verdict_state: 'provisional', verdict: 'supported' }),
            claim(4, { verdict_state: 'final', verdict: 'refuted' }),
          ]),
        ),
    });
    renderApp('/');
    const cards = await screen.findAllByTestId('claim-card');
    expect(cards.map((c) => c.querySelector('.ant-tag')!.textContent)).toEqual([
      '尚无定论',
      '评审中',
      '暂定：属实',
      '定论：不实',
    ]);
  });
});
