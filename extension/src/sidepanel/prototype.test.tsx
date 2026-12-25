import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import App, { MSG_SKIPPED } from './App';
import { MSG_TITLE_EMPTY, MSG_TITLE_LONG, MSG_TITLE_SHORT, TITLE_MAX, titleProblem } from './CreateClaimForm';
import { MARK_MS } from './MatchedClaim';
import { SUMMARY_MAX_RETRIES } from './useAiSummary';
import {
  PAGE,
  USER,
  claim,
  err,
  events,
  evidence,
  evidencePage,
  json,
  lookup,
  lookups,
  setup,
  type Call,
  type Handler,
} from '../test/fakeApi';
import type { ClaimSummary, Evidence } from '../api/types';
import { DEFAULT_SETTINGS, GUEST_SETTINGS_KEY } from '../settings/privacy';
import { memoryStore } from '../lib/storage';
import { fakeClock } from '../test/clock';

/**
 * The side panel laid out as the owner's prototype `docs/prototype/Main.dc.html`: the skip-list state with
 * 「移出名单并查询」, 「发起核实」 inside the panel, the like row, the AI summary after the vote with its references,
 * and the links to the website.
 */

const LOOKUP = 'POST /api/v1/claims/lookup';
const EVIDENCES = 'GET /api/v1/claims/{id}/evidences';
const DETAIL = 'GET /api/v1/claims/{id}';
const SUMMARY = 'GET /api/v1/claims/{id}/ai-summary';
const VOTE = 'POST /api/v1/claims/{id}/votes';
const UNLIKE = 'DELETE /api/v1/claims/{id}/votes/like';
const CREATE = 'POST /api/v1/claims';
const KEY = /^[0-9a-f-]{36}$/;
const LIKE = /^喜\s?欢$/;

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

const idOf = (c: Call) => c.path.split('/')[4] ?? '';
const creates = (calls: Call[]) => calls.filter((c) => c.method === 'POST' && c.path === '/api/v1/claims');
const summaries = (calls: Call[]) => calls.filter((c) => c.path.endsWith('/ai-summary'));
const voteCalls = (calls: Call[]) => calls.filter((c) => c.path.includes('/votes'));

function detailOf(
  c: ClaimSummary,
  over: {
    credibility?: string | null;
    like?: boolean;
    dislike?: boolean;
    creatorId?: string;
    allowed?: string[];
    summary?: boolean;
  } = {},
) {
  return {
    claim: { ...c, source_urls: [] },
    creator: { id: over.creatorId ?? '01HCREATORZZZZZZZZZZZZZZZZ', nickname: '发起人' },
    stats: null,
    my_votes: {
      like: over.like ?? false,
      dislike: over.dislike ?? false,
      credibility: over.credibility ?? null,
    },
    allowed_actions: over.allowed ?? ['vote', 'comment', 'add_evidence', 'create_bounty'],
    ai_summary_available: over.summary ?? false,
  };
}

function createdDetail(c: Call) {
  return json(201, {
    claim: claim({ title: (c.body as { title: string }).title }),
    creator: { id: USER.id, nickname: USER.nickname },
    stats: null,
    my_votes: null,
    ai_summary_available: false,
  });
}

/** A page bound to one claim with three evidence items; its card is open. */
function matched(routes: Record<string, Handler>, signedIn: boolean, items?: (id: string) => Evidence[]) {
  const c = claim({ title: '本市本周末全城停水 48 小时' });
  const t = setup({
    signedIn,
    routes: {
      [LOOKUP]: () => json(200, lookup({ result_type: 'exact', exact: [c] })),
      [EVIDENCES]: (call) =>
        json(200, evidencePage((items ?? ((id) => [1, 2, 3].map((n) => evidence(id, n))))(idOf(call)))),
      ...routes,
    },
  });
  render(<App deps={t.deps} />);
  return { ...t, claim: c };
}

function summaryOf(claimId: string, over: Record<string, unknown> = {}) {
  return {
    claim_id: claimId,
    summary: '供水公司公告显示停水仅涉及东部两个片区 [1]。',
    generated_at: '2026-12-24T02:00:00Z',
    evidence_count: 3,
    ...over,
  };
}

describe('FR-PL-1 side panel as in the prototype (Main.dc.html)', () => {
  it('the header reads 「有据」 with a 「设置」 button that opens the privacy settings', async () => {
    const t = setup({ routes: { [LOOKUP]: () => json(200, lookup({})) } });
    render(<App deps={t.deps} />);
    expect(await screen.findByText('暂无说法')).toBeInTheDocument();
    expect(screen.getByText('有据')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /^设\s?置$/ }));
    expect(await screen.findByText('隐私设置')).toBeInTheDocument();
  });

  it('E11 a skipped site names the entry; 「移出名单并查询」 removes it (and only it) and then looks up', async () => {
    const t = setup({ routes: { [LOOKUP]: () => json(200, lookup({})) } });
    await t.local.set(
      GUEST_SETTINGS_KEY,
      JSON.stringify({ ...DEFAULT_SETTINGS, skip_domains: ['other.org', 'example.com'] }),
    );
    render(<App deps={t.deps} />);
    expect(await screen.findByText(MSG_SKIPPED)).toBeInTheDocument();
    expect(screen.getByText(/你把 example\.com 加入了不查询名单/)).toBeInTheDocument();
    expect(lookups(t.calls)).toHaveLength(0);
    fireEvent.click(screen.getByRole('button', { name: '移出名单并查询' }));
    expect(await screen.findByText('暂无说法')).toBeInTheDocument();
    expect(lookups(t.calls)).toHaveLength(1);
    expect(JSON.parse((await t.local.get(GUEST_SETTINGS_KEY))!)).toMatchObject({
      skip_domains: ['other.org'],
    });
  });

  it('E11 「移出名单并查询」 refused by the server: the message, the site stays skipped, nothing is looked up', async () => {
    const t = setup({
      signedIn: true,
      routes: {
        'GET /api/v1/settings': () =>
          json(200, {
            ...DEFAULT_SETTINGS,
            skip_domains: ['example.com'],
            is_reviewer: false,
            is_arbitrator: false,
          }),
        'PUT /api/v1/settings': () => err(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用，请稍后再试'),
        [LOOKUP]: () => json(200, lookup({})),
      },
    });
    render(<App deps={t.deps} />);
    expect(await screen.findByText(MSG_SKIPPED)).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: '移出名单并查询' }));
    expect(await screen.findByText('服务暂时不可用，请稍后再试')).toBeInTheDocument();
    expect(screen.getByText(MSG_SKIPPED)).toBeInTheDocument();
    expect(lookups(t.calls)).toHaveLength(0);
  });

  it('「打开隐私设置」 from the skipped state opens the settings', async () => {
    const t = setup({ routes: {} });
    await t.local.set(
      GUEST_SETTINGS_KEY,
      JSON.stringify({ ...DEFAULT_SETTINGS, skip_domains: ['example.com'] }),
    );
    render(<App deps={t.deps} />);
    fireEvent.click(await screen.findByRole('button', { name: '打开隐私设置' }));
    expect(await screen.findByText('隐私设置')).toBeInTheDocument();
  });

  it('related: the candidates are rows; a confirmed binding says what happened', async () => {
    const c = claim({ title: '某地铁线路延期至明年通车' });
    const t = setup({
      signedIn: true,
      routes: {
        [LOOKUP]: () =>
          json(
            200,
            lookup({
              result_type: 'related',
              candidates: [{ claim: c, similarity: 0.7, rank: 1, basis: 'title' }],
            }),
          ),
        'POST /api/v1/claims/{id}/sources': () => json(200, { bound: true }),
      },
    });
    render(<App deps={t.deps} />);
    expect(await screen.findByText('这个网页还没有关联说法')).toBeInTheDocument();
    await screen.findByText('小明');
    fireEvent.click(screen.getByRole('button', { name: '就是这条' }));
    expect(await screen.findByRole('status')).toHaveTextContent(
      '已把这个网页关联到「某地铁线路延期至明年通车」，之后别人打开它会看到这条说法',
    );
    expect(screen.getByText('都不是？发起核实')).toBeInTheDocument();
  });
});

describe('FR-PL-1 发起核实 inside the panel (FR-CL-2, via plugin)', () => {
  function none(routes: Record<string, Handler> = {}, signedIn = true) {
    const t = setup({ signedIn, routes: { [LOOKUP]: () => json(200, lookup({})), ...routes } });
    render(<App deps={t.deps} />);
    return t;
  }
  const textbox = () => screen.getByRole('textbox', { name: '要核实的说法' });
  const submit = () => fireEvent.click(screen.getByRole('button', { name: '发起核实' }));
  /** Signed in and the lookup answered: the form is on screen. */
  const ready = async () => {
    await screen.findByText('小明');
    await screen.findByRole('textbox', { name: '要核实的说法' });
  };

  it('the form is prefilled with the page title and shows the source that will be attached', async () => {
    none({}, false);
    expect(await screen.findByRole('textbox', { name: '要核实的说法' })).toHaveValue('某新闻标题');
    expect(screen.getByText('已从页面标题填入，可以修改。')).toBeInTheDocument();
    expect(screen.getByTestId('create-claim-source')).toHaveTextContent(`来源：${PAGE.url}（自动附上）`);
    expect(screen.getByText('只受理可以查证的事实，观点、预测和广告不受理。')).toBeInTheDocument();
  });

  it('an empty or too short text is refused in the panel and nothing is sent', async () => {
    const t = none({ [CREATE]: createdDetail });
    await ready();
    fireEvent.change(textbox(), { target: { value: '   ' } });
    submit();
    expect(await screen.findByRole('alert')).toHaveTextContent(MSG_TITLE_EMPTY);
    fireEvent.change(textbox(), { target: { value: '停水' } });
    submit();
    expect(await screen.findByRole('alert')).toHaveTextContent(MSG_TITLE_SHORT);
    expect(creates(t.calls)).toHaveLength(0);
  });

  it('the chosen domain and the edited text are sent with an Idempotency-Key; success shows the links', async () => {
    const t = none({ [CREATE]: createdDetail });
    await ready();
    fireEvent.change(textbox(), { target: { value: '  某市本周末全城停水 48 小时  ' } });
    fireEvent.click(screen.getByRole('button', { name: /^健\s?康$/ }));
    expect(screen.getByRole('button', { name: /^健\s?康$/ })).toHaveAttribute('aria-pressed', 'true');
    submit();
    const box = within(await screen.findByTestId('claim-created'));
    expect(box.getByText('已创建说法，状态：尚无定论')).toBeInTheDocument();
    const [sent] = creates(t.calls);
    expect(sent!.body).toEqual({
      title: '某市本周末全城停水 48 小时',
      domain: 'health',
      source_url: PAGE.url,
      via: 'plugin',
    });
    expect(sent!.idempotencyKey).toMatch(KEY);
    expect(sent!.auth).toBe('Bearer at2');
    expect(box.getByRole('link', { name: '打开说法页' })).toHaveAttribute(
      'href',
      expect.stringContaining('/claims/'),
    );
    expect(box.getByRole('link', { name: '发起悬赏核实' })).toHaveAttribute(
      'href',
      expect.stringContaining('/bounties/new?claim_id='),
    );
    expect(screen.queryByRole('textbox', { name: '要核实的说法' })).toBeNull();
  });

  it('a lost answer retried with the same text reuses the key (one claim); a changed text gets a new key', async () => {
    const answers: (() => Response)[] = [
      () => {
        throw new TypeError('network');
      },
      () => err(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用，请稍后再试'),
      () =>
        json(201, {
          claim: claim(),
          creator: { id: USER.id, nickname: '小明' },
          stats: null,
          my_votes: null,
          ai_summary_available: false,
        }),
    ];
    const t = none({ [CREATE]: () => answers.shift()!() });
    await ready();
    submit();
    expect(await screen.findByRole('alert')).toHaveTextContent('网络连接失败，请检查网络后重试');
    submit();
    expect(await screen.findByRole('alert')).toHaveTextContent('服务暂时不可用，请稍后再试');
    fireEvent.change(textbox(), { target: { value: '某新闻标题（改过）' } });
    submit();
    await screen.findByTestId('claim-created');
    const keys = creates(t.calls).map((c) => c.idempotencyKey);
    expect(keys).toHaveLength(3);
    expect(keys[1]).toBe(keys[0]);
    expect(keys[2]).not.toBe(keys[0]);
  });

  it('a double click sends one request', async () => {
    let answer!: (r: Response) => void;
    const t = none({ [CREATE]: () => new Promise<Response>((r) => (answer = r)) });
    await ready();
    // Held before the click: while loading, the spinner icon becomes part of the button's name.
    const button = screen.getByRole('button', { name: '发起核实' });
    fireEvent.click(button);
    fireEvent.click(button);
    await waitFor(() => expect(creates(t.calls)).toHaveLength(1));
    fireEvent.click(button);
    answer(
      json(201, {
        claim: claim(),
        creator: { id: USER.id, nickname: '小明' },
        stats: null,
        my_votes: null,
        ai_summary_available: false,
      }),
    );
    await screen.findByTestId('claim-created');
    expect(creates(t.calls)).toHaveLength(1);
  });

  it('a refusal shows the server message and the form stays', async () => {
    none({ [CREATE]: () => err(403, 'ACCOUNT_BANNED', '账号已被封禁') });
    await ready();
    submit();
    expect(await screen.findByRole('alert')).toHaveTextContent('账号已被封禁');
    expect(textbox()).toBeInTheDocument();
  });

  it('E24 an address over 2048 characters is not attached; the form says so', async () => {
    const long = `https://example.com/${'a'.repeat(2100)}`;
    const t = setup({
      signedIn: true,
      page: { ...PAGE, url: long },
      routes: { [LOOKUP]: () => json(200, lookup({})), [CREATE]: createdDetail },
    });
    render(<App deps={t.deps} />);
    await ready();
    expect(screen.getByTestId('create-claim-source')).toHaveTextContent('来源网址不会附上：网址过长');
    submit();
    await screen.findByTestId('claim-created');
    expect(creates(t.calls)[0]!.body).not.toHaveProperty('source_url');
  });

  it('after creating, the reused lookup result is dropped, so reopening asks the server again', async () => {
    const cache = memoryStore();
    const routes = { [LOOKUP]: () => json(200, lookup({})), [CREATE]: createdDetail };
    const t = setup({ signedIn: true, cache, routes });
    const view = render(<App deps={t.deps} />);
    await ready();
    submit();
    await screen.findByTestId('claim-created');
    view.unmount();
    const again = setup({ signedIn: true, cache, routes });
    render(<App deps={again.deps} />);
    await waitFor(() => expect(lookups(again.calls)).toHaveLength(1));
  });

  it('control: without a new claim, reopening within 5 seconds reuses the result', async () => {
    const cache = memoryStore();
    const routes = { [LOOKUP]: () => json(200, lookup({})) };
    const t = setup({ signedIn: true, cache, routes });
    const view = render(<App deps={t.deps} />);
    await ready();
    view.unmount();
    const again = setup({ signedIn: true, cache, routes });
    render(<App deps={again.deps} />);
    expect(await screen.findByText('暂无说法')).toBeInTheDocument();
    expect(lookups(again.calls)).toHaveLength(0);
  });

  it('E12 full-URL lookup turned off after the result is on screen: the address is not attached at the click', async () => {
    const account = { ...DEFAULT_SETTINGS, is_reviewer: false, is_arbitrator: false };
    const t = none({
      [CREATE]: createdDetail,
      'GET /api/v1/settings': () => json(200, account),
      'PUT /api/v1/settings': (c) => json(200, { ...account, ...(c.body as object) }),
    });
    await ready();
    expect(screen.getByTestId('create-claim-source')).toHaveTextContent(`来源：${PAGE.url}`);
    expect(await t.deps.settings.update({ full_url_lookup: false })).toBeNull();
    await waitFor(() =>
      expect(screen.getByTestId('create-claim-source')).toHaveTextContent(
        '来源网址不会附上：已关闭完整网址查询',
      ),
    );
    submit();
    await screen.findByTestId('claim-created');
    expect(creates(t.calls)[0]!.body).not.toHaveProperty('source_url');
    expect(lookups(t.calls)).toHaveLength(1); // no new lookup: the check is made at the click
  });

  it('review: signing out while the claim is being created drops the late answer; the guest sees the form', async () => {
    let answer!: (r: Response) => void;
    none({ [CREATE]: () => new Promise<Response>((r) => (answer = r)) });
    await ready();
    submit();
    await waitFor(() =>
      expect(screen.getByRole('button', { name: /发起核实/ })).toHaveClass('ant-btn-loading'),
    );
    fireEvent.click(screen.getByRole('button', { name: /^退\s?出$/ }));
    await screen.findByText(/^访客 /);
    answer(
      json(201, {
        claim: claim(),
        creator: { id: USER.id, nickname: '小明' },
        stats: null,
        my_votes: null,
        ai_summary_available: false,
      }),
    );
    await new Promise((r) => setTimeout(r, 50));
    expect(screen.queryByTestId('claim-created')).toBeNull();
    expect(screen.getByRole('button', { name: '发起核实' })).toBeEnabled();
  });

  it('FR-AC-8 a guest with an empty text gets the login prompt, not the text check', async () => {
    const t = none({}, false);
    fireEvent.change(await screen.findByRole('textbox', { name: '要核实的说法' }), { target: { value: '' } });
    submit();
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    expect(screen.queryByText(MSG_TITLE_EMPTY)).toBeNull();
    expect(creates(t.calls)).toHaveLength(0);
  });

  it('review: the length is counted in characters, so a 120-character title with emoji is accepted', () => {
    expect(titleProblem('😀'.repeat(TITLE_MAX))).toBeNull();
    expect(titleProblem('😀'.repeat(TITLE_MAX + 1))).toBe(MSG_TITLE_LONG);
    expect(titleProblem('😀😀😀😀')).toBe(MSG_TITLE_SHORT);
  });
});

describe('FR-PL-4 the skipped state names every entry it would remove', () => {
  it('a site covered by two entries names both; 「移出名单并查询」 removes both', async () => {
    const t = setup({
      page: { ...PAGE, url: 'https://news.example.com/a' },
      routes: { [LOOKUP]: () => json(200, lookup({})) },
    });
    await t.local.set(
      GUEST_SETTINGS_KEY,
      JSON.stringify({ ...DEFAULT_SETTINGS, skip_domains: ['example.com', 'news.example.com', 'other.org'] }),
    );
    render(<App deps={t.deps} />);
    expect(await screen.findByText(MSG_SKIPPED)).toBeInTheDocument();
    expect(screen.getByText(/你把 example\.com、news\.example\.com 加入了不查询名单/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: '移出名单并查询' }));
    expect(await screen.findByText('暂无说法')).toBeInTheDocument();
    expect(JSON.parse((await t.local.get(GUEST_SETTINGS_KEY))!)).toMatchObject({
      skip_domains: ['other.org'],
    });
  });
});

describe('FR-CL-4 like and dislike in the side panel (CI-O-002)', () => {
  it('a guest pressing 喜欢 gets the login prompt (trigger vote); nothing is sent', async () => {
    const t = matched({}, false);
    fireEvent.click(within(await screen.findByTestId('like-vote')).getByRole('button', { name: LIKE }));
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    await waitFor(() => expect(events(t.calls, 'login_prompted')[0]?.props).toEqual({ trigger: 'vote' }));
    expect(voteCalls(t.calls)).toHaveLength(0);
  });

  it('喜欢 is sent with a key; pressing it again removes it; 不喜欢 replaces it; no numbers', async () => {
    const answers = [
      () => json(200, { like: true, dislike: false, credibility: null }),
      () => json(200, { like: false, dislike: true, credibility: null }),
    ];
    const t = matched(
      {
        [DETAIL]: (c) => json(200, detailOf(claim({ id: idOf(c) }))),
        [VOTE]: () => answers.shift()!(),
        [UNLIKE]: () => json(200, { like: false, dislike: false, credibility: null }),
      },
      true,
    );
    await screen.findByText('小明');
    const row = within(await screen.findByTestId('like-vote'));
    await waitFor(() => expect(row.getByRole('button', { name: LIKE })).toBeEnabled());
    fireEvent.click(row.getByRole('button', { name: LIKE }));
    await waitFor(() =>
      expect(row.getByRole('button', { name: LIKE })).toHaveAttribute('aria-pressed', 'true'),
    );
    fireEvent.click(row.getByRole('button', { name: LIKE }));
    await waitFor(() =>
      expect(row.getByRole('button', { name: LIKE })).toHaveAttribute('aria-pressed', 'false'),
    );
    fireEvent.click(row.getByRole('button', { name: '不喜欢' }));
    await waitFor(() =>
      expect(row.getByRole('button', { name: '不喜欢' })).toHaveAttribute('aria-pressed', 'true'),
    );
    const calls = voteCalls(t.calls);
    expect(
      calls.map((c) => `${c.method} ${(c.body as { value?: string } | undefined)?.value ?? ''}`),
    ).toEqual(['POST like', 'DELETE ', 'POST dislike']);
    expect(calls[0]!.idempotencyKey).toMatch(KEY);
    expect(calls[2]!.idempotencyKey).toMatch(KEY);
    expect(calls[2]!.idempotencyKey).not.toBe(calls[0]!.idempotencyKey);
    expect(document.body.textContent).not.toMatch(/%|\d\s*人/);
  });

  it('the creator has no credibility buttons but can like', async () => {
    matched(
      { [DETAIL]: (c) => json(200, detailOf(claim({ id: idOf(c) }), { creatorId: USER.id, summary: true })) },
      true,
    );
    expect(await screen.findByText('发起人不能给自己的说法投可信度票')).toBeInTheDocument();
    const row = within(screen.getByTestId('like-vote'));
    await waitFor(() => expect(row.getByRole('button', { name: LIKE })).toBeEnabled());
  });
});

describe('FR-PL-3 the AI summary in the side panel', () => {
  it('a guest sees 「投票后显示 AI 总结」 and the summary is never asked for', async () => {
    const t = matched({}, false);
    expect(await screen.findByText('投票后显示 AI 总结')).toBeInTheDocument();
    await screen.findAllByTestId('evidence-item');
    expect(summaries(t.calls)).toHaveLength(0);
  });

  it('after the credibility vote the summary is asked for and shown', async () => {
    const t = matched(
      {
        [DETAIL]: (c) => json(200, detailOf(claim({ id: idOf(c) }))),
        [VOTE]: () => json(200, { like: false, credibility: 'credible' }),
        [SUMMARY]: (c) => json(200, summaryOf(idOf(c))),
      },
      true,
    );
    await screen.findByText('小明');
    const row = within(await screen.findByTestId('credibility-vote'));
    await waitFor(() => expect(row.getByRole('button', { name: /^可\s?信$/ })).toBeEnabled());
    expect(screen.getByText('投票后显示 AI 总结')).toBeInTheDocument();
    expect(summaries(t.calls)).toHaveLength(0);
    fireEvent.click(row.getByRole('button', { name: /^可\s?信$/ }));
    expect(await screen.findByText('AI 总结（只整理证据，不下结论）')).toBeInTheDocument();
    expect(await screen.findByTestId('ai-summary-text')).toHaveTextContent(
      '供水公司公告显示停水仅涉及东部两个片区',
    );
    expect(summaries(t.calls)).toHaveLength(1);
    expect(screen.queryByText('投票后显示 AI 总结')).toBeNull();
  });

  it('CI-C-008 (9) references: [n] links to a shown item, which carries the number; others stay plain text', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let ids: string[] = [];
    matched(
      {
        [DETAIL]: (c) => json(200, detailOf(claim({ id: idOf(c) }), { credibility: 'credible' })),
        [SUMMARY]: (c) =>
          json(
            200,
            summaryOf(idOf(c), {
              summary: '公告 [1]，通知 [2]，热线 [9]。',
              references: [
                { n: 1, evidence_id: ids[1] },
                { n: 2, evidence_id: '01HNOTSHOWNZZZZZZZZZZZZZZZ' },
              ],
            }),
          ),
      },
      true,
      (id) => {
        const items = [1, 2, 3].map((n) => evidence(id, n));
        ids = items.map((e) => e.id);
        return items;
      },
    );
    const text = await screen.findByTestId('ai-summary-text');
    await screen.findAllByTestId('evidence-item');
    const links = within(text).getAllByTestId('ai-summary-ref');
    expect(links.map((l) => l.textContent)).toEqual(['[1]']);
    expect(text).toHaveTextContent('公告 [1]，通知 [2]，热线 [9]。');
    const items = screen.getAllByTestId('evidence-item');
    expect(within(items[1]!).getByTestId('evidence-number')).toHaveTextContent('[1]');
    expect(within(items[0]!).queryByTestId('evidence-number')).toBeNull();
    fireEvent.click(links[0]!);
    expect(items[1]).toHaveAttribute('data-marked', 'true');
    expect(items[1]).toHaveFocus();
    await act(() => vi.advanceTimersByTimeAsync(MARK_MS));
    expect(items[1]).not.toHaveAttribute('data-marked');
  });

  it('CI-B-013 (2) 503 with Retry-After: 「生成中」, asked again after that many seconds, then shown', async () => {
    const tick = fakeClock();
    const answers = [
      () => err(503, 'AI_UNAVAILABLE', 'AI 暂时不可用', { 'Retry-After': '3' }),
      () => json(200, summaryOf('x')),
    ];
    const t = matched(
      {
        [DETAIL]: (c) => json(200, detailOf(claim({ id: idOf(c) }), { credibility: 'credible' })),
        [SUMMARY]: () => answers.shift()!(),
      },
      true,
    );
    expect(await screen.findByTestId('ai-generating')).toHaveTextContent('生成中');
    await tick(2900);
    expect(summaries(t.calls)).toHaveLength(1);
    await tick(200);
    expect(await screen.findByTestId('ai-summary-text')).toBeInTheDocument();
    expect(summaries(t.calls)).toHaveLength(2);
    expect(screen.queryByTestId('ai-generating')).toBeNull();
  });

  it('CI-B-013 (2) at most 5 retries, never faster than once a second; then 「AI 暂不可用」 and 「重试」 starts again', async () => {
    const tick = fakeClock();
    const t = matched(
      {
        [DETAIL]: (c) => json(200, detailOf(claim({ id: idOf(c) }), { credibility: 'credible' })),
        [SUMMARY]: () => err(503, 'AI_UNAVAILABLE', 'AI 暂时不可用', { 'Retry-After': '0' }),
      },
      true,
    );
    await screen.findByTestId('ai-generating');
    await tick(500);
    expect(summaries(t.calls)).toHaveLength(1);
    for (let i = 0; i < SUMMARY_MAX_RETRIES; i += 1) await tick(1000);
    expect(await screen.findByTestId('ai-unavailable')).toHaveTextContent('AI 暂不可用');
    expect(summaries(t.calls)).toHaveLength(1 + SUMMARY_MAX_RETRIES);
    await tick(10_000);
    expect(summaries(t.calls)).toHaveLength(1 + SUMMARY_MAX_RETRIES);
    fireEvent.click(screen.getByRole('button', { name: /^重\s?试$/ }));
    await waitFor(() => expect(summaries(t.calls)).toHaveLength(2 + SUMMARY_MAX_RETRIES));
  });

  it('CI-B-013 (2) a 503 without Retry-After (the model is down): 「AI 暂不可用」 at once, no automatic retry', async () => {
    const tick = fakeClock();
    const t = matched(
      {
        [DETAIL]: (c) => json(200, detailOf(claim({ id: idOf(c) }), { credibility: 'credible' })),
        [SUMMARY]: () => err(503, 'AI_UNAVAILABLE', 'AI 暂时不可用'),
      },
      true,
    );
    expect(await screen.findByTestId('ai-unavailable')).toBeInTheDocument();
    await tick(30_000);
    expect(summaries(t.calls)).toHaveLength(1);
    // E57: the card, the evidence and the votes work as usual
    expect(screen.getAllByTestId('evidence-item')).toHaveLength(3);
    expect(screen.getByTestId('credibility-vote')).toBeInTheDocument();
  });

  it('E58 a 403 shows nothing', async () => {
    const t = matched(
      {
        [DETAIL]: (c) => json(200, detailOf(claim({ id: idOf(c) }), { credibility: 'credible' })),
        [SUMMARY]: () => err(403, 'VOTE_REQUIRED_FOR_SUMMARY', '投票后才能查看 AI 摘要'),
      },
      true,
    );
    await waitFor(() => expect(summaries(t.calls)).toHaveLength(1));
    await screen.findAllByTestId('evidence-item');
    expect(screen.queryByTestId('ai-summary')).toBeNull();
    expect(screen.queryByText('投票后才能查看 AI 摘要')).toBeNull();
  });
});

describe('FR-PL-2 links of a matched claim', () => {
  it('「提交证据」 is a form in the card (CI-C-009 (4)); 「打开说法页」 opens the claim page; 「发起悬赏核实」 opens the bounty form for this claim', async () => {
    const t = matched({}, false);
    await screen.findAllByTestId('evidence-item');
    expect(screen.getByTestId('evidence-form')).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: '提交证据' })).toBeNull();
    expect(screen.getByRole('link', { name: '打开说法页' })).toHaveAttribute(
      'href',
      expect.stringContaining(`/claims/${t.claim.id}`),
    );
    expect(screen.getByRole('link', { name: '发起悬赏核实' })).toHaveAttribute(
      'href',
      expect.stringContaining(`/bounties/new?claim_id=${t.claim.id}`),
    );
  });

  it('CI-A-012 (2) a signed-in user gets 「提交证据」 and 「发起悬赏核实」 only when allowed_actions has them', async () => {
    matched({ [DETAIL]: (c) => json(200, detailOf(claim({ id: idOf(c) }), { allowed: ['vote'] })) }, true);
    await screen.findByText('小明');
    await waitFor(() => expect(screen.getByRole('button', { name: /^可\s?信$/ })).toBeEnabled());
    expect(screen.getByRole('link', { name: '打开说法页' })).toBeInTheDocument();
    expect(screen.queryByTestId('evidence-form')).toBeNull();
    expect(screen.queryByRole('link', { name: '发起悬赏核实' })).toBeNull();
  });
});
