import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { rememberSession } from '../test/users';
import { BOUNTY_ID, bounty, bountyDetail } from '../test/bounties';
import { CLAIM_ID, claim, comment, detail, evidence, page } from '../test/claims';
import { apiError, json, mockFetch, tokenPair, USER, type Call, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);

const DETAIL = `GET /api/v1/claims/${CLAIM_ID}`;
const EVIDENCES = `GET /api/v1/claims/${CLAIM_ID}/evidences`;
const COMMENTS = `GET /api/v1/claims/${CLAIM_ID}/comments`;
const WALLET = 'GET /api/v1/wallet';
const PATH = `/claims/${CLAIM_ID}`;
const KEY = /^[0-9a-f-]{36}$/;

/** Evidence by someone else, so the signed-in test user may tip it. */
const OTHER = { id: '01HZ8K3M5Q7R9T1V3X5Z7B9U09', nickname: '营养师小李' };
const THEIRS = evidence(1, { author: OTHER, tips_total: 30 });
const MINE = evidence(2, { body: '我自己的证据' }); // author: USER
const TIP = `POST /api/v1/evidences/${THEIRS.id}/tips`;

const ALL = ['vote', 'comment', 'add_evidence', 'create_bounty'];

function wallet(available: number) {
  return { available, frozen: 0, updated_at: '2026-12-24T01:00:00Z' };
}

function claimPage(d: ReturnType<typeof detail>, extra: Record<string, Handler | Handler[]> = {}) {
  return {
    [DETAIL]: () => json(200, d),
    [EVIDENCES]: () => json(200, page([THEIRS, MINE], 1, false, 2)),
    [COMMENTS]: () => json(200, page([comment(1)], 1, false, 1)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    ...extra,
  };
}

function signedIn(handlers: Record<string, Handler | Handler[]>) {
  rememberSession();
  return mockFetch({ 'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)), ...handlers });
}

function loginPrompts(calls: Call[]) {
  return calls
    .filter((c) => c.path === '/api/v1/events')
    .flatMap((c) => (c.body as { events: Record<string, unknown>[] }).events)
    .filter((e) => e.event_name === 'login_prompted');
}

/** The tip box of the evidence item that holds `text`. */
async function tipBoxOf(text: string) {
  const item = (await screen.findByText(text)).closest('article')!;
  return within(item as HTMLElement).getByTestId('tip-box');
}

/** Signed in, the page loaded, the tip row of THEIRS opened. */
async function openTipRow() {
  await screen.findByTestId('user-entry');
  const box = await tipBoxOf('证据说明 1');
  fireEvent.click(within(box).getByRole('button', { name: /^打\s*赏$/ }));
  const row = await within(box).findByTestId('tip-row');
  return { box, row };
}

const confirmButton = (row: HTMLElement) => within(row).getByRole('button', { name: /^确认打赏/ });

function deferred<T>() {
  let resolve!: (v: T) => void;
  const promise = new Promise<T>((r) => (resolve = r));
  return { promise, resolve };
}

describe('FR-CL-6 tipping evidence on the claim page', { timeout: 20_000 }, () => {
  it('every evidence item says how many points it received; a guest who clicks 打赏 gets the login prompt', async () => {
    const m = mockFetch(claimPage(detail()));
    renderApp(PATH);
    const box = await tipBoxOf('证据说明 1');
    expect(box).toHaveTextContent('已收到打赏 30 积分');
    fireEvent.click(within(box).getByRole('button', { name: /^打\s*赏$/ }));
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    await waitFor(() => expect(loginPrompts(m.calls)).toHaveLength(1));
    // The telemetry schema has no `tip` trigger: `other` is the closest allowed value.
    expect(loginPrompts(m.calls)[0]).toMatchObject({ props: { trigger: 'other' } });
    expect(within(box).queryByTestId('tip-row')).toBeNull();
    expect(m.calls.filter((c) => c.path.includes('/tips') || c.path === '/api/v1/wallet')).toHaveLength(0);
  });

  it('the author sees no 打赏 on their own evidence (the server refuses it with 403)', async () => {
    signedIn(claimPage(detail({ allowed_actions: ALL })));
    renderApp(PATH);
    await screen.findByTestId('user-entry');
    const item = (await screen.findByText('我自己的证据')).closest('article')!;
    expect(within(item as HTMLElement).queryByRole('button', { name: /^打\s*赏$/ })).toBeNull();
    expect(item).toHaveTextContent('已收到打赏 0 积分');
    // Someone else's evidence has the button.
    expect(
      within(await tipBoxOf('证据说明 1')).getByRole('button', { name: /^打\s*赏$/ }),
    ).toBeInTheDocument();
  });

  it('a tip: 10, 20 or 50 (20 chosen), the available points, sent once with a key; the list and wallet are read again', async () => {
    const m = signedIn(
      claimPage(detail({ allowed_actions: ALL }), {
        [WALLET]: [() => json(200, wallet(520)), () => json(200, wallet(470))],
        [EVIDENCES]: [
          () => json(200, page([THEIRS, MINE], 1, false, 2)),
          () => json(200, page([{ ...THEIRS, tips_total: 80 }, MINE], 1, false, 2)),
        ],
        [TIP]: () => json(201, { tip_id: '01HZ8K3M5Q7R9T1V3X5Z7B9T01', amount: 50, available_after: 470 }),
      }),
    );
    renderApp(PATH);
    const { box, row } = await openTipRow();
    expect(row).toHaveTextContent(`打赏 ${OTHER.nickname}`);
    expect(
      within(row)
        .getAllByRole('button')
        .map((b) => b.textContent?.replace(/\s/g, '')),
    ).toEqual(['10', '20', '50', '确认打赏20积分']);
    expect(within(row).getByRole('button', { name: '20' })).toHaveAttribute('aria-pressed', 'true');
    expect(await within(row).findByText(/可用积分 520。/)).toHaveTextContent(
      '积分直接转给对方，不影响信誉分，打赏后不可撤回。',
    );
    fireEvent.click(within(row).getByRole('button', { name: '50' }));
    fireEvent.click(confirmButton(row));
    expect(await within(box).findByTestId('tip-note')).toHaveTextContent(
      `已打赏 50 积分给 ${OTHER.nickname}`,
    );
    expect(within(box).queryByTestId('tip-row')).toBeNull();
    await waitFor(() => expect(box).toHaveTextContent('已收到打赏 80 积分'));
    const sent = m.to('POST', `/api/v1/evidences/${THEIRS.id}/tips`);
    expect(sent.map((c) => c.body)).toEqual([{ amount: 50 }]);
    expect(sent[0]!.headers.get('Idempotency-Key')).toMatch(KEY);
    expect(sent[0]!.auth).toMatch(/^Bearer /);
    await waitFor(() => expect(m.to('GET', '/api/v1/wallet').length).toBeGreaterThanOrEqual(2));
  });

  it('E1 more than the available points: nothing is sent, and the row says how many are missing', async () => {
    const m = signedIn(
      claimPage(detail({ allowed_actions: ALL }), { [WALLET]: () => json(200, wallet(15)) }),
    );
    renderApp(PATH);
    const { box, row } = await openTipRow();
    await within(row).findByText(/可用积分 15。/);
    fireEvent.click(confirmButton(row)); // 20 by default
    expect(await within(box).findByTestId('tip-note')).toHaveTextContent('积分不足，还差 5 积分');
    fireEvent.click(within(row).getByRole('button', { name: '10' }));
    expect(within(box).queryByTestId('tip-note')).toBeNull();
    expect(m.to('POST', `/api/v1/evidences/${THEIRS.id}/tips`)).toHaveLength(0);
  });

  it('E1 INSUFFICIENT_BALANCE from the server (the balance changed meanwhile): its message, and the balance is read again', async () => {
    const m = signedIn(
      claimPage(detail({ allowed_actions: ALL }), {
        [WALLET]: [() => json(200, wallet(100)), () => json(200, wallet(5))],
        [TIP]: () => apiError(409, 'INSUFFICIENT_BALANCE', '积分不足'),
      }),
    );
    renderApp(PATH);
    const { box, row } = await openTipRow();
    await within(row).findByText(/可用积分 100。/);
    fireEvent.click(confirmButton(row));
    expect(await within(box).findByTestId('tip-note')).toHaveTextContent('积分不足');
    expect(await within(row).findByText(/可用积分 5。/)).toBeInTheDocument();
    expect(m.to('POST', `/api/v1/evidences/${THEIRS.id}/tips`)).toHaveLength(1);
  });

  it('ACCOUNT_FROZEN (CI-A-037 (7)): the server message in the tip note, the balance read again, the row stays open', async () => {
    const m = signedIn(
      claimPage(detail({ allowed_actions: ALL }), {
        [WALLET]: () => json(200, wallet(100)),
        [TIP]: () => apiError(403, 'ACCOUNT_FROZEN', '账户积分正在核对，暂时不能使用积分，请联系客服'),
      }),
    );
    renderApp(PATH);
    const { box, row } = await openTipRow();
    await within(row).findByText(/可用积分 100。/);
    const reads = m.to('GET', '/api/v1/wallet').length;
    fireEvent.click(confirmButton(row));
    expect(await within(box).findByTestId('tip-note')).toHaveTextContent(
      '账户积分正在核对，暂时不能使用积分，请联系客服',
    );
    await waitFor(() => expect(m.to('GET', '/api/v1/wallet').length).toBeGreaterThan(reads));
    expect(within(box).getByTestId('tip-row')).toBeInTheDocument();
  });

  it('a refusal (403) shows the server message; the row stays open', async () => {
    signedIn(
      claimPage(detail({ allowed_actions: ALL }), {
        [WALLET]: () => json(200, wallet(100)),
        [TIP]: () => apiError(403, 'FORBIDDEN', '不能打赏自己的证据'),
      }),
    );
    renderApp(PATH);
    const { box, row } = await openTipRow();
    await within(row).findByText(/可用积分 100。/);
    fireEvent.click(confirmButton(row));
    expect(await within(box).findByTestId('tip-note')).toHaveTextContent('不能打赏自己的证据');
    expect(within(box).getByTestId('tip-row')).toBeInTheDocument();
  });

  it('after a network error the amount is locked, so changing it and back cannot tip twice; the retry reuses the key', async () => {
    const m = signedIn(
      claimPage(detail({ allowed_actions: ALL }), {
        [WALLET]: () => json(200, wallet(500)),
        [TIP]: [
          () => Promise.reject(new TypeError('Failed to fetch')),
          () => json(201, { tip_id: '01HZ8K3M5Q7R9T1V3X5Z7B9T02', amount: 20, available_after: 480 }),
          () => json(201, { tip_id: '01HZ8K3M5Q7R9T1V3X5Z7B9T03', amount: 10, available_after: 470 }),
        ],
      }),
    );
    renderApp(PATH);
    const { box, row } = await openTipRow();
    await within(row).findByText(/可用积分 500。/);
    fireEvent.click(confirmButton(row));
    expect(await within(box).findByTestId('tip-note')).toHaveTextContent(
      '网络连接失败，请检查网络后重试。上次结果未知，请再次确认（不会重复打赏）',
    );
    // The review's case: 20 failed (perhaps committed); 10, then 20 again would have made a new key.
    expect(within(row).getByRole('button', { name: '10' })).toBeDisabled();
    expect(within(row).getByRole('button', { name: '50' })).toBeDisabled();
    fireEvent.click(within(row).getByRole('button', { name: '10' }));
    expect(confirmButton(row)).toHaveTextContent('确认打赏 20 积分');
    // Closing and opening the row keeps the lock.
    fireEvent.click(within(box).getByRole('button', { name: /^打\s*赏$/ }));
    fireEvent.click(within(box).getByRole('button', { name: /^打\s*赏$/ }));
    const again = await within(box).findByTestId('tip-row');
    expect(within(again).getByRole('button', { name: '10' })).toBeDisabled();
    fireEvent.click(confirmButton(again));
    expect(await within(box).findByTestId('tip-note')).toHaveTextContent('已打赏 20 积分');
    // A settled tip unlocks: the next one, 10, is a new intent with a new key.
    fireEvent.click(within(box).getByRole('button', { name: /^打\s*赏$/ }));
    const next = await within(box).findByTestId('tip-row');
    fireEvent.click(within(next).getByRole('button', { name: '10' }));
    fireEvent.click(confirmButton(next));
    expect(await within(box).findByTestId('tip-note')).toHaveTextContent('已打赏 10 积分');
    const sent = m.to('POST', `/api/v1/evidences/${THEIRS.id}/tips`);
    const keys = sent.map((c) => c.headers.get('Idempotency-Key'));
    expect(sent.map((c) => c.body)).toEqual([{ amount: 20 }, { amount: 20 }, { amount: 10 }]);
    expect(keys[1]).toBe(keys[0]);
    expect(keys[2]).not.toBe(keys[0]);
  });

  it('a 5xx locks the amount as a network error does; a 4xx unlocks it (the server refused, nothing moved)', async () => {
    const m = signedIn(
      claimPage(detail({ allowed_actions: ALL }), {
        [WALLET]: () => json(200, wallet(500)),
        [TIP]: [
          () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用，请稍后再试'),
          () => apiError(429, 'RATE_LIMITED', '请求过于频繁，请稍后再试'),
        ],
      }),
    );
    renderApp(PATH);
    const { box, row } = await openTipRow();
    await within(row).findByText(/可用积分 500。/);
    fireEvent.click(confirmButton(row));
    expect(await within(box).findByTestId('tip-note')).toHaveTextContent('上次结果未知');
    expect(within(row).getByRole('button', { name: '50' })).toBeDisabled();
    fireEvent.click(confirmButton(row));
    await waitFor(() => expect(within(box).getByTestId('tip-note')).toHaveTextContent('请求过于频繁'));
    expect(within(row).getByRole('button', { name: '50' })).not.toBeDisabled();
    const keys = m
      .to('POST', `/api/v1/evidences/${THEIRS.id}/tips`)
      .map((c) => c.headers.get('Idempotency-Key'));
    expect(keys).toHaveLength(2);
    expect(keys[1]).toBe(keys[0]);
  });

  it('a stale cached balance never blocks a tip: the local check waits for the fresh read', async () => {
    const read = deferred<Response>();
    const m = signedIn(
      claimPage(detail({ allowed_actions: ALL }), {
        [WALLET]: [() => json(200, wallet(5)), () => read.promise],
        [TIP]: () => json(201, { tip_id: '01HZ8K3M5Q7R9T1V3X5Z7B9T04', amount: 20, available_after: 480 }),
      }),
    );
    renderApp(PATH);
    // Open, see the old balance 5, close: the cache now holds 5.
    const { box, row } = await openTipRow();
    await within(row).findByText(/可用积分 5。/);
    fireEvent.click(within(box).getByRole('button', { name: /^打\s*赏$/ }));
    // Reopen: the fresh read (500) is still on its way; confirming now must not say 「积分不足」.
    fireEvent.click(within(box).getByRole('button', { name: /^打\s*赏$/ }));
    const again = await within(box).findByTestId('tip-row');
    fireEvent.click(confirmButton(again));
    expect(await within(box).findByTestId('tip-note')).toHaveTextContent('已打赏 20 积分');
    expect(m.to('POST', `/api/v1/evidences/${THEIRS.id}/tips`)).toHaveLength(1);
    read.resolve(json(200, wallet(480)));
  });

  it('E33 a double click is one request; the amounts are disabled until the answer', async () => {
    const hold = deferred<Response>();
    const m = signedIn(
      claimPage(detail({ allowed_actions: ALL }), {
        [WALLET]: () => json(200, wallet(500)),
        [TIP]: () => hold.promise,
      }),
    );
    renderApp(PATH);
    const { box, row } = await openTipRow();
    await within(row).findByText(/可用积分 500。/);
    const confirm = confirmButton(row);
    fireEvent.click(confirm);
    fireEvent.click(confirm);
    await waitFor(() => expect(within(row).getByRole('button', { name: '50' })).toBeDisabled());
    hold.resolve(json(201, { tip_id: '01HZ8K3M5Q7R9T1V3X5Z7B9T03', amount: 20, available_after: 480 }));
    expect(await within(box).findByTestId('tip-note')).toHaveTextContent('已打赏 20 积分');
    expect(m.to('POST', `/api/v1/evidences/${THEIRS.id}/tips`)).toHaveLength(1);
  });

  /** The tip calls, and every read after the page settled: a refusal must not read the claim, list or wallet again. */
  function readsAfter(m: ReturnType<typeof signedIn>, from: number) {
    return m.calls
      .slice(from)
      .filter((c) => c.method === 'GET')
      .map((c) => c.path);
  }

  it('CI-A-016 (4) a 409 CLAIM_FOLDED: the server message in the tip box, the row stays open, nothing is read again', async () => {
    const m = signedIn(
      claimPage(detail({ allowed_actions: ALL }), {
        [WALLET]: () => json(200, wallet(500)),
        [TIP]: [
          () => apiError(409, 'CLAIM_FOLDED', '该证据已折叠'),
          () => apiError(409, 'CLAIM_FOLDED', '该说法已折叠'),
        ],
      }),
    );
    renderApp(PATH);
    const { box, row } = await openTipRow();
    await within(row).findByText(/可用积分 500。/);
    const before = m.calls.length;
    fireEvent.click(confirmButton(row));
    expect(await within(box).findByTestId('tip-note')).toHaveTextContent('该证据已折叠');
    expect(within(box).getByTestId('tip-row')).toBeInTheDocument();
    expect(box).toHaveTextContent('已收到打赏 30 积分');
    // A refusal moved nothing: the amounts stay free and the next try is a new intent with a new key.
    expect(within(row).getByRole('button', { name: '50' })).not.toBeDisabled();
    fireEvent.click(confirmButton(row));
    await waitFor(() => expect(within(box).getByTestId('tip-note')).toHaveTextContent('该说法已折叠'));
    expect(within(box).getByTestId('tip-row')).toBeInTheDocument();
    const keys = m
      .to('POST', `/api/v1/evidences/${THEIRS.id}/tips`)
      .map((c) => c.headers.get('Idempotency-Key'));
    expect(keys).toHaveLength(2);
    expect(keys[0]).toMatch(KEY);
    expect(keys[1]).not.toBe(keys[0]);
    expect(readsAfter(m, before)).toEqual([]);
  });

  it('CI-A-016 (4) a 403 author_not_tippable: the server message, the row stays open, the button was not hidden', async () => {
    const m = signedIn(
      claimPage(detail({ allowed_actions: ALL }), {
        [WALLET]: () => json(200, wallet(500)),
        [TIP]: () =>
          apiError(403, 'FORBIDDEN', '该证据的作者不能接受打赏', {
            details: { reason: 'author_not_tippable' },
          }),
      }),
    );
    renderApp(PATH);
    const { box, row } = await openTipRow();
    await within(row).findByText(/可用积分 500。/);
    const before = m.calls.length;
    fireEvent.click(confirmButton(row));
    const note = await within(box).findByTestId('tip-note');
    expect(note).toHaveTextContent('该证据的作者不能接受打赏');
    expect(note).not.toHaveTextContent('没有权限');
    expect(within(box).getByTestId('tip-row')).toBeInTheDocument();
    expect(within(box).getByRole('button', { name: /^打\s*赏$/ })).toBeInTheDocument();
    // A 403 on a tip is not a ban of the caller: still signed in, nothing read again.
    expect(screen.getByTestId('user-entry')).toBeInTheDocument();
    expect(readsAfter(m, before)).toEqual([]);
  });

  it('CI-A-016 (4) a 403 author_not_tippable without a message says why, not 「没有权限」', async () => {
    signedIn(
      claimPage(detail({ allowed_actions: ALL }), {
        [WALLET]: () => json(200, wallet(500)),
        [TIP]: () => apiError(403, 'FORBIDDEN', '', { details: { reason: 'author_not_tippable' } }),
      }),
    );
    renderApp(PATH);
    const { box, row } = await openTipRow();
    await within(row).findByText(/可用积分 500。/);
    fireEvent.click(confirmButton(row));
    expect(await within(box).findByTestId('tip-note')).toHaveTextContent('该证据的作者不能接受打赏');
    expect(within(box).getByTestId('tip-row')).toBeInTheDocument();
  });

  it('a 403 FORBIDDEN with another reason shows the server message as is', async () => {
    signedIn(
      claimPage(detail({ allowed_actions: ALL }), {
        [WALLET]: () => json(200, wallet(500)),
        [TIP]: () => apiError(403, 'FORBIDDEN', '不能打赏自己的证据'),
      }),
    );
    renderApp(PATH);
    const { box, row } = await openTipRow();
    await within(row).findByText(/可用积分 500。/);
    fireEvent.click(confirmButton(row));
    expect(await within(box).findByTestId('tip-note')).toHaveTextContent('不能打赏自己的证据');
    expect(within(box).getByTestId('tip-row')).toBeInTheDocument();
  });

  it('a folded evidence item has no 打赏', async () => {
    signedIn(
      claimPage(detail({ allowed_actions: ALL }), {
        [EVIDENCES]: () => json(200, page([{ ...THEIRS, status: 'folded' }], 1, false, 1)),
      }),
    );
    renderApp(PATH);
    await screen.findByTestId('user-entry');
    expect(await screen.findByText('该证据已折叠')).toBeInTheDocument();
    expect(screen.queryByTestId('tip-box')).toBeNull();
  });
});

describe('FR-CL-3 claim page as in the prototype: title band and 悬赏核实 box', { timeout: 20_000 }, () => {
  it('the title band: domain, linked pages, creator; the title as the page heading; the verdict', async () => {
    mockFetch(
      claimPage(
        detail({
          claim: claim(1, {
            id: CLAIM_ID,
            title: '本市本周末全城停水 48 小时',
            domain: 'livelihood',
            verdict_state: 'provisional',
            verdict: 'supported',
          }),
          sources_count: 14,
        }),
      ),
    );
    renderApp(PATH);
    const band = await screen.findByTestId('claim-header');
    expect(within(band).getByRole('heading', { level: 1 })).toHaveTextContent('本市本周末全城停水 48 小时');
    expect(band).toHaveTextContent('民生 · 关联网页 14 个 · 发起人 发起人甲');
    expect(within(band).getByText('暂定：属实')).toBeInTheDocument();
  });

  it('a signed-in reader sees the first bounty: 悬赏核实 · reward, its question and its status, and a link', async () => {
    const b = bounty(2, { id: BOUNTY_ID, status: 'pending_acceptance' });
    const m = signedIn(
      claimPage(detail({ allowed_actions: ALL, bounty_ids: [BOUNTY_ID, bounty(3).id] }), {
        [`GET /api/v1/bounties/${BOUNTY_ID}`]: () => json(200, { ...bountyDetail(b), my_role: 'other' }),
      }),
    );
    renderApp(PATH);
    const card = await screen.findByTestId('bounty-card');
    expect(await within(card).findByTestId('bounty-card-title')).toHaveTextContent('悬赏核实 · 200 积分');
    expect(card).toHaveTextContent('找到原始研究并说明样本量');
    expect(card).toHaveTextContent('待验收');
    expect(card).toHaveTextContent('共 2 个悬赏');
    expect(within(card).getByRole('link', { name: '查看悬赏' })).toHaveAttribute(
      'href',
      `/bounties/${BOUNTY_ID}`,
    );
    expect(within(card).getByRole('button', { name: /发悬赏/ })).toBeInTheDocument();
    // Only the first bounty is read.
    expect(m.calls.filter((c) => c.path.startsWith('/api/v1/bounties/'))).toHaveLength(1);
  });

  it('a guest sees how many bounties there are, and nothing is requested for them (getBounty needs a token)', async () => {
    const m = mockFetch(claimPage(detail({ bounty_ids: [BOUNTY_ID] })));
    renderApp(PATH);
    const card = await screen.findByTestId('bounty-card');
    expect(card).toHaveTextContent('这条说法有 1 个悬赏');
    expect(within(card).getByRole('link', { name: '查看悬赏' })).toHaveAttribute(
      'href',
      `/bounties/${BOUNTY_ID}`,
    );
    await screen.findByText('证据说明 1');
    expect(m.calls.filter((c) => c.path.startsWith('/api/v1/bounties'))).toHaveLength(0);
  });

  it('no bounty yet: the box says so and offers 发悬赏; without create_bounty there is no box at all', async () => {
    signedIn(claimPage(detail({ allowed_actions: ALL, bounty_ids: [] })));
    const view = renderApp(PATH);
    await screen.findByTestId('user-entry');
    const card = await screen.findByTestId('bounty-card');
    expect(card).toHaveTextContent('还没有人悬赏核实这条说法');
    expect(within(card).getByRole('button', { name: /发悬赏/ })).toBeInTheDocument();
    view.unmount();

    resetAll();
    signedIn(claimPage(detail({ allowed_actions: ['vote'], bounty_ids: [] })));
    renderApp(PATH);
    await screen.findByTestId('user-entry');
    await screen.findByText('证据说明 1');
    expect(screen.queryByTestId('bounty-card')).toBeNull();
  });

  it('a bounty that cannot be read: the box still links to it', async () => {
    signedIn(
      claimPage(detail({ allowed_actions: ALL, bounty_ids: [BOUNTY_ID] }), {
        [`GET /api/v1/bounties/${BOUNTY_ID}`]: () => apiError(404, 'NOT_FOUND', '内容不存在'),
      }),
    );
    renderApp(PATH);
    await screen.findByTestId('user-entry');
    const card = await screen.findByTestId('bounty-card');
    expect(await within(card).findByText('这条说法有 1 个悬赏')).toBeInTheDocument();
    expect(within(card).getByRole('link', { name: '查看悬赏' })).toBeInTheDocument();
  });

  it('the author of a folded claim who liked it: no empty 你觉得它是真的吗？ section, the statistics and the like to withdraw', async () => {
    signedIn(
      claimPage(
        detail({
          claim: claim(1, { id: CLAIM_ID, status: 'folded' }),
          creator: { id: USER.id, nickname: USER.nickname },
          stats: { credible_count: 2, not_credible_count: 1, like_count: 1, participant_count: 3 },
          my_votes: { like: true, credibility: null },
          allowed_actions: [],
        }),
      ),
    );
    renderApp(PATH);
    await screen.findByTestId('user-entry');
    expect(await screen.findByTestId('vote-stats')).toBeInTheDocument();
    expect(
      within(screen.getByTestId('like-column')).getByRole('button', { name: /^喜\s*欢$/ }),
    ).toBeInTheDocument();
    expect(screen.queryByTestId('credibility-column')).toBeNull();
    expect(screen.queryByText('你觉得它是真的吗？')).toBeNull();
  });

  it('the creator has no vote hint (they cannot vote credibility)', async () => {
    signedIn(
      claimPage(
        detail({
          creator: { id: USER.id, nickname: USER.nickname },
          my_votes: { like: false, credibility: null },
          allowed_actions: ALL,
        }),
      ),
    );
    renderApp(PATH);
    await screen.findByTestId('user-entry');
    await screen.findByTestId('vote-panel');
    expect(screen.queryByTestId('vote-hint')).toBeNull();
  });
});
