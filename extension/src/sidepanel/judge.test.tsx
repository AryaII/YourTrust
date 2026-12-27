import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import App from './App';
import { claim, err, events, json, lookup, setup, type Call, type Handler } from '../test/fakeApi';
import type { LookupCandidate } from '../api/types';
import { JUDGE_TIMEOUT_MS } from '../lookup/judge';
import { fakeClock } from '../test/clock';

const LOOKUP = 'POST /api/v1/claims/lookup';
const JUDGE = 'POST /api/v1/claims/lookup/judge';
const SOURCES = 'POST /api/v1/claims/{id}/sources';
const LOGOUT = 'POST /api/v1/auth/logout';

const ASK = 'AI 帮我判断';
const OFF = '暂不可用';

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

/** `n` candidates, given to the lookup out of rank order (the panel sorts them). */
function candidates(n: number): LookupCandidate[] {
  return Array.from({ length: n }, (_, i) => ({
    claim: claim({ title: `候选 ${i + 1}` }),
    similarity: 0.9 - i / 10,
    rank: i + 1,
    basis: 'title' as const,
  })).reverse();
}

const byRank = (cs: LookupCandidate[]) => [...cs].sort((a, b) => a.rank - b.rank);
const judges = (calls: Call[]) =>
  calls.filter((c) => c.method === 'POST' && c.path.endsWith('/lookup/judge'));
const sources = (calls: Call[]) => calls.filter((c) => c.method === 'POST' && c.path.endsWith('/sources'));
const bound = (c: Call) => json(200, { claim_id: c.path.split('/')[4], url_hash: 'h', bound: true });

function panel(cs: LookupCandidate[], judge: Handler, more: Record<string, Handler> = {}, signedIn = true) {
  const t = setup({
    signedIn,
    routes: {
      [LOOKUP]: () => json(200, lookup({ result_type: 'related', candidates: cs })),
      [JUDGE]: judge,
      ...more,
    },
  });
  render(<App deps={t.deps} />);
  return t;
}

async function ask() {
  const btn = await screen.findByRole('button', { name: ASK });
  await waitFor(() => expect(screen.getByText(/^小明$/)).toBeInTheDocument()); // the session is restored
  fireEvent.click(btn);
  return btn;
}

const box = () => screen.getByTestId('judge');

describe('FR-PL-6', () => {
  it('sends the first 3 candidates in rank order with the title and snippet the lookup sent; nothing is bound', async () => {
    const cs = candidates(5);
    let release!: () => void;
    const gate = new Promise<void>((r) => (release = r));
    const t = panel(cs, async (c) => {
      await gate;
      const ids = (c.body as { candidate_ids: string[] }).candidate_ids;
      return json(200, { result: 'ok', verdict: 'same', same_claim_id: ids[1], reason: '都在说同一次停水' });
    });
    expect(await screen.findByText('AI 只看前 3 条，结果仅供参考')).toBeInTheDocument();
    const btn = await ask();
    await waitFor(() => expect(judges(t.calls)).toHaveLength(1));
    expect(btn).toBeDisabled(); // a second click while waiting sends nothing
    fireEvent.click(btn);
    await act(async () => release());
    expect(await within(box()).findByText('可能是第 2 条')).toBeInTheDocument();
    expect(within(box()).getByText('依据：都在说同一次停水')).toBeInTheDocument();
    const call = judges(t.calls)[0]!;
    expect(call.body).toEqual({
      candidate_ids: byRank(cs)
        .slice(0, 3)
        .map((c) => c.claim.id),
      title: '某新闻标题',
      snippet: '正文片段',
    });
    expect(call.auth).toBe('Bearer at2');
    expect(judges(t.calls)).toHaveLength(1);
    expect(sources(t.calls)).toHaveLength(0);
    // still the user's decision: every 「就是这条」 is there and enabled
    for (const b of screen.getAllByRole('button', { name: '就是这条' })) expect(b).toBeEnabled();
    await waitFor(() => expect(events(t.calls, 'ai_judge_requested')).toHaveLength(1));
    expect(events(t.calls, 'ai_judge_requested')[0]!.props).toEqual({ candidate_count: 3, result: 'ok' });
  });

  it('a fast double click before the button is disabled sends one request (one AI call)', async () => {
    const t = panel(candidates(3), () =>
      json(200, { result: 'ok', verdict: 'unsure', same_claim_id: null, reason: null }),
    );
    const btn = await screen.findByRole('button', { name: ASK });
    await waitFor(() => expect(screen.getByText(/^小明$/)).toBeInTheDocument());
    fireEvent.click(btn);
    fireEvent.click(btn);
    expect(await within(box()).findByText('AI 无法确定，请自己判断')).toBeInTheDocument();
    await new Promise((r) => setTimeout(r, 20));
    expect(judges(t.calls)).toHaveLength(1);
  });

  it('fewer than 3 candidates: all are sent and no 「只看前 3 条」 note', async () => {
    const cs = candidates(2);
    const t = panel(cs, () =>
      json(200, { result: 'ok', verdict: 'different', same_claim_id: null, reason: null }),
    );
    await ask();
    expect(await within(box()).findByText('都不是同一说法')).toBeInTheDocument();
    expect((judges(t.calls)[0]!.body as { candidate_ids: string[] }).candidate_ids).toEqual(
      byRank(cs).map((c) => c.claim.id),
    );
    expect(screen.getByText('结果仅供参考')).toBeInTheDocument();
    expect(within(box()).queryByText(/^依据/)).toBeNull(); // no reason, no line
  });

  it('different: 「都不是同一说法」 with the reason', async () => {
    panel(candidates(3), () =>
      json(200, { result: 'ok', verdict: 'different', same_claim_id: null, reason: '网页讲的是另一座城市' }),
    );
    await ask();
    expect(await within(box()).findByText('都不是同一说法')).toBeInTheDocument();
    expect(within(box()).getByText('依据：网页讲的是另一座城市')).toBeInTheDocument();
  });

  it('unsure: 「AI 无法确定，请自己判断」', async () => {
    panel(candidates(3), () =>
      json(200, { result: 'ok', verdict: 'unsure', same_claim_id: null, reason: '网页内容太少' }),
    );
    await ask();
    expect(await within(box()).findByText('AI 无法确定，请自己判断')).toBeInTheDocument();
  });

  it('a 「same」 that names no candidate that was sent is shown as unsure, never as a row number', async () => {
    panel(candidates(4), () =>
      json(200, { result: 'ok', verdict: 'same', same_claim_id: '01HZZZZZZZZZZZZZZZZZZZZZZ9', reason: null }),
    );
    await ask();
    expect(await within(box()).findByText('AI 无法确定，请自己判断')).toBeInTheDocument();
    expect(within(box()).queryByText(/可能是第/)).toBeNull();
  });

  it('the reason is plain text', async () => {
    panel(candidates(3), () =>
      json(200, {
        result: 'ok',
        verdict: 'unsure',
        same_claim_id: null,
        reason: '<b>见</b><img src=x onerror=alert(1)>',
      }),
    );
    await ask();
    expect(await within(box()).findByText('依据：<b>见</b><img src=x onerror=alert(1)>')).toBeInTheDocument();
    expect(box().querySelector('img, b')).toBeNull();
  });

  it('confirming the candidate the AI named is recorded as via ai; another candidate stays manual', async () => {
    const cs = candidates(3);
    const named = byRank(cs)[0]!;
    const t = panel(
      cs,
      () => json(200, { result: 'ok', verdict: 'same', same_claim_id: named.claim.id, reason: null }),
      { [SOURCES]: bound },
    );
    await ask();
    expect(await within(box()).findByText('可能是第 1 条')).toBeInTheDocument();
    const rows = screen.getAllByTestId('claim-card');
    fireEvent.click(within(rows[0]!).getByRole('button', { name: '就是这条' }));
    await waitFor(() => expect(sources(t.calls)).toHaveLength(1));
    fireEvent.click(within(rows[2]!).getByRole('button', { name: '就是这条' }));
    await waitFor(() => expect(sources(t.calls)).toHaveLength(2));
    expect(sources(t.calls).map((c) => (c.body as { via: string }).via)).toEqual(['ai', 'manual']);
    expect(sources(t.calls)[0]!.body).toMatchObject({ candidate_rank: 1 });
    await waitFor(() => expect(events(t.calls, 'lookup_bind_confirmed')).toHaveLength(2));
    expect(events(t.calls, 'lookup_bind_confirmed').map((e) => (e.props as { via: string }).via)).toEqual([
      'ai',
      'manual',
    ]);
  });

  it('a guest gets the login prompt and nothing is sent', async () => {
    const t = panel(candidates(3), () => json(200, {}), {}, false);
    fireEvent.click(await screen.findByRole('button', { name: ASK }));
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    expect(judges(t.calls)).toHaveLength(0);
    await waitFor(() => expect(events(t.calls, 'login_prompted')).toHaveLength(1));
    expect(events(t.calls, 'login_prompted')[0]!.props).toEqual({ trigger: 'ai_judge' }); // CI-C-014
  });

  it('sends the lookup url_hash with the candidates, so ai-service can cache the answer (CI-B-022 (1))', async () => {
    const cs = candidates(2);
    const hash = 'a'.repeat(64);
    const t = setup({
      signedIn: true,
      routes: {
        [LOOKUP]: () => json(200, lookup({ result_type: 'related', candidates: cs, url_hash: hash })),
        [JUDGE]: () => json(200, { result: 'ok', verdict: 'different', same_claim_id: null, reason: null }),
      },
    });
    render(<App deps={t.deps} />);
    await ask();
    expect(await within(box()).findByText('都不是同一说法')).toBeInTheDocument();
    expect(judges(t.calls)[0]!.body).toMatchObject({ url_hash: hash });
  });

  it('a 401 LOGIN_REQUIRED opens the login prompt; the button can be used again', async () => {
    panel(candidates(3), () => err(401, 'LOGIN_REQUIRED', '完整功能请登录'));
    const btn = await ask();
    expect(await screen.findByRole('link', { name: '去网站注册' })).toBeInTheDocument();
    await waitFor(() => expect(btn).toBeEnabled());
    expect(within(box()).queryByRole('alert')).toBeNull();
  });

  it('403 ACCOUNT_BANNED: the server message; the button can be used again; not counted as an AI answer', async () => {
    const t = panel(candidates(3), () => err(403, 'ACCOUNT_BANNED', '账号已被封禁，无法使用此功能'));
    const btn = await ask();
    expect(await within(box()).findByText('账号已被封禁，无法使用此功能')).toBeInTheDocument();
    expect(btn).toBeEnabled();
    expect(screen.queryByRole('button', { name: OFF })).toBeNull();
    await new Promise((r) => setTimeout(r, 20));
    expect(events(t.calls, 'ai_judge_requested')).toHaveLength(0);
  });

  it('a new lookup (「重新查询」) while the AI is asked drops the late answer', async () => {
    const cs = candidates(3);
    let answer!: (r: Response) => void;
    const t = panel(cs, () => new Promise<Response>((r) => (answer = r)));
    await ask();
    await waitFor(() => expect(judges(t.calls)).toHaveLength(1));
    fireEvent.click(screen.getByRole('button', { name: '重新查询' }));
    const fresh = await screen.findByRole('button', { name: ASK });
    await waitFor(() => expect(fresh).toBeEnabled());
    answer(json(200, { result: 'ok', verdict: 'same', same_claim_id: byRank(cs)[0]!.claim.id, reason: 'x' }));
    await new Promise((r) => setTimeout(r, 20));
    expect(screen.queryByText(/可能是第/)).toBeNull();
    expect(screen.getByRole('button', { name: ASK })).toBeEnabled();
  });

  it('signing out while the AI is asked: the answer is dropped and the box is back to its start', async () => {
    const cs = candidates(3);
    let answer!: (r: Response) => void;
    const t = panel(cs, () => new Promise<Response>((r) => (answer = r)), {
      [LOGOUT]: () => json(204, undefined),
    });
    await ask();
    await waitFor(() => expect(judges(t.calls)).toHaveLength(1));
    fireEvent.click(screen.getByRole('button', { name: /^退\s?出$/ }));
    await screen.findByText(/^访客 /);
    answer(json(200, { result: 'ok', verdict: 'same', same_claim_id: byRank(cs)[0]!.claim.id, reason: 'x' }));
    await waitFor(() => expect(screen.getByRole('button', { name: ASK })).toBeEnabled());
    await new Promise((r) => setTimeout(r, 20));
    expect(screen.queryByText(/可能是第/)).toBeNull();
    expect(events(t.calls, 'ai_judge_requested')).toHaveLength(0);
  });

  it('signing out after the answer: the hint goes with the user', async () => {
    const cs = candidates(3);
    panel(
      cs,
      () => json(200, { result: 'ok', verdict: 'same', same_claim_id: byRank(cs)[0]!.claim.id, reason: 'x' }),
      {
        [LOGOUT]: () => json(204, undefined),
      },
    );
    await ask();
    expect(await within(box()).findByText('可能是第 1 条')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /^退\s?出$/ }));
    await screen.findByText(/^访客 /);
    await waitFor(() => expect(screen.queryByText('可能是第 1 条')).toBeNull());
    expect(screen.getByRole('button', { name: ASK })).toBeEnabled();
  });
});

describe('FR-PL-6 E15', () => {
  const offAndManualStillWorks = async (t: ReturnType<typeof panel>, result: 'timeout' | 'unavailable') => {
    const off = await screen.findByRole('button', { name: OFF });
    expect(off).toBeDisabled();
    expect(screen.queryByRole('button', { name: ASK })).toBeNull();
    // manual confirmation is not affected
    const first = screen.getAllByRole('button', { name: '就是这条' })[0]!;
    expect(first).toBeEnabled();
    fireEvent.click(first);
    await waitFor(() => expect(sources(t.calls)).toHaveLength(1));
    expect(sources(t.calls)[0]!.body).toMatchObject({ via: 'manual' });
    await waitFor(() => expect(events(t.calls, 'ai_judge_requested')).toHaveLength(1));
    expect(events(t.calls, 'ai_judge_requested')[0]!.props).toEqual({ candidate_count: 3, result });
  };

  it('E15 result timeout: the button reads 「暂不可用」 and 「就是这条」 still binds', async () => {
    const t = panel(
      candidates(3),
      () => json(200, { result: 'timeout', same_claim_id: null, reason: null }),
      {
        [SOURCES]: bound,
      },
    );
    await ask();
    await offAndManualStillWorks(t, 'timeout');
  });

  it('E15 result unavailable (budget used up): 「暂不可用」', async () => {
    const t = panel(candidates(3), () => json(200, { result: 'unavailable' }), { [SOURCES]: bound });
    await ask();
    await offAndManualStillWorks(t, 'unavailable');
  });

  it('E15 503 AI_UNAVAILABLE: 「暂不可用」', async () => {
    const t = panel(candidates(3), () => err(503, 'AI_UNAVAILABLE', 'AI 暂时不可用'), { [SOURCES]: bound });
    await ask();
    await offAndManualStillWorks(t, 'unavailable');
  });

  it('E15 the network is down: 「暂不可用」', async () => {
    const t = panel(candidates(3), () => Promise.reject(new TypeError('Failed to fetch')), {
      [SOURCES]: bound,
    });
    await ask();
    await offAndManualStillWorks(t, 'unavailable');
  });

  it(`E15 no answer within ${JUDGE_TIMEOUT_MS / 1000} s: 「暂不可用」, counted as timeout`, async () => {
    const tick = fakeClock();
    const t = panel(candidates(3), () => new Promise<Response>(() => {}), { [SOURCES]: bound });
    await ask();
    await waitFor(() => expect(judges(t.calls)).toHaveLength(1));
    await tick(JUDGE_TIMEOUT_MS - 100);
    expect(screen.queryByRole('button', { name: OFF })).toBeNull();
    await tick(200);
    await offAndManualStillWorks(t, 'timeout');
  });

  it('E15 「重新查询」 offers the AI again', async () => {
    let n = 0;
    panel(candidates(3), () =>
      ++n === 1
        ? json(200, { result: 'unavailable' })
        : json(200, { result: 'ok', verdict: 'unsure', same_claim_id: null, reason: null }),
    );
    await ask();
    expect(await screen.findByRole('button', { name: OFF })).toBeDisabled();
    fireEvent.click(screen.getByRole('button', { name: '重新查询' }));
    await ask();
    expect(await within(box()).findByText('AI 无法确定，请自己判断')).toBeInTheDocument();
  });
});
