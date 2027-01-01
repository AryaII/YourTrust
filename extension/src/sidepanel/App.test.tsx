import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import App from './App';
import { UnsupportedPageError } from './deps';
import {
  PAGE,
  claim,
  err,
  events,
  evidence,
  evidencePage,
  json,
  lookup,
  lookups,
  setup,
  tokenPair,
  type Call,
  type Handler,
} from '../test/fakeApi';
import { memoryStore } from '../lib/storage';
import type { Evidence } from '../api/types';
import { getAnonId } from '../lib/telemetry';
import { LOOKUP_TIMEOUT_MS } from '../lookup/lookup';
import { fakeClock } from '../test/clock';

const CLOSE = new RegExp('close|关闭', 'i');

/** Ant Design puts a space between two Chinese characters in a button: 「登 录」. */
const LOGIN = /^登\s?录$/;
const LOOKUP = 'POST /api/v1/claims/lookup';
const EVIDENCES = 'GET /api/v1/claims/{id}/evidences';
const SOURCES = 'POST /api/v1/claims/{id}/sources';

function evidenceFor(items: (claimId: string) => Evidence[]): Handler {
  return (c) => json(200, evidencePage(items(c.path.split('/')[4] ?? '')));
}

const three = evidenceFor((id) => [1, 2, 3].map((n) => evidence(id, n)));

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe('FR-PL-1', () => {
  it('looks the page up once when the panel opens, with url, domain_hash, trimmed title and snippet', async () => {
    const t = setup({ routes: { [LOOKUP]: () => json(200, lookup({})) } });
    render(<App deps={t.deps} />);
    expect(await screen.findByText('暂无说法')).toBeInTheDocument();
    expect(t.read).toHaveBeenCalledTimes(1);
    expect(lookups(t.calls)).toHaveLength(1);
    const body = lookups(t.calls)[0]!.body as Record<string, string>;
    expect(body.url).toBe(PAGE.url);
    expect(body.domain_hash).toMatch(/^[0-9a-f]{16}$/);
    expect(body.title).toBe('某新闻标题');
    expect(body.snippet).toBe('正文片段');
    expect(lookups(t.calls)[0]!.auth).toBeNull(); // guest: no token
  });

  it('exact: shows at most 3 bound claims, the first one open with its evidence', async () => {
    const exact = [
      claim({ title: '第一条' }),
      claim({ title: '第二条' }),
      claim(),
      claim({ title: '第四条' }),
    ];
    const t = setup({
      routes: { [LOOKUP]: () => json(200, lookup({ result_type: 'exact', exact })), [EVIDENCES]: three },
    });
    render(<App deps={t.deps} />);
    expect(await screen.findByText('已匹配说法')).toBeInTheDocument();
    expect(screen.getAllByTestId('claim-card')).toHaveLength(3);
    expect(screen.queryByText('第四条')).toBeNull();
    expect(await screen.findAllByTestId('evidence-item')).toHaveLength(3);
    // only the first card is open, so only its evidence was asked for
    expect(t.calls.filter((c) => c.path.endsWith('/evidences')).map((c) => c.path)).toEqual([
      `/api/v1/claims/${exact[0]!.id}/evidences`,
    ]);
    expect(screen.queryByRole('button', { name: '就是这条' })).toBeNull();
    await waitFor(() => expect(events(t.calls, 'lookup_result')).toHaveLength(1));
    expect(events(t.calls, 'lookup_result')[0]!.props).toMatchObject({
      result_type: 'exact',
      candidate_count: 0,
      claim_id: exact[0]!.id,
    });
  });

  it('related: up to 5 candidates in rank order, each with its basis; 「发起核实」 is offered', async () => {
    const candidates = [2, 1, 3].map((rank) => ({
      claim: claim({ title: `候选 ${rank}` }),
      similarity: 0.5,
      rank,
      basis: rank === 2 ? ('snippet' as const) : ('title' as const),
    }));
    const t = setup({
      routes: { [LOOKUP]: () => json(200, lookup({ result_type: 'related', candidates })) },
    });
    render(<App deps={t.deps} />);
    expect(await screen.findByText(/可能相关的说法/)).toBeInTheDocument();
    const cards = screen.getAllByTestId('claim-card');
    expect(cards.map((c) => within(c).getByText(/^候选/).textContent)).toEqual([
      '候选 1',
      '候选 2',
      '候选 3',
    ]);
    expect(within(cards[1]!).getByText('片段相似')).toBeInTheDocument();
    expect(within(cards[0]!).getByText('标题相似')).toBeInTheDocument();
    expect(screen.getAllByRole('button', { name: '就是这条' })).toHaveLength(3);
    expect(screen.getByRole('button', { name: '发起核实' })).toBeInTheDocument();
  });

  it('none: 「暂无说法」 with the entry to start a verification', async () => {
    const t = setup({ routes: { [LOOKUP]: () => json(200, lookup({ result_type: 'none' })) } });
    render(<App deps={t.deps} />);
    expect(await screen.findByText('暂无说法')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: '发起核实' })).toBeInTheDocument();
  });

  it('CI-B-036 related claims unavailable: says so and to retry, not 「暂无说法」; 「重新查询」 asks the server again', async () => {
    let n = 0;
    const t = setup({
      routes: {
        [LOOKUP]: () =>
          json(200, ++n === 1 ? lookup({ result_type: 'none', similar_unavailable: true }) : lookup({})),
      },
    });
    render(<App deps={t.deps} />);
    expect(await screen.findByTestId('similar-unavailable')).toHaveTextContent(
      '可能相关暂时不可用，请稍后重试',
    );
    expect(screen.getByText('这个网页还没有关联说法')).toBeInTheDocument();
    expect(screen.queryByText('暂无说法')).toBeNull();
    expect(screen.queryByText(/可以由你发起核实/)).toBeNull();
    // can_create is unchanged (owner, CI-B-036 (1)): the entry stays
    expect(screen.getByRole('button', { name: '发起核实' })).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: '重新查询' }));
    expect(await screen.findByText('暂无说法')).toBeInTheDocument();
    expect(screen.queryByTestId('similar-unavailable')).toBeNull();
    expect(lookups(t.calls)).toHaveLength(2);
  });

  it('CI-B-036 reopening the panel within 5 seconds after an unavailable answer asks the server again', async () => {
    const cache = memoryStore();
    const routes = { [LOOKUP]: () => json(200, lookup({ result_type: 'none', similar_unavailable: true })) };
    const a = setup({ routes, cache });
    const first = render(<App deps={a.deps} />);
    await screen.findByTestId('similar-unavailable');
    first.unmount();
    const b = setup({ routes, cache });
    render(<App deps={b.deps} />);
    expect(await screen.findByTestId('similar-unavailable')).toBeInTheDocument();
    expect(lookups(b.calls)).toHaveLength(1);
  });

  it('CI-B-036 an exact match with related claims unavailable shows the exact match as usual', async () => {
    const exact = [claim({ title: '第一条' })];
    const t = setup({
      routes: {
        [LOOKUP]: () => json(200, lookup({ result_type: 'exact', exact, similar_unavailable: true })),
        [EVIDENCES]: three,
      },
    });
    render(<App deps={t.deps} />);
    expect(await screen.findByText('已匹配说法')).toBeInTheDocument();
    expect(screen.getByText('第一条')).toBeInTheDocument();
    expect(screen.queryByTestId('similar-unavailable')).toBeNull();
  });

  it('E56 unverifiable page: 「暂不核实」 and no entry to start a verification', async () => {
    const t = setup({
      routes: { [LOOKUP]: () => json(200, lookup({ result_type: 'unverifiable', can_create: false })) },
    });
    render(<App deps={t.deps} />);
    expect(await screen.findByText('这个页面暂不核实')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: '发起核实' })).toBeNull();
    expect(screen.queryByRole('textbox', { name: '要核实的说法' })).toBeNull();
  });

  it('E13 server error: 「暂时无法查询，请稍后重试」 and a retry button', async () => {
    let n = 0;
    const t = setup({
      routes: {
        [LOOKUP]: () =>
          ++n === 1 ? err(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用') : json(200, lookup({})),
      },
    });
    render(<App deps={t.deps} />);
    expect(await screen.findByText('暂时无法查询，请稍后重试')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: '重新查询' }));
    expect(await screen.findByText('暂无说法')).toBeInTheDocument();
    expect(lookups(t.calls)).toHaveLength(2);
  });

  it('E13 network down: same message, the page is not affected', async () => {
    const t = setup({ routes: { [LOOKUP]: () => Promise.reject(new TypeError('Failed to fetch')) } });
    render(<App deps={t.deps} />);
    expect(await screen.findByText('暂时无法查询，请稍后重试')).toBeInTheDocument();
  });

  it('E24 a URL over 2048 characters is not sent; binding a candidate is then impossible', async () => {
    const long = `https://example.com/a?q=${'x'.repeat(2100)}`;
    const candidates = [{ claim: claim(), similarity: 0.5, rank: 1, basis: 'title' as const }];
    const t = setup({
      page: { ...PAGE, url: long },
      routes: { [LOOKUP]: () => json(200, lookup({ result_type: 'related', candidates })) },
    });
    render(<App deps={t.deps} />);
    const btn = await screen.findByRole('button', { name: '就是这条' });
    const body = lookups(t.calls)[0]!.body as Record<string, string>;
    expect(body.url).toBeUndefined();
    expect(body.domain_hash).toMatch(/^[0-9a-f]{16}$/);
    expect(btn).toBeDisabled();
  });

  it('reopening the panel on the same tab within 5 seconds reuses the result', async () => {
    const cache = memoryStore();
    const routes = { [LOOKUP]: () => json(200, lookup({})) };
    const a = setup({ routes, cache });
    const first = render(<App deps={a.deps} />);
    await screen.findByText('暂无说法');
    first.unmount();
    const b = setup({ routes, cache });
    render(<App deps={b.deps} />);
    expect(await screen.findByText('暂无说法')).toBeInTheDocument();
    expect(lookups(b.calls)).toHaveLength(0);
  });

  it('a signed-in user restores the session before the lookup, so it carries the token', async () => {
    const t = setup({ signedIn: true, routes: { [LOOKUP]: () => json(200, lookup({})) } });
    render(<App deps={t.deps} />);
    await screen.findByText('暂无说法');
    expect(lookups(t.calls)[0]!.auth).toBe('Bearer at2');
    expect(await screen.findByText('小明')).toBeInTheDocument();
  });

  it('telemetry carries only domain_hash and ids, never the URL, title or snippet', async () => {
    const t = setup({ routes: { [LOOKUP]: () => json(200, lookup({})) } });
    render(<App deps={t.deps} />);
    await screen.findByText('暂无说法');
    await waitFor(() => expect(events(t.calls)).toHaveLength(2));
    expect(events(t.calls).map((e) => e.event_name)).toEqual(['panel_opened', 'lookup_result']);
    const sent = JSON.stringify(t.calls.filter((c) => c.path === '/api/v1/events').map((c) => c.body));
    expect(sent).not.toContain('example.com');
    expect(sent).not.toContain('某新闻标题');
    expect(sent).not.toContain('正文片段');
  });
});

describe('FR-PL-2', () => {
  it('before voting the panel shows the evidence list only: no vote count, no percentage, no AI summary', async () => {
    const exact = [claim({ vote_count: 987654 })];
    const t = setup({
      routes: { [LOOKUP]: () => json(200, lookup({ result_type: 'exact', exact })), [EVIDENCES]: three },
    });
    const { container } = render(<App deps={t.deps} />);
    expect(await screen.findAllByTestId('evidence-item')).toHaveLength(3);
    const text = container.textContent ?? '';
    expect(text).not.toContain('987654');
    expect(text).not.toContain('4321'); // tips_total is not shown either
    // The vote and like buttons are there (prototype), but no number of votes, no percentage and no summary.
    expect(text).not.toMatch(/%|\d\s*票|\d\s*人/);
    expect(screen.queryByTestId('ai-summary')).toBeNull();
    expect(screen.getByText('投票后显示 AI 总结')).toBeInTheDocument();
    expect(t.calls.some((c) => c.path.includes('ai-summary') || c.path.includes('/votes'))).toBe(false);
  });

  it('asks for 3 evidence items and shows them as plain text', async () => {
    const exact = [claim()];
    const t = setup({
      routes: {
        [LOOKUP]: () => json(200, lookup({ result_type: 'exact', exact })),
        [EVIDENCES]: evidenceFor((id) => [
          evidence(id, 1, { body: '<b>粗体</b><img src=x onerror=alert(1)>' }),
        ]),
      },
    });
    const { container } = render(<App deps={t.deps} />);
    expect(await screen.findByText('<b>粗体</b><img src=x onerror=alert(1)>')).toBeInTheDocument();
    expect(container.querySelector('b, img')).toBeNull();
    expect(t.calls.find((c) => c.path.endsWith('/evidences'))!.query).toBe('?page=1&page_size=3');
  });

  it('fewer than 3 shows what there is; none shows 「暂无证据」 with an entry to add one', async () => {
    const exact = [claim(), claim()];
    const t = setup({
      routes: {
        [LOOKUP]: () => json(200, lookup({ result_type: 'exact', exact })),
        [EVIDENCES]: evidenceFor((id) => (id === exact[0]!.id ? [] : [evidence(id, 1)])),
      },
    });
    render(<App deps={t.deps} />);
    expect(await screen.findByText('暂无证据')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: '补充证据' })).toHaveAttribute(
      'href',
      expect.stringContaining(`/claims/${exact[0]!.id}`),
    );
    fireEvent.click(screen.getAllByTestId('claim-card')[1]!);
    expect(await screen.findAllByTestId('evidence-item')).toHaveLength(1);
  });

  it('a source link is offered only for http(s) addresses', async () => {
    const exact = [claim()];
    const t = setup({
      routes: {
        [LOOKUP]: () => json(200, lookup({ result_type: 'exact', exact })),
        [EVIDENCES]: evidenceFor((id) => [
          evidence(id, 1, { source_url: 'javascript:alert(1)' }),
          evidence(id, 2, { source_url: 'https://ok.example/x' }),
        ]),
      },
    });
    render(<App deps={t.deps} />);
    expect(await screen.findAllByTestId('evidence-item')).toHaveLength(2);
    const links = screen.getAllByRole('link', { name: '查看原文' });
    expect(links).toHaveLength(1);
    expect(links[0]).toHaveAttribute('href', 'https://ok.example/x');
    expect(document.querySelector('a[href^="javascript"]')).toBeNull();
  });

  it('E23 a browser page (chrome://, new tab) shows 「当前页面不支持查询」 and sends nothing', async () => {
    const t = setup({ routes: {}, read: () => Promise.reject(new UnsupportedPageError()) });
    render(<App deps={t.deps} />);
    expect(await screen.findByText('当前页面不支持查询')).toBeInTheDocument();
    expect(t.calls).toHaveLength(0);
  });

  it('E23 a local file read by the content script is not looked up either', async () => {
    const t = setup({ routes: {}, page: { url: 'file:///home/a.html', title: 'a', snippet: 'b' } });
    render(<App deps={t.deps} />);
    expect(await screen.findByText('当前页面不支持查询')).toBeInTheDocument();
    expect(lookups(t.calls)).toHaveLength(0);
    expect(events(t.calls)).toHaveLength(0);
  });
});

describe('FR-PL-5', () => {
  const candidates = [
    { claim: claim({ title: '候选甲' }), similarity: 0.8, rank: 1, basis: 'title' as const },
    { claim: claim({ title: '候选乙' }), similarity: 0.6, rank: 2, basis: 'snippet' as const },
  ];
  const related = () => json(200, lookup({ result_type: 'related', candidates }));
  const sources = (calls: Call[]) => calls.filter((c) => c.method === 'POST' && c.path.endsWith('/sources'));

  it('E14 a guest clicking 「就是这条」 gets the login prompt and nothing is bound', async () => {
    const t = setup({ routes: { [LOOKUP]: related } });
    render(<App deps={t.deps} />);
    fireEvent.click((await screen.findAllByRole('button', { name: '就是这条' }))[0]!);
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: '去网站注册' })).toBeInTheDocument();
    expect(sources(t.calls)).toHaveLength(0);
    await waitFor(() => expect(events(t.calls, 'login_prompted')).toHaveLength(1));
    expect(events(t.calls, 'login_prompted')[0]!.props).toEqual({ trigger: 'bind_confirm' });
  });

  it('a signed-in user binds the page URL to the candidate; the button is disabled while waiting, then 「已确认」', async () => {
    let release!: () => void;
    const gate = new Promise<void>((r) => (release = r));
    const t = setup({
      signedIn: true,
      routes: {
        [LOOKUP]: related,
        [SOURCES]: async (c) => {
          await gate;
          return json(200, { claim_id: c.path.split('/')[4], url_hash: 'h', bound: true });
        },
      },
    });
    render(<App deps={t.deps} />);
    const btn = (await screen.findAllByRole('button', { name: '就是这条' }))[1]!;
    fireEvent.click(btn);
    await waitFor(() => expect(sources(t.calls)).toHaveLength(1));
    expect(btn).toBeDisabled();
    fireEvent.click(btn); // a second click while waiting sends nothing
    await act(async () => release());
    expect(await screen.findByRole('button', { name: '已确认' })).toBeDisabled();
    expect(sources(t.calls)).toHaveLength(1);
    const call = sources(t.calls)[0]!;
    expect(call.path).toBe(`/api/v1/claims/${candidates[1]!.claim.id}/sources`);
    expect(call.body).toEqual({ url: PAGE.url, candidate_rank: 2, via: 'manual' });
    expect(call.auth).toBe('Bearer at2');
    await waitFor(() => expect(events(t.calls, 'lookup_bind_confirmed')).toHaveLength(1));
    expect(events(t.calls, 'lookup_bind_confirmed')[0]!.props).toEqual({
      claim_id: candidates[1]!.claim.id,
      candidate_rank: 2,
      via: 'manual',
    });
    // the other candidate is still open to confirm (one URL may be bound to several claims)
    expect(screen.getByRole('button', { name: '就是这条' })).toBeEnabled();
  });

  it('E27 a repeated confirm (bound=false) shows the same 「已确认」', async () => {
    const t = setup({
      signedIn: true,
      routes: {
        [LOOKUP]: related,
        [SOURCES]: (c) => json(200, { claim_id: c.path.split('/')[4], url_hash: 'h', bound: false }),
      },
    });
    render(<App deps={t.deps} />);
    fireEvent.click((await screen.findAllByRole('button', { name: '就是这条' }))[0]!);
    expect(await screen.findByRole('button', { name: '已确认' })).toBeDisabled();
  });

  it('E28 the 21st binding in an hour: the server message with the wait, and the button can be used again', async () => {
    const t = setup({
      signedIn: true,
      routes: {
        [LOOKUP]: related,
        [SOURCES]: () => err(429, 'BIND_RATE_LIMITED', '绑定过于频繁，请稍后再试', { 'Retry-After': '1200' }),
      },
    });
    render(<App deps={t.deps} />);
    fireEvent.click((await screen.findAllByRole('button', { name: '就是这条' }))[0]!);
    expect(await screen.findByText('绑定过于频繁，请稍后再试（请 20 分钟后再试）')).toBeInTheDocument();
    expect(screen.getAllByRole('button', { name: '就是这条' })[0]).toBeEnabled();
  });

  it('CLAIM_FOLDED: the claim was folded after the lookup; the reason is shown', async () => {
    const t = setup({
      signedIn: true,
      routes: { [LOOKUP]: related, [SOURCES]: () => err(409, 'CLAIM_FOLDED', '该说法已折叠') },
    });
    render(<App deps={t.deps} />);
    fireEvent.click((await screen.findAllByRole('button', { name: '就是这条' }))[0]!);
    expect(await screen.findByText('该说法已折叠')).toBeInTheDocument();
  });

  it('a binding drops the reused result, so reopening the panel asks the server again', async () => {
    const cache = memoryStore();
    const routes = {
      [LOOKUP]: related,
      [SOURCES]: (c: { path: string }) =>
        json(200, { claim_id: c.path.split('/')[4], url_hash: 'h', bound: true }),
    };
    const a = setup({ signedIn: true, routes, cache });
    const first = render(<App deps={a.deps} />);
    fireEvent.click((await screen.findAllByRole('button', { name: '就是这条' }))[0]!);
    await screen.findByRole('button', { name: '已确认' });
    first.unmount();
    const b = setup({ signedIn: true, routes, cache });
    render(<App deps={b.deps} />);
    await screen.findAllByRole('button', { name: '就是这条' });
    expect(lookups(b.calls)).toHaveLength(1);
  }, 15_000);
});

describe('FR-AC-8', () => {
  it('a guest sees 「访客」 and the first 6 characters of the local anon_id; guest events carry it, no token', async () => {
    const t = setup({ routes: { [LOOKUP]: () => json(200, lookup({})) } });
    render(<App deps={t.deps} />);
    await screen.findByText('暂无说法');
    const anon = (await t.local.get('yt.anon_id'))!;
    expect(await screen.findByText(`访客 ${anon.slice(0, 6)}`)).toBeInTheDocument();
    await waitFor(() => expect(events(t.calls)).toHaveLength(2));
    expect(events(t.calls).every((e) => e.anon_id === anon)).toBe(true);
    expect(t.calls.filter((c) => c.path === '/api/v1/events').every((c) => c.auth === null)).toBe(true);
  });

  it('a signed-in user sends events with the token and without anon_id', async () => {
    const t = setup({ signedIn: true, routes: { [LOOKUP]: () => json(200, lookup({})) } });
    render(<App deps={t.deps} />);
    await screen.findByText('暂无说法');
    await waitFor(() => expect(events(t.calls)).toHaveLength(2));
    expect(events(t.calls).every((e) => e.anon_id === undefined)).toBe(true);
    expect(t.calls.filter((c) => c.path === '/api/v1/events').every((c) => c.auth === 'Bearer at2')).toBe(
      true,
    );
  });

  it('E14 a guest clicking 「发起核实」 gets the login prompt (trigger create_claim); nothing opens', async () => {
    const open = vi.spyOn(window, 'open').mockImplementation(() => null);
    const t = setup({ routes: { [LOOKUP]: () => json(200, lookup({})) } });
    render(<App deps={t.deps} />);
    fireEvent.click(await screen.findByRole('button', { name: '发起核实' }));
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    expect(open).not.toHaveBeenCalled();
    await waitFor(() =>
      expect(events(t.calls, 'login_prompted')[0]?.props).toEqual({ trigger: 'create_claim' }),
    );
  });

  it('a signed-in user clicking 「发起核实」 creates the claim in the panel with the page title and URL', async () => {
    const t = setup({
      signedIn: true,
      routes: {
        [LOOKUP]: () => json(200, lookup({})),
        'POST /api/v1/claims': (c) =>
          json(201, {
            claim: claim({ title: (c.body as { title: string }).title }),
            creator: { id: 'u', nickname: '小明' },
            stats: null,
            my_votes: null,
            ai_summary_available: false,
          }),
      },
    });
    render(<App deps={t.deps} />);
    await screen.findByText('小明');
    fireEvent.click(await screen.findByRole('button', { name: '发起核实' }));
    expect(await screen.findByText('已创建说法，状态：尚无定论')).toBeInTheDocument();
    const create = t.calls.find((c) => c.method === 'POST' && c.path === '/api/v1/claims')!;
    expect(create.body).toEqual({
      title: '某新闻标题',
      domain: 'livelihood',
      source_url: PAGE.url,
      via: 'plugin',
    });
  });

  it('logging in from the prompt signs the panel in; the next 「就是这条」 binds', async () => {
    const candidates = [{ claim: claim(), similarity: 0.8, rank: 1, basis: 'title' as const }];
    const t = setup({
      routes: {
        [LOOKUP]: () => json(200, lookup({ result_type: 'related', candidates })),
        'POST /api/v1/auth/login': () => json(200, tokenPair(5)),
        [SOURCES]: (c) => json(200, { claim_id: c.path.split('/')[4], url_hash: 'h', bound: true }),
      },
    });
    render(<App deps={t.deps} />);
    fireEvent.click(await screen.findByRole('button', { name: '就是这条' }));
    const dialog = await screen.findByRole('dialog');
    fireEvent.change(within(dialog).getByLabelText('邮箱或手机号'), { target: { value: ' a@b.cn ' } });
    fireEvent.change(within(dialog).getByLabelText('密码'), { target: { value: 'pw-123456' } }); // gitleaks:allow
    fireEvent.click(within(dialog).getByRole('button', { name: LOGIN }));
    expect(await screen.findByText('小明')).toBeInTheDocument();
    expect(t.calls.find((c) => c.path === '/api/v1/auth/login')!.body).toEqual({
      account: 'a@b.cn',
      password: 'pw-123456', // gitleaks:allow
    });
    expect(await t.local.get('yt.refresh_token')).toBe('rt5');
    fireEvent.click(screen.getByRole('button', { name: '就是这条' }));
    expect(await screen.findByRole('button', { name: '已确认' })).toBeInTheDocument();
    expect(t.calls.find((c) => c.path.endsWith('/sources'))!.auth).toBe('Bearer at5');
  });

  it('a wrong password shows the server message and stays a guest', async () => {
    const t = setup({
      routes: {
        [LOOKUP]: () => json(200, lookup({})),
        'POST /api/v1/auth/login': () => err(401, 'INVALID_CREDENTIALS', '账号或密码错误'),
      },
    });
    render(<App deps={t.deps} />);
    await screen.findByText('暂无说法');
    fireEvent.click(screen.getByRole('button', { name: LOGIN }));
    const dialog = await screen.findByRole('dialog');
    fireEvent.change(within(dialog).getByLabelText('邮箱或手机号'), { target: { value: 'a@b.cn' } });
    fireEvent.change(within(dialog).getByLabelText('密码'), { target: { value: 'nope' } });
    fireEvent.click(within(dialog).getByRole('button', { name: LOGIN }));
    expect(await within(dialog).findByText('账号或密码错误')).toBeInTheDocument();
    expect(await t.local.get('yt.refresh_token')).toBeNull();
  });
});

describe('review fixes', () => {
  it('FR-PL-1 E13 a stored session whose refresh hangs still ends in the 3-second message', async () => {
    const t = setup({
      signedIn: true,
      routes: {
        'POST /api/v1/auth/refresh': () => new Promise<Response>(() => undefined),
        [LOOKUP]: () => json(200, lookup({})),
      },
    });
    const tick = fakeClock();
    const start = performance.now();
    render(<App deps={t.deps} />);
    // Not before the limit (500 ms margin: the fake clock also moves with real time while the panel renders) …
    await tick(start + LOOKUP_TIMEOUT_MS - 500 - performance.now());
    expect(screen.queryByText('暂时无法查询，请稍后重试')).not.toBeInTheDocument();
    // … and right at it: no more than 100 ms of fake time after the limit.
    await tick(start + LOOKUP_TIMEOUT_MS - performance.now());
    expect(
      await screen.findByText('暂时无法查询，请稍后重试', undefined, { timeout: 100 }),
    ).toBeInTheDocument();
  });

  it('FR-AC-8 a signed-in user whose refresh is slower than the page read sends no anon_id', async () => {
    let release!: () => void;
    const slow = new Promise<void>((r) => (release = r));
    const t = setup({
      signedIn: true,
      routes: {
        'POST /api/v1/auth/refresh': async () => {
          await slow;
          return json(200, tokenPair(2));
        },
        [LOOKUP]: () => json(200, lookup({})),
      },
    });
    render(<App deps={t.deps} />);
    await act(() => new Promise((r) => setTimeout(r, 50))); // the page read and panel_opened happen while the refresh waits
    await act(async () => release());
    await screen.findByText('暂无说法');
    await waitFor(() => expect(events(t.calls)).toHaveLength(2));
    expect(events(t.calls).every((e) => e.anon_id === undefined)).toBe(true);
    expect(t.calls.filter((c) => c.path === '/api/v1/events').every((c) => c.auth === 'Bearer at2')).toBe(
      true,
    );
  });

  it('FR-AC-8 logging in starts a new telemetry session_id, so guest and user events are not linked', async () => {
    const t = setup({
      routes: {
        [LOOKUP]: () => json(200, lookup({})),
        'POST /api/v1/auth/login': () => json(200, tokenPair(5)),
      },
    });
    render(<App deps={t.deps} />);
    await screen.findByText('暂无说法');
    await waitFor(() => expect(events(t.calls)).toHaveLength(2));
    fireEvent.click(screen.getByRole('button', { name: LOGIN }));
    const dialog = await screen.findByRole('dialog');
    fireEvent.change(within(dialog).getByLabelText('邮箱或手机号'), { target: { value: 'a@b.cn' } });
    fireEvent.change(within(dialog).getByLabelText('密码'), { target: { value: 'pw' } });
    fireEvent.click(within(dialog).getByRole('button', { name: LOGIN }));
    await screen.findByText('小明');
    // the next event of the same panel, now as a user (the reused lookup result would send none)
    t.deps.telemetry.track({ name: 'login_prompted', props: { trigger: 'other' } });
    await waitFor(() => expect(events(t.calls)).toHaveLength(4)); // + login_prompted(profile) as a guest
    const all = t.calls
      .filter((c) => c.path === '/api/v1/events')
      .flatMap((c) => (c.body as { events: { session_id: string; anon_id?: string }[] }).events);
    const guestIds = new Set(all.filter((e) => e.anon_id).map((e) => e.session_id));
    const userIds = new Set(all.filter((e) => !e.anon_id).map((e) => e.session_id));
    expect(guestIds.size).toBe(1);
    expect(userIds.size).toBe(1);
    for (const id of userIds) expect(guestIds.has(id)).toBe(false);
  });

  it('FR-AC-8 the header 「登录」 shows the same prompt and reports trigger profile', async () => {
    const t = setup({ routes: { [LOOKUP]: () => json(200, lookup({})) } });
    render(<App deps={t.deps} />);
    await screen.findByText('暂无说法');
    fireEvent.click(screen.getByRole('button', { name: LOGIN }));
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    await waitFor(() => expect(events(t.calls, 'login_prompted')[0]?.props).toEqual({ trigger: 'profile' }));
  });

  it('FR-AC-8 a 401 LOGIN_REQUIRED from the server opens the prompt and is counted', async () => {
    const candidates = [{ claim: claim(), similarity: 0.8, rank: 1, basis: 'title' as const }];
    const t = setup({
      signedIn: true,
      routes: {
        [LOOKUP]: () => json(200, lookup({ result_type: 'related', candidates })),
        [SOURCES]: () => err(401, 'LOGIN_REQUIRED', '完整功能请登录'),
      },
    });
    render(<App deps={t.deps} />);
    fireEvent.click(await screen.findByRole('button', { name: '就是这条' }));
    expect(await screen.findByRole('dialog')).toBeInTheDocument();
    await waitFor(() => expect(events(t.calls, 'login_prompted')[0]?.props).toEqual({ trigger: 'other' }));
    expect(screen.getByRole('button', { name: '就是这条' })).toBeEnabled();
  });

  it('FR-AC-8 reopening the dialog does not show the last error', async () => {
    const t = setup({
      routes: {
        [LOOKUP]: () => json(200, lookup({})),
        'POST /api/v1/auth/login': () => err(401, 'INVALID_CREDENTIALS', '账号或密码错误'),
      },
    });
    render(<App deps={t.deps} />);
    await screen.findByText('暂无说法');
    fireEvent.click(screen.getByRole('button', { name: LOGIN }));
    let dialog = await screen.findByRole('dialog');
    fireEvent.change(within(dialog).getByLabelText('邮箱或手机号'), { target: { value: 'a@b.cn' } });
    fireEvent.change(within(dialog).getByLabelText('密码'), { target: { value: 'nope' } });
    fireEvent.click(within(dialog).getByRole('button', { name: LOGIN }));
    await within(dialog).findByText('账号或密码错误');
    fireEvent.click(within(dialog).getByRole('button', { name: CLOSE }));
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    fireEvent.click(screen.getByRole('button', { name: LOGIN }));
    dialog = await screen.findByRole('dialog');
    expect(within(dialog).queryByText('账号或密码错误')).toBeNull();
  });

  it('FR-PL-1 「重新查询」 looks up again but is not another panel_opened', async () => {
    const t = setup({ routes: { [LOOKUP]: () => json(200, lookup({})) } });
    render(<App deps={t.deps} />);
    await screen.findByText('暂无说法');
    fireEvent.click(screen.getByRole('button', { name: '重新查询' }));
    await waitFor(() => expect(t.read).toHaveBeenCalledTimes(2));
    await screen.findByText('暂无说法');
    await waitFor(() => expect(events(t.calls, 'lookup_result').length).toBeGreaterThanOrEqual(1));
    expect(events(t.calls, 'panel_opened')).toHaveLength(1);
  });

  it('FR-AC-8 parallel first calls of getAnonId give one id', async () => {
    const store = memoryStore();
    const ids = await Promise.all([getAnonId(store), getAnonId(store), getAnonId(store)]);
    expect(new Set(ids).size).toBe(1);
    expect(await store.get('yt.anon_id')).toBe(ids[0]);
  });
});
