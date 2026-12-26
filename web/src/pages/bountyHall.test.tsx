import { act, cleanup, fireEvent, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { session } from '../api/client';
import { REFRESH_TOKEN_KEY } from '../auth/session';
import { cardTitle, hallRuleText, hallTimeText } from '../lib/bountyLabels';
import { bounty } from '../test/bounties';
import { CLAIM_ID, page } from '../test/claims';
import { USER, apiError, json, mockFetch, tokenPair, type Call, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';
import { AI_ONLY_TEXT, FILTER_EMPTY_TEXT, TAKEN_TEXT } from './BountyHallPage';

beforeEach(resetAll);
afterEach(() => vi.useRealTimers());

const LIST = 'GET /api/v1/bounties';
const B1 = bounty(1);
const TAKE = `POST /api/v1/bounties/${B1.id}/take`;
const HOUR = 60 * 60 * 1000;
/** 46 hours before `bounty()`'s deadline, 2026-12-25T08:00:00Z. */
const NOW = new Date('2026-12-23T10:00:00Z');

/** Only `Date` is fake: timers stay real for React Query and `waitFor`. */
function at(now: Date) {
  vi.useFakeTimers({ toFake: ['Date'] });
  vi.setSystemTime(now);
}

/** Two-character Ant Design buttons get a space between the characters. */
const name = (label: string) => new RegExp(`^${Array.from(label).join('\\s*')}$`);

function deferred<T>() {
  let resolve!: (v: T) => void;
  const promise = new Promise<T>((r) => (resolve = r));
  return { promise, resolve };
}

function events(calls: Call[], eventName: string) {
  return calls
    .filter((c) => c.path === '/api/v1/events')
    .flatMap((c) => (c.body as { events: Record<string, unknown>[] }).events)
    .filter((e) => e.event_name === eventName);
}

function guest(handlers: Record<string, Handler | Handler[]>) {
  return mockFetch({ 'POST /api/v1/events': () => json(202, { accepted: 1 }), ...handlers });
}

function signedIn(handlers: Record<string, Handler | Handler[]>, user = USER) {
  localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
  return mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2, user)),
    'POST /api/v1/auth/logout': () => new Response(null, { status: 204 }),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    ...handlers,
  });
}

async function rows() {
  return screen.findAllByTestId('bounty-card');
}

/** Clicks 「接单」 in a row, then 「确定」 in the confirm. */
async function take(row: HTMLElement) {
  fireEvent.click(within(row).getByRole('button', { name: name('接单') }));
  const tip = await screen.findByRole('tooltip');
  fireEvent.click(within(tip).getByRole('button', { name: name('确定') }));
}

describe('FR-BT-1 悬赏广场 (prototype Plaza.dc.html)', { timeout: 20_000 }, () => {
  it('?status= that is not a state (even a prototype name) falls back to 「待接单」', async () => {
    const m = guest({ [LIST]: () => json(200, page([B1])) });
    renderApp('/bounties?status=toString&domain=constructor');
    await rows();
    const q = m.to('GET', '/api/v1/bounties')[0]!.query;
    expect(q.get('status')).toBe('open');
    expect(q.has('domain')).toBe(false);
  });

  it('a guest reads the hall without a token: 「待接单」 only by default, in the server order, 20 per page', async () => {
    at(NOW);
    const m = guest({
      [LIST]: () => json(200, page([B1, bounty(2, { mode: 'ai', min_reputation: 0 })])),
    });
    renderApp('/bounties');
    expect(await screen.findByRole('heading', { level: 1, name: '悬赏广场' })).toBeInTheDocument();
    const cards = await rows();
    // Shown exactly in the order the server sends (the server sorts newest first).
    expect(cards.map((c) => within(c).getByTestId('bounty-reward').textContent)).toEqual([
      '100 积分',
      '200 积分',
    ]);
    const [human, ai] = cards as [HTMLElement, HTMLElement];
    expect(within(human).getByRole('link', { name: '悬赏说法第 1 条' })).toHaveAttribute(
      'href',
      `/bounties/${B1.id}`,
    );
    expect(human).toHaveTextContent('待接单');
    expect(within(human).getByTestId('bounty-meta')).toHaveTextContent(
      '健康 · 剩 46 小时截止 · 发起人 悬赏人乙',
    );
    expect(within(human).getByTestId('bounty-rule')).toHaveTextContent(
      '由真人核实，需要 健康 领域信誉 ≥ 20 · 截止 2026/12/25 16:00',
    );
    expect(within(human).getByRole('button', { name: name('接单') })).toBeInTheDocument();
    expect(within(ai).getByTestId('bounty-rule')).toHaveTextContent('由 UTrust AI 核实');
    expect(within(ai).getByRole('button', { name: 'AI 自动处理' })).toBeInTheDocument();
    const sent = m.to('GET', '/api/v1/bounties');
    expect(sent[0]!.auth).toBeNull();
    expect(sent[0]!.query.get('status')).toBe('open');
    expect(sent[0]!.query.get('page_size')).toBe('20');
    // The 待接单 chip is the pressed one.
    const chips = screen.getByTestId('status-chips');
    expect(within(chips).getByRole('button', { name: '待接单' })).toHaveAttribute('aria-pressed', 'true');
    expect(within(chips).getByRole('button', { name: name('全部') })).toHaveAttribute(
      'aria-pressed',
      'false',
    );
  });

  it('the time part: hours under 48, whole days from there, rounded down; 等待发起人验收; nothing when ended', () => {
    const now = NOW.getTime();
    const iso = (ms: number) => new Date(now + ms).toISOString();
    expect(hallTimeText('open', iso(46 * HOUR + 59 * 60_000), now)).toBe('剩 46 小时截止');
    expect(hallTimeText('in_progress', iso(47 * HOUR + 59 * 60_000), now)).toBe('剩 47 小时截止');
    expect(hallTimeText('open', iso(48 * HOUR), now)).toBe('剩 2 天截止');
    expect(hallTimeText('open', iso(29 * 24 * HOUR + 23 * HOUR), now)).toBe('剩 29 天截止');
    expect(hallTimeText('open', iso(59 * 60_000), now)).toBe('不到 1 小时截止');
    expect(hallTimeText('in_progress', iso(0), now)).toBe('已过截止时间');
    expect(hallTimeText('open', iso(-HOUR), now)).toBe('已过截止时间');
    expect(hallTimeText('pending_acceptance', iso(-HOUR), now)).toBe('等待发起人验收');
    for (const s of ['ai_precheck', 'rejected', 'arbitrating', 'completed', 'refunded', 'cancelled'] as const)
      expect(hallTimeText(s, iso(HOUR), now)).toBeNull();
    expect(hallTimeText('open', 'not a time', now)).toBeNull();
    expect(hallRuleText('human', 0, '健康')).toBe('由真人核实');
    expect(hallRuleText('human', 60, '健康')).toBe('由真人核实，需要 健康 领域信誉 ≥ 60');
    expect(hallRuleText('ai', 60, '健康')).toBe('由 UTrust AI 核实');
  });

  it('rows that are not 待接单 show 「查看详情」 and the state; 待验收 says it waits for the poster', async () => {
    at(NOW);
    guest({
      [LIST]: () =>
        json(
          200,
          page([
            bounty(1, { status: 'in_progress' }),
            bounty(2, { status: 'pending_acceptance' }),
            bounty(3, { status: 'completed' }),
          ]),
        ),
    });
    renderApp('/bounties?status=all');
    const [doing, review, done] = (await rows()) as [HTMLElement, HTMLElement, HTMLElement];
    expect(within(doing).getByTestId('bounty-meta')).toHaveTextContent(
      '健康 · 剩 46 小时截止 · 发起人 悬赏人乙',
    );
    expect(within(review).getByTestId('bounty-meta')).toHaveTextContent(
      '健康 · 等待发起人验收 · 发起人 悬赏人乙',
    );
    expect(within(done).getByTestId('bounty-meta').textContent).toBe('健康 · 发起人 悬赏人乙');
    expect(done).toHaveTextContent('已完成');
    for (const r of [doing, review, done]) {
      expect(within(r).getByRole('button', { name: '查看详情' })).toBeInTheDocument();
      expect(within(r).queryByRole('button', { name: name('接单') })).toBeNull();
    }
  });

  it('a title over 40 characters ends with an ellipsis', async () => {
    const long = '很'.repeat(45);
    guest({
      [LIST]: () => json(200, page([bounty(1, { claim: { id: CLAIM_ID, title: long, domain: 'health' } })])),
    });
    renderApp('/bounties');
    const [card] = await rows();
    expect(card).toHaveTextContent(`${'很'.repeat(40)}…`);
    expect(card).not.toHaveTextContent('很'.repeat(41));
    expect(cardTitle('短标题')).toBe('短标题');
  });

  it('the state chips, 「其他状态」 and the domain filter go into the address and the request; the page resets', async () => {
    const m = guest({ [LIST]: () => json(200, page([B1], 1, true)) });
    renderApp('/bounties?page=2');
    await rows();
    expect(m.to('GET', '/api/v1/bounties').at(-1)!.query.get('page')).toBe('2');
    const chips = screen.getByTestId('status-chips');

    fireEvent.click(within(chips).getByRole('button', { name: name('全部') }));
    await waitFor(() => expect(screen.getByTestId('location').textContent).toBe('/bounties?status=all'));
    await waitFor(() => expect(m.to('GET', '/api/v1/bounties').at(-1)!.query.has('status')).toBe(false));
    expect(m.to('GET', '/api/v1/bounties').at(-1)!.query.get('page')).toBe('1');
    expect(within(chips).getByRole('button', { name: name('全部') })).toHaveAttribute('aria-pressed', 'true');

    fireEvent.click(within(chips).getByRole('button', { name: '进行中' }));
    await waitFor(() =>
      expect(m.to('GET', '/api/v1/bounties').at(-1)!.query.get('status')).toBe('in_progress'),
    );

    fireEvent.mouseDown(within(chips).getByRole('combobox', { name: '其他状态' }));
    fireEvent.click(await screen.findByTitle('仲裁中'));
    await waitFor(() =>
      expect(m.to('GET', '/api/v1/bounties').at(-1)!.query.get('status')).toBe('arbitrating'),
    );
    // No chip is pressed for a state that only the picker has.
    for (const c of within(chips).getAllByRole('button')) expect(c).toHaveAttribute('aria-pressed', 'false');

    fireEvent.mouseDown(screen.getByRole('combobox', { name: '领域' }));
    fireEvent.click(await screen.findByTitle('财经'));
    await waitFor(() => expect(m.to('GET', '/api/v1/bounties').at(-1)!.query.get('domain')).toBe('finance'));
    expect(screen.getByTestId('location').textContent).toBe('/bounties?status=arbitrating&domain=finance');

    fireEvent.click(within(chips).getByRole('button', { name: '待接单' }));
    await waitFor(() => expect(screen.getByTestId('location').textContent).toBe('/bounties?domain=finance'));
    expect(m.to('GET', '/api/v1/bounties').at(-1)!.query.get('status')).toBe('open');
  });

  it('CI-C-011 the page opens with 核实方式 不限 and 排序：最新发布, and sends neither mode nor sort', async () => {
    const m = guest({ [LIST]: () => json(200, page([B1])) });
    renderApp('/bounties');
    await rows();
    const q = m.to('GET', '/api/v1/bounties')[0]!.query;
    expect(q.has('mode')).toBe(false);
    expect(q.has('sort')).toBe(false);
    const modes = screen.getByTestId('mode-chips');
    expect(within(modes).getByText('核实方式')).toBeInTheDocument();
    expect(within(modes).getByRole('button', { name: name('不限') })).toHaveAttribute('aria-pressed', 'true');
    expect(within(modes).getByRole('button', { name: '真人核实' })).toHaveAttribute('aria-pressed', 'false');
    expect(within(modes).getByRole('button', { name: 'UTrust AI' })).toHaveAttribute('aria-pressed', 'false');
    expect(screen.getByTestId('sort-button')).toHaveTextContent('排序：最新发布');
  });

  it('CI-C-011 the 核实方式 chips send mode, go into the address and reset the page; 不限 removes it', async () => {
    const m = guest({ [LIST]: () => json(200, page([B1], 1, true)) });
    renderApp('/bounties?domain=health&page=3');
    await rows();
    expect(m.to('GET', '/api/v1/bounties').at(-1)!.query.get('page')).toBe('3');
    const modes = screen.getByTestId('mode-chips');

    fireEvent.click(within(modes).getByRole('button', { name: '真人核实' }));
    await waitFor(() =>
      expect(screen.getByTestId('location').textContent).toBe('/bounties?domain=health&mode=human'),
    );
    await waitFor(() => expect(m.to('GET', '/api/v1/bounties').at(-1)!.query.get('mode')).toBe('human'));
    let q = m.to('GET', '/api/v1/bounties').at(-1)!.query;
    expect(q.get('page')).toBe('1');
    // The other filters stay.
    expect(q.get('domain')).toBe('health');
    expect(q.get('status')).toBe('open');
    expect(within(modes).getByRole('button', { name: '真人核实' })).toHaveAttribute('aria-pressed', 'true');
    expect(within(modes).getByRole('button', { name: name('不限') })).toHaveAttribute(
      'aria-pressed',
      'false',
    );

    fireEvent.click(within(modes).getByRole('button', { name: 'UTrust AI' }));
    await waitFor(() => expect(m.to('GET', '/api/v1/bounties').at(-1)!.query.get('mode')).toBe('ai'));
    expect(screen.getByTestId('location').textContent).toBe('/bounties?domain=health&mode=ai');

    fireEvent.click(screen.getByRole('button', { name: '下一页' }));
    await waitFor(() => expect(m.to('GET', '/api/v1/bounties').at(-1)!.query.get('page')).toBe('2'));
    expect(m.to('GET', '/api/v1/bounties').at(-1)!.query.get('mode')).toBe('ai');

    fireEvent.click(within(modes).getByRole('button', { name: name('不限') }));
    await waitFor(() => expect(screen.getByTestId('location').textContent).toBe('/bounties?domain=health'));
    await waitFor(() => expect(m.to('GET', '/api/v1/bounties').at(-1)!.query.has('mode')).toBe(false));
    q = m.to('GET', '/api/v1/bounties').at(-1)!.query;
    expect(q.get('page')).toBe('1');
  });

  it('CI-C-011 排序 steps 赏金从高到低 → 截止时间最近 → 最新发布, sends sort, keeps it in the address, resets the page', async () => {
    const m = guest({ [LIST]: () => json(200, page([B1], 1, true)) });
    renderApp('/bounties?mode=human&page=2');
    await rows();
    const button = screen.getByTestId('sort-button');

    fireEvent.click(button);
    await waitFor(() =>
      expect(screen.getByTestId('location').textContent).toBe('/bounties?mode=human&sort=reward_desc'),
    );
    await waitFor(() =>
      expect(m.to('GET', '/api/v1/bounties').at(-1)!.query.get('sort')).toBe('reward_desc'),
    );
    let q = m.to('GET', '/api/v1/bounties').at(-1)!.query;
    expect(q.get('page')).toBe('1');
    expect(q.get('mode')).toBe('human');
    expect(button).toHaveTextContent('排序：赏金从高到低');

    fireEvent.click(screen.getByRole('button', { name: '下一页' }));
    await waitFor(() => expect(m.to('GET', '/api/v1/bounties').at(-1)!.query.get('page')).toBe('2'));
    fireEvent.click(button);
    await waitFor(() =>
      expect(m.to('GET', '/api/v1/bounties').at(-1)!.query.get('sort')).toBe('deadline_asc'),
    );
    expect(m.to('GET', '/api/v1/bounties').at(-1)!.query.get('page')).toBe('1');
    expect(button).toHaveTextContent('排序：截止时间最近');
    expect(screen.getByTestId('location').textContent).toBe('/bounties?mode=human&sort=deadline_asc');

    fireEvent.click(button);
    await waitFor(() => expect(screen.getByTestId('location').textContent).toBe('/bounties?mode=human'));
    await waitFor(() => expect(m.to('GET', '/api/v1/bounties').at(-1)!.query.has('sort')).toBe(false));
    q = m.to('GET', '/api/v1/bounties').at(-1)!.query;
    expect(q.get('page')).toBe('1');
    expect(button).toHaveTextContent('排序：最新发布');
  });

  it('CI-C-011 ?mode= and ?sort= that are not values of the contract (or sort=newest) send nothing', async () => {
    const m = guest({ [LIST]: () => json(200, page([B1])) });
    renderApp('/bounties?mode=toString&sort=constructor');
    await rows();
    let q = m.to('GET', '/api/v1/bounties').at(-1)!.query;
    expect(q.has('mode')).toBe(false);
    expect(q.has('sort')).toBe(false);
    expect(screen.getByTestId('sort-button')).toHaveTextContent('排序：最新发布');
    cleanup();
    resetAll();
    const m2 = guest({ [LIST]: () => json(200, page([B1])) });
    renderApp('/bounties?sort=newest&mode=ai');
    await rows();
    await waitFor(() => expect(m2.to('GET', '/api/v1/bounties')).toHaveLength(1));
    q = m2.to('GET', '/api/v1/bounties').at(-1)!.query;
    expect(q.has('sort')).toBe(false);
    expect(q.get('mode')).toBe('ai');
  });

  it('CI-C-011 a sorted list is shown in the order the server sends; an empty sorted list is still 「暂无悬赏」', async () => {
    const m = guest({
      [LIST]: [() => json(200, page([bounty(2, { reward: 300 }), B1])), () => json(200, page([]))],
    });
    renderApp('/bounties?sort=reward_desc');
    const cards = await rows();
    expect(cards.map((c) => within(c).getByTestId('bounty-reward').textContent)).toEqual([
      '300 积分',
      '100 积分',
    ]);
    expect(m.to('GET', '/api/v1/bounties')[0]!.query.get('sort')).toBe('reward_desc');
    fireEvent.click(screen.getByTestId('sort-button'));
    // The order is not a filter.
    expect(await screen.findByText('暂无悬赏')).toBeInTheDocument();
    expect(screen.queryByText(FILTER_EMPTY_TEXT)).toBeNull();
  });

  it('CI-C-011 an answer under a row belongs to its 核实方式 and order: changing either clears it', async () => {
    // The same bounty (same id, so a note kept by mistake would show on it again), titled after the view, so the
    // test can wait until the new list is drawn: while it loads there are no rows and no notes at all.
    guest({
      [LIST]: (c) =>
        json(
          200,
          page([
            bounty(1, {
              mode: 'ai',
              claim: {
                id: CLAIM_ID,
                title: `列表 ${c.query.get('mode') ?? '不限'} ${c.query.get('sort') ?? '默认'}`,
                domain: 'health',
              },
            }),
          ]),
        ),
    });
    renderApp('/bounties');
    let row = (await screen.findByText('列表 不限 默认')).closest('article')!;
    fireEvent.click(within(row).getByRole('button', { name: 'AI 自动处理' }));
    expect(within(row).getByTestId('bounty-note')).toHaveTextContent(AI_ONLY_TEXT);

    fireEvent.click(within(screen.getByTestId('mode-chips')).getByRole('button', { name: 'UTrust AI' }));
    row = (await screen.findByText('列表 ai 默认')).closest('article')!;
    expect(screen.queryByTestId('bounty-note')).toBeNull();

    fireEvent.click(within(row).getByRole('button', { name: 'AI 自动处理' }));
    expect(within(row).getByTestId('bounty-note')).toHaveTextContent(AI_ONLY_TEXT);
    fireEvent.click(screen.getByTestId('sort-button'));
    await screen.findByText('列表 ai reward_desc');
    expect(screen.queryByTestId('bounty-note')).toBeNull();
  });

  it('no bounty at all: 「暂无悬赏」 and the publish entry; a guest who clicks it gets the login prompt', async () => {
    const m = guest({ [LIST]: () => json(200, page([])) });
    renderApp('/bounties');
    const empty = await screen.findByText('暂无悬赏');
    expect(screen.queryByText(FILTER_EMPTY_TEXT)).toBeNull();
    fireEvent.click(
      within(empty.closest('.ant-empty') as HTMLElement).getByRole('button', { name: '发起悬赏' }),
    );
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    await waitFor(() => expect(events(m.calls, 'login_prompted')).toHaveLength(1));
    expect(events(m.calls, 'login_prompted')[0]).toMatchObject({ props: { trigger: 'bounty' } });
  });

  it('nothing under a filter: 「没有符合条件的悬赏……」, not 「暂无悬赏」', async () => {
    guest({ [LIST]: () => json(200, page([])) });
    renderApp('/bounties?status=completed');
    expect(await screen.findByText(FILTER_EMPTY_TEXT)).toBeInTheDocument();
    expect(screen.queryByText('暂无悬赏')).toBeNull();
    // Unmount first: otherwise the first page's text would satisfy the next query before the second page loads.
    cleanup();
    resetAll();
    guest({ [LIST]: () => json(200, page([])) });
    renderApp('/bounties?domain=health');
    expect(await screen.findByText(FILTER_EMPTY_TEXT)).toBeInTheDocument();
    cleanup();
    resetAll();
    guest({ [LIST]: () => json(200, page([])) });
    renderApp('/bounties?mode=human');
    expect(
      await screen.findByText('没有符合条件的悬赏。换一个状态、领域或核实方式试试。'),
    ).toBeInTheDocument();
    expect(screen.queryByText('暂无悬赏')).toBeNull();
  });

  it('the side column: 我的核实信誉 for a guest, the take rules, and 发起悬赏 opens the form for a user', async () => {
    guest({ [LIST]: () => json(200, page([])) });
    renderApp('/bounties');
    const rep = await screen.findByTestId('hall-reputation');
    expect(rep).toHaveTextContent('登录后查看你的领域信誉');
    expect(rep).toHaveTextContent('接单要达到悬赏要求的领域信誉，信誉不能购买。');
    const rules = screen.getByTestId('hall-rules');
    for (const line of [
      '接单后要在截止前提交证据。',
      'AI 初审最多退回 2 次，之后重新开放接单。',
      '截止没人接或没交证据，赏金自动退还发起人（发布费不退）。',
      '选“UTrust AI”的悬赏由 AI 账号处理，真人不能接。',
    ])
      expect(rules).toHaveTextContent(line);
  });

  it('a user sees the domains with a score, highest first; none scored → 「还没有领域信誉」', async () => {
    signedIn(
      { [LIST]: () => json(200, page([])) },
      {
        ...USER,
        reputation: [
          { domain: 'health', score: 56 },
          { domain: 'technology', score: 0 },
          { domain: 'livelihood', score: 82 },
          { domain: 'finance', score: 40 },
        ],
      },
    );
    renderApp('/bounties');
    await screen.findByTestId('user-entry');
    expect(screen.getByTestId('hall-reputation')).toHaveTextContent('民生 82 · 健康 56 · 财经 40');
    expect(screen.getByTestId('hall-reputation')).not.toHaveTextContent('科技');
    fireEvent.click(screen.getByRole('button', { name: '发起悬赏' }));
    await waitFor(() => expect(screen.getByTestId('location').textContent).toBe('/bounties/new?from=hall'));

    resetAll();
    signedIn({ [LIST]: () => json(200, page([])) });
    renderApp('/bounties');
    await screen.findByTestId('user-entry');
    expect(screen.getByTestId('hall-reputation')).toHaveTextContent('还没有领域信誉');
  });

  it('E14 a guest opening a bounty gets the login prompt for the detail (trigger bounty_detail)', async () => {
    const m = guest({ [LIST]: () => json(200, page([B1])) });
    renderApp('/bounties');
    const [row] = await rows();
    fireEvent.click(within(row!).getByRole('link', { name: '悬赏说法第 1 条' }));
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    await waitFor(() => expect(events(m.calls, 'login_prompted')).toHaveLength(1));
    expect(events(m.calls, 'login_prompted')[0]).toMatchObject({ props: { trigger: 'bounty_detail' } });
    expect(m.calls.filter((c) => c.path.startsWith('/api/v1/bounties/'))).toHaveLength(0);
  });

  it('E14 a guest clicking 「接单」 gets the login prompt; nothing is sent', async () => {
    const m = guest({ [LIST]: () => json(200, page([B1])) });
    renderApp('/bounties');
    const [row] = await rows();
    fireEvent.click(within(row!).getByRole('button', { name: name('接单') }));
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    expect(screen.queryByRole('tooltip')).toBeNull();
    await waitFor(() => expect(events(m.calls, 'login_prompted')).toHaveLength(1));
    // CI-C-011 (6): its own trigger, not `other`.
    expect(events(m.calls, 'login_prompted')[0]).toMatchObject({ props: { trigger: 'bounty_take' } });
    expect(m.calls.filter((c) => c.method === 'POST' && c.path.startsWith('/api/v1/bounties/'))).toHaveLength(
      0,
    );
  });

  it('E60「AI 自动处理」 says a person cannot take it, without a request', async () => {
    const m = guest({ [LIST]: () => json(200, page([bounty(1, { mode: 'ai' })])) });
    renderApp('/bounties');
    const [row] = await rows();
    fireEvent.click(within(row!).getByRole('button', { name: 'AI 自动处理' }));
    expect(within(row!).getByTestId('bounty-note')).toHaveTextContent(AI_ONLY_TEXT);
    expect(m.calls.filter((c) => c.method === 'POST' && c.path.startsWith('/api/v1/bounties/'))).toHaveLength(
      0,
    );
  });
});

describe('FR-BT-3 take a bounty from 悬赏广场', { timeout: 20_000 }, () => {
  it('takes once with a token and an Idempotency-Key; the row says so and offers 「去提交证据」', async () => {
    const m = signedIn({
      [LIST]: [() => json(200, page([B1])), () => json(200, page([bounty(1, { status: 'in_progress' })]))],
      [TAKE]: () => json(200, { bounty_id: B1.id, status: 'in_progress', version: 2 }),
    });
    renderApp('/bounties?status=all');
    await screen.findByTestId('user-entry');
    const [row] = await rows();
    await take(row!);
    expect(await within(row!).findByTestId('bounty-note')).toHaveTextContent(TAKEN_TEXT);
    const sent = m.to('POST', `/api/v1/bounties/${B1.id}/take`);
    expect(sent).toHaveLength(1);
    expect(sent[0]!.auth).toBe('Bearer access-2');
    expect(sent[0]!.headers.get('Idempotency-Key')).toMatch(/^[0-9a-f-]{36}$/);
    // The hall is read again; the row stays and its button leads to the bounty.
    await waitFor(() => expect(m.to('GET', '/api/v1/bounties')).toHaveLength(2));
    const [after] = await rows();
    expect(after).toHaveTextContent('进行中');
    fireEvent.click(within(after!).getByRole('button', { name: '去提交证据' }));
    await waitFor(() => expect(screen.getByTestId('location').textContent).toBe(`/bounties/${B1.id}`));
  });

  it('under 「待接单」 the taken row leaves the list; the answer stays above the list with 「去提交证据」', async () => {
    signedIn({
      [LIST]: [() => json(200, page([B1, bounty(2)])), () => json(200, page([bounty(2)]))],
      [TAKE]: () => json(200, { bounty_id: B1.id, status: 'in_progress', version: 2 }),
    });
    renderApp('/bounties');
    await screen.findByTestId('user-entry');
    const [row] = await rows();
    await take(row!);
    await waitFor(() => expect(screen.getAllByTestId('bounty-card')).toHaveLength(1));
    const note = screen.getByTestId('bounty-note');
    expect(note).toHaveTextContent(`「悬赏说法第 1 条」${TAKEN_TEXT}`);
    fireEvent.click(within(note).getByRole('button', { name: '去提交证据' }));
    await waitFor(() => expect(screen.getByTestId('location').textContent).toBe(`/bounties/${B1.id}`));
  });

  it('E51 three unfinished bounties already: the server message under the row; the button stays', async () => {
    signedIn({
      [LIST]: () => json(200, page([B1])),
      [TAKE]: () => apiError(409, 'TAKER_LIMIT_REACHED', '你已有 3 单未结束，请先完成'),
    });
    renderApp('/bounties');
    await screen.findByTestId('user-entry');
    const [row] = await rows();
    await take(row!);
    const note = await within(row!).findByTestId('bounty-note');
    expect(note).toHaveTextContent('你已有 3 单未结束，请先完成');
    expect(note).toHaveAttribute('role', 'alert');
    expect(within(row!).getByRole('button', { name: name('接单') })).toBeInTheDocument();
  });

  it('E60 the server refuses a person on a UTrust AI bounty: its message under the row', async () => {
    signedIn({
      [LIST]: () => json(200, page([B1])),
      [TAKE]: () => apiError(403, 'AI_ONLY_BOUNTY', '该悬赏只有 UTrust AI 能接'),
    });
    renderApp('/bounties');
    await screen.findByTestId('user-entry');
    const [row] = await rows();
    await take(row!);
    expect(await within(row!).findByTestId('bounty-note')).toHaveTextContent('该悬赏只有 UTrust AI 能接');
  });

  it('E50 the server refuses for reputation: how many points are missing, under the row', async () => {
    signedIn({
      [LIST]: () => json(200, page([B1])),
      [TAKE]: () =>
        apiError(403, 'REPUTATION_TOO_LOW', '信誉不足', {
          details: { required: 20, current: 5, missing: 15 },
        }),
    });
    renderApp('/bounties');
    await screen.findByTestId('user-entry');
    const [row] = await rows();
    await take(row!);
    expect(await within(row!).findByTestId('bounty-note')).toHaveTextContent(
      '信誉不足：还差 15 分（门槛 20 分，当前 5 分）',
    );
    // A refusal is no take: the button stays 「接单」.
    expect(within(row!).getByRole('button', { name: name('接单') })).toBeInTheDocument();
  });

  it('E59 the poster taking their own bounty: the server message (nothing guessed in the client)', async () => {
    const m = signedIn({
      [LIST]: () => json(200, page([bounty(1, { poster: { id: USER.id, nickname: USER.nickname } })])),
      [TAKE]: () => apiError(403, 'CANNOT_TAKE_OWN_BOUNTY', '不能接自己发起的悬赏'),
    });
    renderApp('/bounties');
    await screen.findByTestId('user-entry');
    const [row] = await rows();
    await take(row!);
    expect(await within(row!).findByTestId('bounty-note')).toHaveTextContent('不能接自己发起的悬赏');
    expect(m.to('POST', `/api/v1/bounties/${B1.id}/take`)).toHaveLength(1);
  });

  it('E49 someone else took it first: the hall is read again and the message stays above the list', async () => {
    const m = signedIn({
      [LIST]: [() => json(200, page([B1])), () => json(200, page([]))],
      [TAKE]: () => apiError(409, 'BOUNTY_ALREADY_TAKEN', '悬赏已被接走'),
    });
    renderApp('/bounties');
    await screen.findByTestId('user-entry');
    const [row] = await rows();
    await take(row!);
    await waitFor(() => expect(m.to('GET', '/api/v1/bounties')).toHaveLength(2));
    await screen.findByText('暂无悬赏');
    const note = screen.getByTestId('bounty-note');
    expect(note).toHaveTextContent('「悬赏说法第 1 条」悬赏已被接走');
    // A refusal is announced at once.
    expect(note).toHaveAttribute('role', 'alert');
    expect(within(note).queryByRole('button', { name: '去提交证据' })).toBeNull();
    expect(screen.getByText('暂无悬赏')).toBeInTheDocument();
  });

  it('a double confirm while the take is in flight sends one request', async () => {
    const hold = deferred<Response>();
    const m = signedIn({ [LIST]: () => json(200, page([B1])), [TAKE]: () => hold.promise });
    renderApp('/bounties');
    await screen.findByTestId('user-entry');
    const [row] = await rows();
    await take(row!);
    await waitFor(() => expect(m.to('POST', `/api/v1/bounties/${B1.id}/take`)).toHaveLength(1));
    // While in flight the button is loading (its name gains the icon's label).
    fireEvent.click(within(row!).getByRole('button', { name: /接\s*单/ }));
    const tips = screen.queryAllByRole('tooltip');
    for (const t of tips) {
      const ok = within(t).queryByRole('button', { name: name('确定') });
      if (ok) fireEvent.click(ok);
    }
    hold.resolve(json(200, { bounty_id: B1.id, status: 'in_progress', version: 2 }));
    expect(await within(row!).findByTestId('bounty-note')).toHaveTextContent(TAKEN_TEXT);
    expect(m.to('POST', `/api/v1/bounties/${B1.id}/take`)).toHaveLength(1);
  });

  it('an answer that arrives after a sign-out is dropped; the notes of the signed-out user are cleared', async () => {
    const hold = deferred<Response>();
    signedIn({
      [LIST]: () => json(200, page([B1, bounty(2, { mode: 'ai' })])),
      [TAKE]: () => hold.promise,
    });
    renderApp('/bounties');
    await screen.findByTestId('user-entry');
    const [row, ai] = (await rows()) as [HTMLElement, HTMLElement];
    fireEvent.click(within(ai).getByRole('button', { name: 'AI 自动处理' }));
    expect(within(ai).getByTestId('bounty-note')).toHaveTextContent(AI_ONLY_TEXT);
    await take(row);
    await act(() => session.logout());
    await screen.findByTestId('guest-entry');
    expect(screen.queryByTestId('bounty-note')).toBeNull();
    hold.resolve(json(200, { bounty_id: B1.id, status: 'in_progress', version: 2 }));
    // Let the late answer arrive, then check that nothing was shown for it.
    await new Promise((r) => setTimeout(r, 50));
    expect(screen.queryByTestId('bounty-note')).toBeNull();
    expect(screen.queryByText(TAKEN_TEXT)).toBeNull();
    expect(screen.queryByRole('button', { name: '去提交证据' })).toBeNull();
    // Signing in again as the same user does not bring the old notes back.
    act(() => session.signIn(tokenPair(3)));
    await screen.findByTestId('user-entry');
    expect(screen.queryByTestId('bounty-note')).toBeNull();
  });

  it('an answer that arrives after an account switch is dropped; the first user’s notes are gone', async () => {
    const hold = deferred<Response>();
    const other = { ...USER, id: '01HZ8K3M5Q7R9T1V3X5Z7B9D3G', nickname: '小红' };
    signedIn({
      [LIST]: () => json(200, page([B1, bounty(2, { mode: 'ai' })])),
      [TAKE]: () => hold.promise,
    });
    renderApp('/bounties');
    await screen.findByTestId('user-entry');
    const [row, ai] = (await rows()) as [HTMLElement, HTMLElement];
    fireEvent.click(within(ai).getByRole('button', { name: 'AI 自动处理' }));
    await take(row);
    act(() => session.signIn(tokenPair(3, other)));
    await waitFor(() => expect(screen.queryByTestId('bounty-note')).toBeNull());
    hold.resolve(json(200, { bounty_id: B1.id, status: 'in_progress', version: 2 }));
    await new Promise((r) => setTimeout(r, 50));
    expect(screen.queryByTestId('bounty-note')).toBeNull();
    expect(screen.queryByRole('button', { name: '去提交证据' })).toBeNull();
  });

  it('an answer above the list belongs to its view: another filter or page clears it', async () => {
    signedIn({
      [LIST]: [
        () => json(200, page([B1, bounty(2)], 1, true)),
        () => json(200, page([bounty(2)], 1, true)),
        () => json(200, page([bounty(3)], 2, false)),
      ],
      [TAKE]: () => json(200, { bounty_id: B1.id, status: 'in_progress', version: 2 }),
    });
    renderApp('/bounties');
    await screen.findByTestId('user-entry');
    const [row] = await rows();
    await take(row!);
    await waitFor(() => expect(screen.getByTestId('bounty-note')).toHaveTextContent(TAKEN_TEXT));
    fireEvent.click(screen.getByRole('button', { name: /下\s*一\s*页/ }));
    await waitFor(() => expect(screen.getByTestId('location').textContent).toBe('/bounties?page=2'));
    await screen.findByText('悬赏说法第 3 条');
    expect(screen.queryByTestId('bounty-note')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: /上\s*一\s*页/ }));
    await screen.findByText('悬赏说法第 2 条');
    expect(screen.queryByTestId('bounty-note')).toBeNull();
  });
});
