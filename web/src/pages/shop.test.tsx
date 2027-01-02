import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import type { components } from '../api/schema';
import { rememberSession } from '../test/users';
import { SHOP_RULE_TEXT, SHOP_UNKNOWN, UNLIMITED_TEXT, orderLine } from '../lib/shop';
import { apiError, json, mockFetch, tokenPair, USER, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);

type ShopItem = components['schemas']['ShopItem'];
type ShopOrder = components['schemas']['ShopOrder'];

const ITEMS = 'GET /api/v1/shop';
const ORDERS = 'GET /api/v1/shop/orders';
const ORDER = 'POST /api/v1/shop/orders';
const WALLET = 'GET /api/v1/wallet';
const KEY = /^[0-9a-f-]{36}$/;

function item(n: number, over: Partial<ShopItem> = {}): ShopItem {
  return {
    id: `01HZ8K3M5Q7R9T1V3X5Z7B9S${String(n).padStart(2, '0')}`,
    name: `商品 ${n}`,
    description: `商品 ${n} 的说明`,
    price: 50 * n,
    ...over,
  };
}
const SHOP = [
  item(1, { name: 'AI 分析次数 +10', description: '今日 AI 分析额度增加 10 次，当天有效', price: 50 }),
  item(2, { name: '悬赏置顶 24 小时', description: '你发布的悬赏在悬赏广场置顶 24 小时', price: 40 }),
];

function order(n: number, over: Partial<ShopOrder> = {}): ShopOrder {
  return {
    id: `01HZ8K3M5Q7R9T1V3X5Z7B9R${String(n).padStart(2, '0')}`,
    item_id: SHOP[0]!.id,
    item_name: 'AI 分析次数 +10',
    price: 50,
    created_at: '2026-12-13T02:00:00Z',
    ...over,
  };
}

const page = <T,>(items: T[], n = 1, has_more = false) => ({
  items,
  page: n,
  page_size: 20,
  total: null,
  has_more,
});
const wallet = (available: number) => ({ available, frozen: 0, updated_at: '2026-12-22T09:00:00Z' });

function signedIn(handlers: Record<string, Handler | Handler[]> = {}) {
  rememberSession();
  return mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    [WALLET]: () => json(200, wallet(520)),
    [ITEMS]: () => json(200, SHOP),
    [ORDERS]: () => json(200, page([])),
    ...handlers,
  });
}

/** A response that the test releases by hand. */
function deferred() {
  let release!: (r: Response) => void;
  const promise = new Promise<Response>((r) => (release = r));
  return { promise, release };
}

const buyButton = (name: string) => screen.findByRole('button', { name: `兑换「${name}」` });
const note = () => screen.getByTestId('shop-note');

describe('FR-AC-4', () => {
  it('/shop shows the balance, the rule line, every item with its price and 不限量, and an empty 兑换记录', async () => {
    const api = signedIn();
    renderApp('/shop');
    expect(await screen.findByTestId('shop-available')).toHaveTextContent('520');
    expect(screen.getByTestId('shop-account')).toHaveTextContent(SHOP_RULE_TEXT);
    const cards = await screen.findAllByTestId('shop-item');
    expect(cards).toHaveLength(2);
    expect(cards[0]).toHaveTextContent('AI 分析次数 +10');
    expect(cards[0]).toHaveTextContent('今日 AI 分析额度增加 10 次，当天有效');
    expect(cards[0]).toHaveTextContent(UNLIMITED_TEXT);
    expect(within(cards[0]!).getByTestId('shop-price')).toHaveTextContent('50 积分');
    expect(within(cards[1]!).getByTestId('shop-price')).toHaveTextContent('40 积分');
    expect(await screen.findByTestId('shop-orders-empty')).toHaveTextContent('还没有兑换过商品。');
    expect(api.to('GET', '/api/v1/shop/orders')[0]!.query.get('page')).toBe('1');
    expect(api.to('GET', '/api/v1/shop/orders')[0]!.query.get('page_size')).toBe('20');
  });

  it('兑换记录 lists the orders, newest first as sent, with the name, the time and the price', async () => {
    signedIn({
      [ORDERS]: () => json(200, page([order(2, { created_at: '2026-12-14T02:00:00Z' }), order(1)])),
    });
    renderApp('/shop');
    const rows = await screen.findAllByTestId('shop-order');
    expect(rows.map((r) => r.textContent)).toEqual([
      '2026/12/14 10:00\u3000兑换「AI 分析次数 +10」\u3000\u221250',
      '2026/12/13 10:00\u3000兑换「AI 分析次数 +10」\u3000\u221250',
    ]);
  });

  it('a row without item_name (older server) takes the name from the items, else 商品', () => {
    const bare: ShopOrder = { ...order(1) };
    delete bare.item_name;
    expect(orderLine({ ...bare, item_id: SHOP[1]!.id, price: 40 }, SHOP)).toContain(
      '兑换「悬赏置顶 24 小时」',
    );
    expect(orderLine({ ...bare, item_id: '01HZ8K3M5Q7R9T1V3X5Z7B9S99' }, SHOP)).toContain('兑换「商品」');
    expect(orderLine(bare, undefined)).toContain('兑换「商品」');
  });

  it('兑换 sends the item with an Idempotency-Key, says what it cost, and reads the balance and the list again', async () => {
    const api = signedIn({
      [ORDER]: () => json(201, order(3)),
      [WALLET]: [() => json(200, wallet(520)), () => json(200, wallet(470))],
      [ORDERS]: [() => json(200, page([])), () => json(200, page([order(3)]))],
    });
    renderApp('/shop');
    fireEvent.click(await buyButton('AI 分析次数 +10'));
    await waitFor(() => expect(note()).toHaveTextContent('已兑换「AI 分析次数 +10」，扣除 50 积分'));
    const sent = api.to('POST', '/api/v1/shop/orders');
    expect(sent).toHaveLength(1);
    expect(sent[0]!.body).toEqual({ item_id: SHOP[0]!.id });
    expect(sent[0]!.headers.get('Idempotency-Key')).toMatch(KEY);
    await waitFor(() => expect(screen.getByTestId('shop-available')).toHaveTextContent('470'));
    expect(await screen.findAllByTestId('shop-order')).toHaveLength(1);
    expect(api.to('GET', '/api/v1/wallet').length).toBeGreaterThanOrEqual(2);
    expect(api.to('GET', '/api/v1/shop/orders').length).toBeGreaterThanOrEqual(2);
  });

  it('a double click makes one order: one request while the first is in flight, every 兑换 disabled', async () => {
    const d = deferred();
    const api = signedIn({ [ORDER]: () => d.promise });
    renderApp('/shop');
    const first = await buyButton('AI 分析次数 +10');
    fireEvent.click(first);
    fireEvent.click(first);
    fireEvent.click(await buyButton('悬赏置顶 24 小时'));
    await waitFor(() => expect(api.to('POST', '/api/v1/shop/orders')).toHaveLength(1));
    expect(await buyButton('悬赏置顶 24 小时')).toBeDisabled();
    d.release(json(201, order(3)));
    await waitFor(() => expect(note()).toHaveTextContent('已兑换'));
    expect(api.to('POST', '/api/v1/shop/orders')).toHaveLength(1);
    expect(await buyButton('悬赏置顶 24 小时')).toBeEnabled();
  });

  it('the next press after a success is a new order with a new key', async () => {
    const api = signedIn({ [ORDER]: () => json(201, order(3)) });
    renderApp('/shop');
    fireEvent.click(await buyButton('AI 分析次数 +10'));
    await waitFor(() => expect(note()).toHaveTextContent('已兑换'));
    fireEvent.click(await buyButton('AI 分析次数 +10'));
    await waitFor(() => expect(api.to('POST', '/api/v1/shop/orders')).toHaveLength(2));
    const [a, b] = api.to('POST', '/api/v1/shop/orders');
    expect(a!.headers.get('Idempotency-Key')).not.toBe(b!.headers.get('Idempotency-Key'));
  });

  it('E1 INSUFFICIENT_BALANCE: the server message with 去充值, the balance read again, the next press a new key', async () => {
    const api = signedIn({
      [ORDER]: () =>
        apiError(409, 'INSUFFICIENT_BALANCE', '积分不足，还差 30 积分', {
          details: { required: 50, available: 20 },
        }),
      [WALLET]: [() => json(200, wallet(520)), () => json(200, wallet(20))],
    });
    renderApp('/shop');
    fireEvent.click(await buyButton('AI 分析次数 +10'));
    await waitFor(() => expect(note()).toHaveTextContent('积分不足，还差 30 积分'));
    expect(screen.getByTestId('shop-topup')).toHaveAttribute('href', '/wallet/topup');
    await waitFor(() => expect(screen.getByTestId('shop-available')).toHaveTextContent('20'));
    // no order was made: the list is not read again
    expect(api.to('GET', '/api/v1/shop/orders')).toHaveLength(1);
    fireEvent.click(await buyButton('AI 分析次数 +10'));
    await waitFor(() => expect(api.to('POST', '/api/v1/shop/orders')).toHaveLength(2));
    const [a, b] = api.to('POST', '/api/v1/shop/orders');
    expect(a!.headers.get('Idempotency-Key')).not.toBe(b!.headers.get('Idempotency-Key'));
    fireEvent.click(screen.getByTestId('shop-topup'));
    await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent('/wallet/topup'));
  });

  it('ACCOUNT_FROZEN (CI-A-037 (7)): the server message, no 去充值, the balance read again, no order list reread', async () => {
    const api = signedIn({
      [ORDER]: () => apiError(403, 'ACCOUNT_FROZEN', '账户积分正在核对，暂时不能使用积分，请联系客服'),
    });
    renderApp('/shop');
    fireEvent.click(await buyButton('AI 分析次数 +10'));
    await waitFor(() => expect(note()).toHaveTextContent('账户积分正在核对，暂时不能使用积分，请联系客服'));
    expect(screen.queryByTestId('shop-topup')).toBeNull();
    await waitFor(() => expect(api.to('GET', '/api/v1/wallet').length).toBeGreaterThan(1));
    expect(api.to('GET', '/api/v1/shop/orders')).toHaveLength(1);
  });

  it('a 5xx or a lost connection: the result is unknown, and pressing again reuses the key (no second order)', async () => {
    const api = signedIn({
      [ORDER]: [
        () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用'),
        () => Promise.reject(new TypeError('network')),
        () => json(201, order(3)),
      ],
    });
    renderApp('/shop');
    fireEvent.click(await buyButton('AI 分析次数 +10'));
    await waitFor(() => expect(note()).toHaveTextContent(`服务暂时不可用。${SHOP_UNKNOWN}`));
    fireEvent.click(await buyButton('AI 分析次数 +10'));
    await waitFor(() => expect(note()).toHaveTextContent(SHOP_UNKNOWN));
    expect(screen.queryByTestId('shop-topup')).toBeNull();
    fireEvent.click(await buyButton('AI 分析次数 +10'));
    await waitFor(() => expect(note()).toHaveTextContent('已兑换'));
    const keys = api.to('POST', '/api/v1/shop/orders').map((c) => c.headers.get('Idempotency-Key'));
    expect(keys).toHaveLength(3);
    expect(new Set(keys).size).toBe(1);
  });

  it('an unknown result keeps that item’s key across a press on another item, and reads the balance and the list again', async () => {
    const api = signedIn({
      [ORDER]: [
        () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用'),
        () => json(201, order(4, { item_id: SHOP[1]!.id, item_name: '悬赏置顶 24 小时', price: 40 })),
        () => json(201, order(3)),
      ],
    });
    renderApp('/shop');
    fireEvent.click(await buyButton('AI 分析次数 +10'));
    await waitFor(() => expect(note()).toHaveTextContent(SHOP_UNKNOWN));
    await waitFor(() => expect(api.to('GET', '/api/v1/wallet').length).toBeGreaterThanOrEqual(2));
    await waitFor(() => expect(api.to('GET', '/api/v1/shop/orders').length).toBeGreaterThanOrEqual(2));
    fireEvent.click(await buyButton('悬赏置顶 24 小时'));
    await waitFor(() => expect(note()).toHaveTextContent('已兑换「悬赏置顶 24 小时」'));
    fireEvent.click(await buyButton('AI 分析次数 +10'));
    await waitFor(() => expect(note()).toHaveTextContent('已兑换「AI 分析次数 +10」'));
    const [x1, y, x2] = api.to('POST', '/api/v1/shop/orders').map((c) => c.headers.get('Idempotency-Key'));
    expect(x2).toBe(x1);
    expect(y).not.toBe(x1);
  });

  it('a page without has_more pages by total', async () => {
    signedIn({
      [ORDERS]: (c) =>
        json(200, {
          items: [order(c.query.get('page') === '2' ? 1 : 2)],
          page: Number(c.query.get('page')),
          page_size: 20,
          total: 21,
        }),
    });
    renderApp('/shop');
    await screen.findAllByTestId('shop-order');
    expect(screen.getByRole('button', { name: '下一页' })).toBeEnabled();
    fireEvent.click(screen.getByRole('button', { name: '下一页' }));
    await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent('/shop?page=2'));
    await waitFor(() => expect(screen.getByRole('button', { name: '下一页' })).toBeDisabled());
  });

  it('403 ACCOUNT_BANNED: the server message, no 去充值', async () => {
    signedIn({ [ORDER]: () => apiError(403, 'ACCOUNT_BANNED', '账号已被封禁') });
    renderApp('/shop');
    fireEvent.click(await buyButton('AI 分析次数 +10'));
    await waitFor(() => expect(note()).toHaveTextContent('账号已被封禁'));
    expect(screen.queryByTestId('shop-topup')).toBeNull();
  });

  it('兑换记录 pages through has_more with ?page=', async () => {
    const api = signedIn({
      [ORDERS]: (c) =>
        c.query.get('page') === '2'
          ? json(200, page([order(1)], 2, false))
          : json(200, page([order(2)], 1, true)),
    });
    renderApp('/shop');
    expect(await screen.findAllByTestId('shop-order')).toHaveLength(1);
    fireEvent.click(screen.getByRole('button', { name: '下一页' }));
    await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent('/shop?page=2'));
    await waitFor(() => expect(api.to('GET', '/api/v1/shop/orders').at(-1)!.query.get('page')).toBe('2'));
    expect(screen.getByRole('button', { name: '下一页' })).toBeDisabled();
  });

  it('a failed read of the items shows the error with a retry; the list still loads', async () => {
    // a read is retried once on a 5xx (App.tsx), so two failures reach the page
    const fail = () => apiError(500, 'INTERNAL', '服务器开小差了');
    signedIn({ [ITEMS]: [fail, fail, () => json(200, SHOP)] });
    renderApp('/shop');
    expect(await screen.findByTestId('query-error')).toHaveTextContent('服务器开小差了');
    expect(await screen.findByTestId('shop-orders-empty')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /重\s*试/ }));
    expect(await screen.findAllByTestId('shop-item')).toHaveLength(2);
  });

  it('no items: one line, no buttons', async () => {
    signedIn({ [ITEMS]: () => json(200, []) });
    renderApp('/shop');
    expect(await screen.findByTestId('shop-empty')).toHaveTextContent('暂时没有可兑换的商品。');
    expect(screen.queryByRole('button', { name: /^兑换/ })).toBeNull();
  });

  it('the profile tab 积分商城 is the same shop; its list pages with ?page=', async () => {
    rememberSession();
    const api = signedIn({
      [`GET /api/v1/users/${USER.id}`]: () =>
        json(200, {
          id: USER.id,
          nickname: USER.nickname,
          reputation: [],
          claims_count: 0,
          evidences_count: 0,
          certifications: [],
        }),
      [ORDERS]: () => json(200, page([order(1)], 1, true)),
      [ORDER]: () => json(201, order(3)),
    });
    renderApp(`/users/${USER.id}?tab=shop`);
    expect(await screen.findByTestId('shop-available')).toHaveTextContent('520');
    expect(await screen.findAllByTestId('shop-order')).toHaveLength(1);
    fireEvent.click(screen.getByRole('button', { name: '下一页' }));
    await waitFor(() =>
      expect(screen.getByTestId('location')).toHaveTextContent(`/users/${USER.id}?tab=shop&page=2`),
    );
    // after an order the list goes back to its first page, where the new order is
    fireEvent.click(await buyButton('AI 分析次数 +10'));
    await waitFor(() => expect(note()).toHaveTextContent('已兑换'));
    await waitFor(() =>
      expect(screen.getByTestId('location').textContent).toBe(`/users/${USER.id}?tab=shop`),
    );
    expect(api.to('POST', '/api/v1/shop/orders')).toHaveLength(1);
  });
});
