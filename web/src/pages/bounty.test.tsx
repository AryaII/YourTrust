import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { REFRESH_TOKEN_KEY } from '../auth/session';
import { cardTitle } from '../lib/bountyLabels';
import { defaultMinReputation, fromBeijingInput, publishCost, toBeijingInput } from '../lib/points';
import { BOUNTY_ID, bounty, bountyDetail } from '../test/bounties';
import { CLAIM_ID, claim, detail, page } from '../test/claims';
import { apiError, json, mockFetch, tokenPair, type Call, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);

const LIST = 'GET /api/v1/bounties';
const CREATE = 'POST /api/v1/bounties';
const WALLET = 'GET /api/v1/wallet';
const CLAIM = `GET /api/v1/claims/${CLAIM_ID}`;
const KEY = /^[0-9a-f-]{36}$/;
const HOUR = 60 * 60 * 1000;

function events(calls: Call[], name: string) {
  return calls
    .filter((c) => c.path === '/api/v1/events')
    .flatMap((c) => (c.body as { events: Record<string, unknown>[] }).events)
    .filter((e) => e.event_name === name);
}

function signedIn(handlers: Record<string, Handler | Handler[]>) {
  localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
  return mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    ...handlers,
  });
}

describe('FR-BT-1 bounty hall', () => {
  it('?status= that is not a state (even a prototype name) falls back to 「待接单」', async () => {
    const m = mockFetch({ [LIST]: () => json(200, page([bounty(1)])) });
    renderApp('/bounties?status=toString&domain=constructor');
    await screen.findByTestId('bounty-card');
    const q = m.to('GET', '/api/v1/bounties')[0]!.query;
    expect(q.get('status')).toBe('open');
    expect(q.has('domain')).toBe(false);
  });

  it('a guest reads the hall without a token: 「待接单」 only by default, in the server order, 20 per page', async () => {
    const m = mockFetch({
      [LIST]: () => json(200, page([bounty(1), bounty(2, { mode: 'ai', min_reputation: 0 })])),
      'POST /api/v1/events': () => json(202, { accepted: 1 }),
    });
    renderApp('/bounties');
    const cards = await screen.findAllByTestId('bounty-card');
    // Shown exactly in the order the server sends (the server sorts newest first).
    expect(cards.map((c) => within(c).getByTestId('bounty-reward').textContent)).toEqual([
      '100 积分',
      '200 积分',
    ]);
    expect(cards[0]).toHaveTextContent('悬赏说法第 1 条');
    expect(cards[0]).toHaveTextContent('100 积分');
    expect(cards[0]).toHaveTextContent('待接单');
    expect(cards[0]).toHaveTextContent('健康');
    expect(cards[0]).toHaveTextContent('信誉门槛 20');
    expect(cards[0]).toHaveTextContent('发起人 悬赏人乙');
    expect(cards[0]).toHaveTextContent('截止 2026/12/25 16:00');
    expect(cards[1]).toHaveTextContent('UTrust AI 核实');
    const sent = m.to('GET', '/api/v1/bounties');
    expect(sent[0]!.auth).toBeNull();
    expect(sent[0]!.query.get('status')).toBe('open');
    expect(sent[0]!.query.get('page_size')).toBe('20');
  });

  it('a title over 40 characters ends with an ellipsis', async () => {
    const long = '很'.repeat(45);
    mockFetch({
      [LIST]: () => json(200, page([bounty(1, { claim: { id: CLAIM_ID, title: long, domain: 'health' } })])),
    });
    renderApp('/bounties');
    const card = await screen.findByTestId('bounty-card');
    expect(card).toHaveTextContent(`${'很'.repeat(40)}…`);
    expect(card).not.toHaveTextContent('很'.repeat(41));
    expect(cardTitle('短标题')).toBe('短标题');
  });

  it('filters by state (or all states) and domain, kept in the address', async () => {
    const m = mockFetch({ [LIST]: () => json(200, page([bounty(1)])) });
    renderApp('/bounties?status=all&domain=finance');
    await screen.findByTestId('bounty-card');
    const q = m.to('GET', '/api/v1/bounties')[0]!.query;
    expect(q.has('status')).toBe(false);
    expect(q.get('domain')).toBe('finance');
    m.calls.length = 0;
    renderApp('/bounties?status=completed');
    await waitFor(() => expect(m.to('GET', '/api/v1/bounties').length).toBeGreaterThan(0));
    expect(m.to('GET', '/api/v1/bounties')[0]!.query.get('status')).toBe('completed');
  });

  it('no bounty: 「暂无悬赏」 and the publish entry; a guest who clicks it gets the login prompt', async () => {
    const m = mockFetch({
      [LIST]: () => json(200, page([])),
      'POST /api/v1/events': () => json(202, { accepted: 1 }),
    });
    renderApp('/bounties');
    const empty = await screen.findByText('暂无悬赏');
    fireEvent.click(
      within(empty.closest('.ant-empty') as HTMLElement).getByRole('button', { name: '发布悬赏' }),
    );
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    await waitFor(() => expect(events(m.calls, 'login_prompted')).toHaveLength(1));
    expect(events(m.calls, 'login_prompted')[0]).toMatchObject({ props: { trigger: 'bounty' } });
  });

  it('E14 a guest opening a card gets the login prompt for the detail (trigger bounty_detail)', async () => {
    const m = mockFetch({
      [LIST]: () => json(200, page([bounty(1)])),
      'POST /api/v1/events': () => json(202, { accepted: 1 }),
    });
    renderApp('/bounties');
    fireEvent.click(await screen.findByTestId('bounty-card'));
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    await waitFor(() => expect(events(m.calls, 'login_prompted')).toHaveLength(1));
    expect(events(m.calls, 'login_prompted')[0]).toMatchObject({ props: { trigger: 'bounty_detail' } });
    expect(m.calls.filter((c) => c.path.startsWith('/api/v1/bounties/'))).toHaveLength(0);
  });
});

const CLAIM_DETAIL = detail({ allowed_actions: ['vote', 'comment', 'add_evidence', 'create_bounty'] });
const PUBLISH = `/bounties/new?claim_id=${CLAIM_ID}&from=claim_page`;

function publishPage(available: number, extra: Record<string, Handler | Handler[]> = {}) {
  return signedIn({
    [CLAIM]: () => json(200, CLAIM_DETAIL),
    [WALLET]: () => json(200, { available, frozen: 0, updated_at: '2026-12-22T09:00:00Z' }),
    ...extra,
  });
}

async function form() {
  await screen.findByTestId('user-entry');
  const f = await screen.findByTestId('publish-form');
  await screen.findByText(/^可用积分 \d+$/);
  return f;
}

function fill(
  f: HTMLElement,
  v: { criteria?: string; reward?: string; mode?: 'human' | 'ai'; deadline?: Date },
) {
  if (v.criteria !== undefined)
    fireEvent.change(within(f).getByPlaceholderText(/写清接单人要交付什么/), {
      target: { value: v.criteria },
    });
  if (v.mode) fireEvent.click(within(f).getByLabelText(v.mode === 'ai' ? 'UTrust AI 核实' : '真人核实'));
  if (v.reward !== undefined)
    fireEvent.change(within(f).getByLabelText('赏金'), { target: { value: v.reward } });
  if (v.deadline)
    fireEvent.change(within(f).getByLabelText('截止时间'), { target: { value: toBeijingInput(v.deadline) } });
}

const publish = (f: HTMLElement) => fireEvent.click(within(f).getByRole('button', { name: /^发\s*布$/ }));
const CRITERIA = '找到原始研究并说明样本量';

describe('FR-BT-1 publish a bounty', { timeout: 20_000 }, () => {
  it('without Wallet.bounty_fees: reward + 1 fee + floor(reward × 20 / 100) hold for human; no hold for UTrust AI', () => {
    expect(publishCost(200, 'human')).toEqual({ reward: 200, fee: 1, hold: 40, total: 241 });
    expect(publishCost(150, 'human')).toEqual({ reward: 150, fee: 1, hold: 30, total: 181 });
    expect(publishCost(14, 'human')).toEqual({ reward: 14, fee: 1, hold: 2, total: 17 });
    expect(publishCost(200, 'ai')).toEqual({ reward: 200, fee: 1, hold: 0, total: 201 });
    expect([99, 100, 999, 1000].map(defaultMinReputation)).toEqual([0, 20, 20, 40]);
  });

  it('the fee and the hold percent come from Wallet.bounty_fees (CI-C-004 (4)); floor stays', async () => {
    expect(publishCost(201, 'human', { publish_fee: 3, compensation_percent: 25 })).toEqual({
      reward: 201,
      fee: 3,
      hold: 50,
      total: 254,
    });
    expect(publishCost(201, 'ai', { publish_fee: 3, compensation_percent: 25 })).toEqual({
      reward: 201,
      fee: 3,
      hold: 0,
      total: 204,
    });
    publishPage(5000, {
      [WALLET]: () =>
        json(200, {
          available: 250,
          frozen: 0,
          updated_at: '2026-12-22T09:00:00Z',
          bounty_fees: { publish_fee: 3, compensation_percent: 25 },
        }),
    });
    renderApp(PUBLISH);
    const f = await form();
    fill(f, { reward: '201' });
    await waitFor(() =>
      expect(screen.getByTestId('publish-cost')).toHaveTextContent(
        '赏金 201 + 发布费 3 + 补偿金 50 = 254 积分',
      ),
    );
    expect(screen.getByTestId('publish-cost')).toHaveTextContent('赏金和补偿金（赏金的 25%）发布时冻结');
    expect(screen.getByTestId('balance-warning')).toHaveTextContent('需要 254 积分，可用 250 积分');
    fill(f, { mode: 'ai' });
    await waitFor(() =>
      expect(screen.getByTestId('publish-cost')).toHaveTextContent('赏金 201 + 发布费 3 = 204 积分'),
    );
    expect(screen.queryByTestId('balance-warning')).toBeNull();
  });

  it('the claim page entry opens the form for that claim and records bounty_form_opened', async () => {
    const m = publishPage(5000, { [`GET /api/v1/claims/${CLAIM_ID}/evidences`]: () => json(200, page([])) });
    renderApp(`/claims/${CLAIM_ID}`);
    fireEvent.click(await screen.findByTestId('bounty-entry'));
    await form();
    expect(screen.getByTestId('location')).toHaveTextContent(PUBLISH);
    expect(screen.getByText('喝咖啡会导致骨质疏松')).toBeInTheDocument();
    await waitFor(() => expect(events(m.calls, 'bounty_form_opened')).toHaveLength(1));
    expect(events(m.calls, 'bounty_form_opened')[0]).toMatchObject({ props: { entry: 'claim_page' } });
  });

  it('shows the cost against the available points while the form is filled in', async () => {
    publishPage(5000);
    renderApp(PUBLISH);
    const f = await form();
    fill(f, { reward: '200' });
    await waitFor(() =>
      expect(screen.getByTestId('publish-cost')).toHaveTextContent(
        '赏金 200 + 发布费 1 + 补偿金 40 = 241 积分',
      ),
    );
    expect(screen.getByTestId('available-points')).toHaveTextContent('可用积分 5000');
    fill(f, { mode: 'ai' });
    await waitFor(() =>
      expect(screen.getByTestId('publish-cost')).toHaveTextContent('赏金 200 + 发布费 1 = 201 积分'),
    );
  });

  it('publishes once with a key, the exact body, and opens the new bounty', async () => {
    const created = bounty(1, { id: BOUNTY_ID, reward: 200 });
    const m = publishPage(5000, { [CREATE]: () => json(201, bountyDetail(created)) });
    renderApp(PUBLISH);
    const f = await form();
    const before = Date.now();
    fill(f, { criteria: `  ${CRITERIA}  `, reward: '200' });
    const button = within(f).getByRole('button', { name: /^发\s*布$/ });
    fireEvent.click(button);
    fireEvent.click(button);
    await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent(`/bounties/${BOUNTY_ID}`));
    const sent = m.to('POST', '/api/v1/bounties');
    expect(sent).toHaveLength(1);
    const body = sent[0]!.body as Record<string, unknown>;
    expect(body).toMatchObject({
      claim_id: CLAIM_ID,
      reward: 200,
      acceptance_criteria: CRITERIA,
      mode: 'human',
    });
    expect(body).not.toHaveProperty('min_reputation');
    // Default deadline: 72 hours ahead (to the minute), sent as UTC.
    const ahead = Date.parse(body.deadline as string) - before;
    expect(ahead).toBeGreaterThan(71 * HOUR);
    expect(ahead).toBeLessThanOrEqual(72 * HOUR);
    expect(body.deadline).toMatch(/Z$/);
    expect(sent[0]!.headers.get('Idempotency-Key')).toMatch(KEY);
  });

  it('E1 a cost above the balance is a warning; the server decides (the balance can change before the request arrives)', async () => {
    const m = publishPage(240, {
      [CREATE]: () =>
        apiError(409, 'INSUFFICIENT_BALANCE', '积分不足', { details: { required: 241, available: 240 } }),
    });
    renderApp(PUBLISH);
    const f = await form();
    fill(f, { criteria: CRITERIA, reward: '200' });
    expect(await screen.findByTestId('balance-warning')).toHaveTextContent(
      '余额可能不足：需要 241 积分，可用 240 积分',
    );
    // UTrust AI has no hold: 201 fits in 240, so the warning goes.
    fill(f, { mode: 'ai' });
    await waitFor(() => expect(screen.queryByTestId('balance-warning')).toBeNull());
    fill(f, { mode: 'human' });
    await screen.findByTestId('balance-warning');
    publish(f);
    expect(await screen.findByTestId('publish-alert')).toHaveTextContent(
      '余额不足：需要 241 积分，可用 240 积分',
    );
    expect(m.to('POST', '/api/v1/bounties')).toHaveLength(1);
    expect(screen.getByTestId('location')).toHaveTextContent('/bounties/new');
  });

  it('the balance is read fresh on the publish page, and a failed read says so', async () => {
    const m = publishPage(5000, {
      [WALLET]: [
        () => json(200, { available: 10, frozen: 0, updated_at: '2026-12-22T09:00:00Z' }),
        () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用，请稍后再试'),
      ],
    });
    renderApp(PUBLISH);
    const f = await form();
    const reads = m.to('GET', '/api/v1/wallet').length;
    // Leave for the top-up page and come back, within the same query cache (a top-up in between).
    fireEvent.click(within(f).getByRole('link', { name: '充值' }));
    await screen.findByRole('button', { name: '确认支付' });
    fireEvent.click(screen.getByTestId('history-back'));
    await screen.findByTestId('publish-form');
    await waitFor(() => expect(m.to('GET', '/api/v1/wallet').length).toBeGreaterThan(reads));
    expect(await screen.findByText('服务暂时不可用，请稍后再试', {}, { timeout: 8000 })).toBeInTheDocument();
  });

  it('CI-C-004 no cost from default fees while the wallet (and its bounty_fees) could not be read', async () => {
    publishPage(5000, { [WALLET]: () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用，请稍后再试') });
    renderApp(PUBLISH);
    const f = await screen.findByTestId('publish-form');
    fill(f, { reward: '200' });
    expect(await screen.findByText('服务暂时不可用，请稍后再试', {}, { timeout: 8000 })).toBeInTheDocument();
    expect(screen.getByTestId('publish-cost')).toHaveTextContent('读取积分和费率后显示需要的积分');
    expect(screen.getByTestId('publish-cost')).not.toHaveTextContent('发布费');
  });

  it('E1 E48 the server refuses for balance (another publish took it): its numbers and a top-up link', async () => {
    const m = publishPage(5000, {
      [CREATE]: () =>
        apiError(409, 'INSUFFICIENT_BALANCE', '积分不足', { details: { required: 241, available: 100 } }),
    });
    renderApp(PUBLISH);
    const f = await form();
    fill(f, { criteria: CRITERIA, reward: '200' });
    publish(f);
    const alert = await screen.findByTestId('publish-alert');
    expect(alert).toHaveTextContent('余额不足：需要 241 积分，可用 100 积分');
    expect(within(alert).getByRole('link', { name: '去充值' })).toHaveAttribute('href', '/wallet/topup');
    // The balance is read again.
    await waitFor(() => expect(m.to('GET', '/api/v1/wallet').length).toBeGreaterThan(1));
  });

  it('E45 a reward out of range or not whole is refused as typed, nothing sent', async () => {
    const m = publishPage(50000);
    renderApp(PUBLISH);
    const f = await form();
    fill(f, { criteria: CRITERIA });
    const input = within(f).getByLabelText('赏金');
    for (const bad of ['9', '10000.5', '10001']) {
      fill(f, { reward: bad });
      fireEvent.blur(input);
      publish(f);
      expect(await within(f).findByText('赏金须为 10 到 10000 之间的整数积分')).toBeInTheDocument();
      expect(input).toHaveValue(bad);
    }
    expect(m.to('POST', '/api/v1/bounties')).toHaveLength(0);
  });

  it('E46 a deadline under 24 hours or over 30 days is refused, nothing sent', async () => {
    const m = publishPage(5000);
    renderApp(PUBLISH);
    const f = await form();
    fill(f, { criteria: CRITERIA, reward: '100', deadline: new Date(Date.now() + 2 * HOUR) });
    publish(f);
    expect(await within(f).findByText('截止时间须在发布后 24 小时到 30 天之间')).toBeInTheDocument();
    fill(f, { deadline: new Date(Date.now() + 31 * 24 * HOUR) });
    publish(f);
    await waitFor(() =>
      expect(within(f).getByText('截止时间须在发布后 24 小时到 30 天之间')).toBeInTheDocument(),
    );
    expect(m.to('POST', '/api/v1/bounties')).toHaveLength(0);
  });

  it('the deadline input reads and writes Beijing time (UTC+8, no daylight saving), never the machine zone', () => {
    expect(toBeijingInput(new Date('2026-12-27T12:00:00Z'))).toBe('2026-12-27T20:00');
    expect(toBeijingInput(new Date('2026-12-31T19:59:59.999Z'))).toBe('2027-01-01T03:59'); // to the minute
    expect(fromBeijingInput('2026-12-27T20:00')?.toISOString()).toBe('2026-12-27T12:00:00.000Z');
    expect(fromBeijingInput('2027-01-01T03:00')?.toISOString()).toBe('2026-12-31T19:00:00.000Z');
    expect(fromBeijingInput('2026-07-01T08:00')?.toISOString()).toBe('2026-07-01T00:00:00.000Z'); // summer: same offset
    for (const bad of [
      undefined,
      '',
      '2026-02-30T10:00',
      '2026-12-27T24:00',
      '2026-12-27T20:60',
      '2026-12-27 20:00',
    ])
      expect(fromBeijingInput(bad)).toBeNull();
  });

  it('a browser in another time zone still fills in and sends Beijing time; the field says so', async () => {
    const tz = process.env.TZ;
    process.env.TZ = 'America/New_York'; // Node re-reads TZ: local time is now UTC-5, not UTC+8
    try {
      expect(new Date('2026-12-27T12:00:00Z').getHours()).toBe(7);
      // Independent oracle: Intl in Asia/Shanghai gives the text a Beijing user expects to see and type.
      const shanghai = (d: Date) =>
        new Intl.DateTimeFormat('sv-SE', {
          timeZone: 'Asia/Shanghai',
          year: 'numeric',
          month: '2-digit',
          day: '2-digit',
          hour: '2-digit',
          minute: '2-digit',
          hour12: false,
        })
          .format(d)
          .replace(' ', 'T');
      const m = publishPage(5000, { [CREATE]: () => json(201, bountyDetail(bounty(1, { id: BOUNTY_ID }))) });
      renderApp(PUBLISH);
      const f = await form();
      expect(
        within(f).getByText('按北京时间填写；发布后 24 小时到 30 天之间；发布后不能修改'),
      ).toBeInTheDocument();
      // The default (72 hours ahead) is shown in Beijing time.
      const input = within(f).getByLabelText<HTMLInputElement>('截止时间');
      const shown = input.value;
      expect([
        shanghai(new Date(Date.now() + 72 * HOUR)),
        shanghai(new Date(Date.now() + 72 * HOUR - 60_000)),
      ]).toContain(shown);
      // A typed Beijing time is sent as that instant in UTC.
      const when = new Date(Math.floor((Date.now() + 48 * HOUR) / 60_000) * 60_000);
      fireEvent.change(input, { target: { value: shanghai(when) } });
      fill(f, { criteria: CRITERIA, reward: '100' });
      publish(f);
      await waitFor(() => expect(m.to('POST', '/api/v1/bounties')).toHaveLength(1));
      expect(m.to('POST', '/api/v1/bounties')[0]!.body).toMatchObject({ deadline: when.toISOString() });
    } finally {
      if (tz === undefined) delete process.env.TZ;
      else process.env.TZ = tz;
    }
  });

  it('acceptance criteria must have 10 to 500 characters', async () => {
    const m = publishPage(5000);
    renderApp(PUBLISH);
    const f = await form();
    fill(f, { criteria: ' 太短了 ', reward: '100' });
    publish(f);
    expect(await within(f).findByText('验收标准需要 10 到 500 个字')).toBeInTheDocument();
    expect(m.to('POST', '/api/v1/bounties')).toHaveLength(0);
  });

  it('E47 the 21st bounty of the day: the server message', async () => {
    publishPage(5000, {
      [CREATE]: () => apiError(429, 'DAILY_PUBLISH_LIMIT', '今日发布次数已达上限，请明天再发'),
    });
    renderApp(PUBLISH);
    const f = await form();
    fill(f, { criteria: CRITERIA, reward: '100' });
    publish(f);
    expect(await screen.findByTestId('publish-alert')).toHaveTextContent('今日发布次数已达上限，请明天再发');
  });

  it('a field error from the server goes next to its field', async () => {
    publishPage(5000, {
      [CREATE]: () =>
        apiError(400, 'VALIDATION_FAILED', '填写的内容不符合要求', {
          details: { fields: [{ field: 'deadline', message: '截止时间超出范围' }] },
        }),
    });
    renderApp(PUBLISH);
    const f = await form();
    fill(f, { criteria: CRITERIA, reward: '100' });
    publish(f);
    expect(await within(f).findByText('截止时间超出范围')).toBeInTheDocument();
    expect(screen.queryByTestId('publish-alert')).toBeNull();
  });

  it('a retry after a network error reuses the Idempotency-Key', async () => {
    const created = bounty(1, { id: BOUNTY_ID });
    const m = publishPage(5000, {
      [CREATE]: [
        () => Promise.reject(new TypeError('Failed to fetch')),
        () => json(201, bountyDetail(created)),
      ],
    });
    renderApp(PUBLISH);
    const f = await form();
    fill(f, { criteria: CRITERIA, reward: '100' });
    publish(f);
    expect(await screen.findByTestId('publish-alert')).toHaveTextContent('网络连接失败');
    publish(f);
    await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent(`/bounties/${BOUNTY_ID}`));
    const keys = m.to('POST', '/api/v1/bounties').map((c) => c.headers.get('Idempotency-Key'));
    expect(keys).toHaveLength(2);
    expect(keys[1]).toBe(keys[0]);
  });

  it('E34 a folded claim cannot get a bounty; a 409 CLAIM_FOLDED from the server is shown', async () => {
    publishPage(5000, {
      [CLAIM]: () => json(200, detail({ claim: claim(1, { id: CLAIM_ID, status: 'folded' }) })),
    });
    renderApp(PUBLISH);
    expect(await screen.findByTestId('claim-folded')).toHaveTextContent('该说法已折叠，不能发悬赏');
    resetAll();
    publishPage(5000, { [CREATE]: () => apiError(409, 'CLAIM_FOLDED', '该说法已折叠') });
    renderApp(PUBLISH);
    const f = await form();
    fill(f, { criteria: CRITERIA, reward: '100' });
    publish(f);
    expect(await screen.findByTestId('publish-alert')).toHaveTextContent('该说法已折叠');
  });

  it('without a claim: search, pick one, and the form opens for it', async () => {
    publishPage(5000, { 'GET /api/v1/claims': () => json(200, page([claim(1, { id: CLAIM_ID })])) });
    renderApp('/bounties/new');
    await screen.findByTestId('user-entry');
    const picker = await screen.findByTestId('claim-picker');
    fireEvent.change(within(picker).getByPlaceholderText('搜索要悬赏核实的说法'), {
      target: { value: '咖啡' },
    });
    fireEvent.click(within(picker).getByRole('button', { name: /搜\s*索/ }));
    fireEvent.click(await within(picker).findByRole('button', { name: /选\s*择/ }));
    await form();
    expect(screen.getByTestId('location')).toHaveTextContent(`/bounties/new?claim_id=${CLAIM_ID}`);
  });

  it('E14 a guest clicking 发悬赏 on the claim page gets the login prompt (trigger bounty)', async () => {
    const m = mockFetch({
      [CLAIM]: () => json(200, detail()),
      'POST /api/v1/events': () => json(202, { accepted: 1 }),
    });
    renderApp(`/claims/${CLAIM_ID}`);
    fireEvent.click(await screen.findByTestId('bounty-entry'));
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    await waitFor(() => expect(events(m.calls, 'login_prompted')).toHaveLength(1));
    expect(events(m.calls, 'login_prompted')[0]).toMatchObject({ props: { trigger: 'bounty' } });
  });

  it('no 发悬赏 for a signed-in user when the server does not allow it', async () => {
    publishPage(5000, { [CLAIM]: () => json(200, detail({ allowed_actions: ['vote'] })) });
    renderApp(`/claims/${CLAIM_ID}`);
    await screen.findByTestId('user-entry');
    await screen.findByTestId('vote-columns');
    expect(screen.queryByTestId('bounty-entry')).toBeNull();
  });
});
