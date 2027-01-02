import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { rememberSession } from '../test/users';
import { topupAmountError } from '../lib/points';
import { TOPUP_POLL_MS } from './TopupPage';
import { ORDER_ID, ledgerEntry, topupOrder } from '../test/bounties';
import { page } from '../test/claims';
import { apiError, json, mockFetch, tokenPair, type Call, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);
afterEach(() => vi.useRealTimers());

/**
 * The top-up page polls every TOPUP_POLL_MS. Tests of the polling drive the clock instead of sleeping:
 * timers still run with real time (shouldAdvanceTime), and `tick` jumps ahead at once.
 */
function pollClock() {
  vi.useFakeTimers({
    shouldAdvanceTime: true,
    toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'],
  });
  return (ms: number) => vi.advanceTimersByTimeAsync(ms);
}

const WALLET = 'GET /api/v1/wallet';
const LEDGER = 'GET /api/v1/wallet/ledger';
const TOPUP = 'POST /api/v1/topup';
const ORDER = `GET /api/v1/topup/${ORDER_ID}`;
const KEY = /^[0-9a-f-]{36}$/;

function signedIn(handlers: Record<string, Handler | Handler[]>) {
  rememberSession();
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

const BALANCE = { available: 1234, frozen: 241, updated_at: '2026-12-22T09:00:00Z' };

describe('FR-AC-3 wallet', () => {
  it('frozen_by_reconcile (CI-A-037 (7)): a notice with the contract message; none when false or absent', async () => {
    signedIn({
      [WALLET]: [() => json(200, { ...BALANCE, frozen_by_reconcile: true })],
      [LEDGER]: () => json(200, page([])),
    });
    renderApp('/wallet');
    const notice = await screen.findByTestId('account-frozen');
    expect(notice).toHaveTextContent('账户积分正在核对，暂时不能使用积分，请联系客服');
    expect(notice).toHaveTextContent('收到的积分照常入账');
    expect(screen.getByTestId('available')).toHaveTextContent('1234');
  });

  it.each([false, undefined])('no frozen notice when frozen_by_reconcile is %s', async (flag) => {
    signedIn({
      [WALLET]: () => json(200, { ...BALANCE, ...(flag === undefined ? {} : { frozen_by_reconcile: flag }) }),
      [LEDGER]: () => json(200, page([])),
    });
    renderApp('/wallet');
    await screen.findByTestId('available');
    expect(screen.queryByTestId('account-frozen')).toBeNull();
  });

  it('shows available and frozen points as whole numbers, and the ledger with signs', async () => {
    const m = signedIn({
      [WALLET]: () => json(200, BALANCE),
      [LEDGER]: () =>
        json(
          200,
          page([
            ledgerEntry(1, {
              description: '发布悬赏：冻结赏金',
              account_kind: 'frozen',
              direction: 'credit',
              amount: 200,
            }),
            ledgerEntry(2, { description: '发布悬赏：扣发布费', direction: 'debit', amount: 1 }),
            ledgerEntry(3, { description: '<b>充值</b>', amount: 1000 }),
          ]),
        ),
    });
    renderApp('/wallet');
    expect(await screen.findByTestId('available')).toHaveTextContent('1234');
    expect(screen.getByTestId('frozen')).toHaveTextContent('241');
    const rows = await screen.findAllByTestId('ledger-entry');
    expect(rows.map((r) => within(r).getByTestId('ledger-amount').textContent)).toEqual([
      '+200',
      '−1',
      '+1000',
    ]);
    expect(within(rows[0]!).getByText('冻结')).toBeInTheDocument();
    expect(within(rows[1]!).getByText('可用')).toBeInTheDocument();
    // Server text is plain text.
    expect(screen.getByText('<b>充值</b>')).toBeInTheDocument();
    expect(document.body.textContent).not.toMatch(/\d\.\d/);
    expect(m.to('GET', '/api/v1/wallet')[0]!.auth).toBe('Bearer access-2');
  });

  it('loads more ledger entries page by page', async () => {
    const m = signedIn({
      [WALLET]: () => json(200, BALANCE),
      [LEDGER]: (c) => {
        const p = Number(c.query.get('page'));
        return json(200, page([ledgerEntry(p)], p, p < 2));
      },
    });
    renderApp('/wallet');
    expect(await screen.findByText('充值 1')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /加载更多/ }));
    expect(await screen.findByText('充值 2')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /加载更多/ })).toBeNull();
    expect(m.to('GET', '/api/v1/wallet/ledger').map((c) => c.query.get('page'))).toEqual(['1', '2']);
  });

  it('CI-C-020 a failed 加载更多 keeps the entries with the bar above them; 重试 asks for page 2 only', async () => {
    let up = false;
    const m = signedIn({
      [WALLET]: () => json(200, BALANCE),
      [LEDGER]: (c) => {
        const p = Number(c.query.get('page'));
        if (p === 2 && !up) return apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用');
        return json(200, page([ledgerEntry(p)], p, p < 2));
      },
    });
    renderApp('/wallet');
    const first = await screen.findByText('充值 1');
    fireEvent.click(screen.getByRole('button', { name: /加载更多/ }));
    const bar = await within(screen.getByTestId('ledger')).findByTestId(
      'refetch-error',
      {},
      { timeout: 4000 },
    );
    expect(bar).toHaveTextContent('服务暂时不可用');
    expect(bar.compareDocumentPosition(first) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    up = true;
    fireEvent.click(within(bar).getByRole('button', { name: /重\s*试/ }));
    expect(await screen.findByText('充值 2')).toBeInTheDocument();
    expect(screen.queryByTestId('refetch-error')).toBeNull();
    expect(m.to('GET', '/api/v1/wallet/ledger').filter((c) => c.query.get('page') === '1')).toHaveLength(1);
  });

  it('E14 a guest gets the login prompt and no wallet request is sent', async () => {
    const m = mockFetch({ 'POST /api/v1/events': () => json(202, { accepted: 1 }) });
    renderApp('/wallet');
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    await waitFor(() => expect(loginPrompts(m.calls)).toHaveLength(1));
    expect(m.calls.filter((c) => c.path.startsWith('/api/v1/wallet'))).toHaveLength(0);
  });
});

const confirm = () => fireEvent.click(screen.getByRole('button', { name: '确认支付' }));

/** The page is loaded lazily after the session is restored: wait for its button. */
async function topupPage() {
  await screen.findByTestId('user-entry');
  return screen.findByRole('button', { name: '确认支付' });
}

describe('FR-AC-3 top-up', { timeout: 20_000 }, () => {
  it('default 100 CNY = 1000 points; confirm creates the order once, with a key, and follows it', async () => {
    const m = signedIn({
      [TOPUP]: () => json(201, topupOrder()),
      [ORDER]: () => json(200, topupOrder()),
    });
    renderApp('/wallet/topup');
    const button = await topupPage();
    expect(screen.getByTestId('topup-points')).toHaveTextContent('100 元 = 1000 积分');
    fireEvent.click(button);
    fireEvent.click(button);
    expect(await screen.findByTestId('topup-pending')).toBeInTheDocument();
    const sent = m.to('POST', '/api/v1/topup');
    expect(sent).toHaveLength(1);
    expect(sent[0]!.body).toEqual({ amount_cny: 100 });
    expect(sent[0]!.headers.get('Idempotency-Key')).toMatch(KEY);
    expect(screen.getByTestId('location')).toHaveTextContent(`/wallet/topup?order=${ORDER_ID}`);
    // A relative pay_url (the mock gateway, CI-038) is a link on this site, opened in a new tab.
    const pay = screen.getByRole('link', { name: '去支付' });
    expect(pay).toHaveAttribute('href', `${window.location.origin}/mock-gateway/topup/${ORDER_ID}`);
    expect(pay).toHaveAttribute('target', '_blank');
    // The website never calls the signed gateway callback itself.
    expect(m.calls.filter((c) => c.path.endsWith('/callback'))).toHaveLength(0);
  });

  it('a quick tier or another whole amount; points are amount × 10', async () => {
    signedIn({});
    renderApp('/wallet/topup');
    await topupPage();
    fireEvent.click(screen.getByText('500 元'));
    expect(screen.getByTestId('topup-points')).toHaveTextContent('500 元 = 5000 积分');
    fireEvent.click(screen.getByText('其他金额'));
    fireEvent.change(screen.getByLabelText('充值金额（元）'), { target: { value: '5000' } });
    await waitFor(() => expect(screen.getByTestId('topup-points')).toHaveTextContent('5000 元 = 50000 积分'));
  });

  it('E42 an amount out of range is refused and nothing is sent', async () => {
    const m = signedIn({});
    renderApp('/wallet/topup');
    await topupPage();
    fireEvent.click(screen.getByText('其他金额'));
    expect(screen.getByTestId('amount-error')).toHaveTextContent('充值金额须为 10 到 5000 元之间的整数');
    expect(screen.getByRole('button', { name: '确认支付' })).toBeDisabled();
    const input = screen.getByLabelText('充值金额（元）');
    // The typed value is kept as typed (never silently changed to 10 or 11) and refused.
    for (const bad of ['9', '10.5', '5001']) {
      fireEvent.change(input, { target: { value: bad } });
      fireEvent.blur(input);
      await waitFor(() => expect(input).toHaveValue(bad));
      expect(screen.getByTestId('amount-error')).toHaveTextContent('充值金额须为 10 到 5000 元之间的整数');
      confirm();
      expect(screen.getByRole('button', { name: '确认支付' })).toBeDisabled();
    }
    expect(m.to('POST', '/api/v1/topup')).toHaveLength(0);
  });

  it('E42 the amount rule: whole CNY from 10 to 5000', () => {
    expect(topupAmountError(10)).toBeNull();
    expect(topupAmountError(5000)).toBeNull();
    for (const bad of [9, 5001, 10.5, 0, -10, null, undefined, Number.NaN])
      expect(topupAmountError(bad)).toBe('充值金额须为 10 到 5000 元之间的整数');
  });

  it('E43 paid: 「已到账」 once, and the cached wallet is read again', async () => {
    const m = signedIn({
      [TOPUP]: () => json(201, topupOrder()),
      [ORDER]: [() => json(200, topupOrder()), () => json(200, topupOrder({ status: 'paid' }))],
      [WALLET]: [() => json(200, BALANCE), () => json(200, { ...BALANCE, available: 2234 })],
      [LEDGER]: () => json(200, page([])),
    });
    const tick = pollClock();
    // The wallet is in the cache (and fresh) before the top-up.
    renderApp('/wallet');
    expect(await screen.findByTestId('available')).toHaveTextContent('1234');
    fireEvent.click(screen.getByRole('button', { name: /充\s*值/ }));
    fireEvent.click(await screen.findByRole('button', { name: '确认支付' }));
    expect(await screen.findByTestId('topup-pending')).toBeInTheDocument();
    // Read again while pending, every TOPUP_POLL_MS.
    await tick(TOPUP_POLL_MS);
    expect(await screen.findByTestId('topup-paid')).toHaveTextContent('已到账 1000 积分');
    const reads = m.to('GET', `/api/v1/topup/${ORDER_ID}`).length;
    await tick(TOPUP_POLL_MS + 500);
    // Polling stops once the order is paid.
    expect(m.to('GET', `/api/v1/topup/${ORDER_ID}`)).toHaveLength(reads);
    fireEvent.click(screen.getByRole('button', { name: '去钱包' }));
    // Without the invalidation the cached 1234 (younger than 30 s) would be shown and not read again.
    await waitFor(() => expect(screen.getByTestId('available')).toHaveTextContent('2234'));
    expect(m.to('GET', '/api/v1/wallet')).toHaveLength(2);
  });

  it('CI-C-020 a failed poll keeps the order with the bar above it, stops the polling, and 重试 resumes it', async () => {
    const fail = () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用');
    const m = signedIn({
      [ORDER]: [() => json(200, topupOrder()), fail, fail, () => json(200, topupOrder({ status: 'paid' }))],
    });
    const tick = pollClock();
    renderApp(`/wallet/topup?order=${ORDER_ID}`);
    const pending = await screen.findByTestId('topup-pending');
    await tick(TOPUP_POLL_MS);
    // the 5xx is retried once (App.tsx) before the page sees it
    await tick(2000);
    const bar = await within(pending).findByTestId('refetch-error');
    expect(bar).toHaveTextContent('服务暂时不可用');
    expect(within(pending).getByRole('link', { name: /去支付/ })).toBeInTheDocument();
    const reads = m.to('GET', `/api/v1/topup/${ORDER_ID}`).length;
    await tick(TOPUP_POLL_MS + 500);
    expect(m.to('GET', `/api/v1/topup/${ORDER_ID}`)).toHaveLength(reads);
    fireEvent.click(within(bar).getByRole('button', { name: /重\s*试/ }));
    expect(await screen.findByTestId('topup-paid')).toBeInTheDocument();
  });

  it('CI-C-020 a poll answering 404 replaces the order: no pay link, 重新下单', async () => {
    signedIn({
      [ORDER]: [() => json(200, topupOrder()), () => apiError(404, 'NOT_FOUND', '内容不存在')],
    });
    const tick = pollClock();
    renderApp(`/wallet/topup?order=${ORDER_ID}`);
    expect(await screen.findByTestId('topup-pending')).toBeInTheDocument();
    await tick(TOPUP_POLL_MS);
    expect(await screen.findByTestId('topup-missing')).toHaveTextContent('内容不存在');
    expect(screen.queryByTestId('topup-pending')).toBeNull();
    expect(screen.queryByRole('link', { name: /去支付/ })).toBeNull();
    expect(screen.getByRole('button', { name: '重新下单' })).toBeInTheDocument();
  });

  it('E44 an order not paid in time is closed: nothing credited, a new order can be made', async () => {
    const m = signedIn({ [ORDER]: () => json(200, topupOrder({ status: 'closed' })) });
    const tick = pollClock();
    renderApp(`/wallet/topup?order=${ORDER_ID}`);
    const closed = await screen.findByTestId('topup-closed');
    expect(closed).toHaveTextContent('订单已关闭');
    expect(closed).toHaveTextContent('没有入账');
    const reads = m.to('GET', `/api/v1/topup/${ORDER_ID}`).length;
    await tick(TOPUP_POLL_MS + 500);
    // A closed order is not read again.
    expect(m.to('GET', `/api/v1/topup/${ORDER_ID}`)).toHaveLength(reads);
    fireEvent.click(screen.getByRole('button', { name: /重新下单/ }));
    expect(await screen.findByRole('button', { name: '确认支付' })).toBeInTheDocument();
    expect(screen.getByTestId('location')).toHaveTextContent(/^\/wallet\/topup$/);
  });

  it('a retry after a network error reuses the Idempotency-Key, so one order is made', async () => {
    const m = signedIn({
      [TOPUP]: [() => Promise.reject(new TypeError('Failed to fetch')), () => json(201, topupOrder())],
      [ORDER]: () => json(200, topupOrder()),
    });
    renderApp('/wallet/topup');
    await topupPage();
    confirm();
    expect(await screen.findByTestId('topup-error')).toHaveTextContent('网络连接失败');
    confirm();
    expect(await screen.findByTestId('topup-pending')).toBeInTheDocument();
    const keys = m.to('POST', '/api/v1/topup').map((c) => c.headers.get('Idempotency-Key'));
    expect(keys).toHaveLength(2);
    expect(keys[1]).toBe(keys[0]);
  });

  it('a refused order shows the server message', async () => {
    signedIn({ [TOPUP]: () => apiError(403, 'ACCOUNT_BANNED', '账号已被封禁') });
    renderApp('/wallet/topup');
    await topupPage();
    confirm();
    expect(await screen.findByTestId('topup-error')).toHaveTextContent('账号已被封禁');
  });

  it('a pay_url that is not http(s) is never a link', async () => {
    signedIn({ [ORDER]: () => json(200, topupOrder({ pay_url: 'javascript:alert(1)' })) });
    renderApp(`/wallet/topup?order=${ORDER_ID}`);
    expect(await screen.findByText('支付页面地址无效，请重新下单')).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: '去支付' })).toBeNull();
  });
});
