import type { ReactNode } from 'react';
import { useRef, useState } from 'react';
import { Button, Col, Row, Space, Spin, Typography, theme } from 'antd';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { api } from '../../api/client';
import { errorText, networkError, toUiError } from '../../api/errors';
import { newIdempotencyKey, unwrap } from '../../api/query';
import type { components } from '../../api/schema';
import {
  ORDERS_PAGE_SIZE,
  SHOP_RULE_TEXT,
  SHOP_UNKNOWN,
  UNLIMITED_TEXT,
  orderLine,
  shopItemsKey,
  shopOrdersKey,
} from '../../lib/shop';
import { QueryError, RefetchError } from '../QueryError';

type ShopItem = components['schemas']['ShopItem'];
type Wallet = components['schemas']['Wallet'];

interface Note {
  ok: boolean;
  text: string;
  /** 「去充值」 after `INSUFFICIENT_BALANCE` (E1). */
  topup?: boolean;
}

function column(gap: number) {
  return { display: 'flex', flexDirection: 'column', gap } as const;
}

/** 兑换记录: the caller's orders, newest first (`listShopOrders`), paged. */
function Orders({
  userId,
  items,
  page,
  onPage,
}: {
  userId: string;
  items: readonly ShopItem[] | undefined;
  page: number;
  onPage: (page: number) => void;
}) {
  const { token } = theme.useToken();
  const q = useQuery({
    queryKey: shopOrdersKey(userId, page),
    queryFn: () =>
      unwrap(api.GET('/api/v1/shop/orders', { params: { query: { page, page_size: ORDERS_PAGE_SIZE } } })),
  });
  // `has_more` is optional in `ShopOrderPage`: without it, `total` decides; without either, no next page.
  const more = q.data
    ? (q.data.has_more ?? (q.data.total != null && page * ORDERS_PAGE_SIZE < q.data.total))
    : false;
  let body: ReactNode;
  if (q.isPending) body = <Spin />;
  else if (q.isLoadingError) body = <QueryError error={q.error} onRetry={() => void q.refetch()} />;
  else if (q.data.items.length === 0 && page === 1)
    body = (
      <Typography.Text type="secondary" data-testid="shop-orders-empty">
        还没有兑换过商品。
      </Typography.Text>
    );
  else
    body = (
      <>
        {q.data.items.map((o) => (
          <div key={o.id} data-testid="shop-order">
            {orderLine(o, items)}
          </div>
        ))}
        {(page > 1 || more) && (
          <Space>
            <Button disabled={page <= 1} onClick={() => onPage(page - 1)}>
              上一页
            </Button>
            <Typography.Text type="secondary">第 {page} 页</Typography.Text>
            <Button disabled={!more} onClick={() => onPage(page + 1)}>
              下一页
            </Button>
          </Space>
        )}
      </>
    );
  return (
    <section data-testid="shop-orders" style={column(token.marginXS)}>
      <Typography.Title level={2} style={{ margin: 0, fontSize: token.fontSizeLG }}>
        兑换记录
      </Typography.Title>
      {/* CI-C-020: a failed refetch (after 兑换) keeps the orders, with the bar above them. */}
      <RefetchError query={q} />
      {body}
    </section>
  );
}

/**
 * 积分商城 (FR-AC-4), laid out as the tab of the prototype `docs/prototype/Profile.dc.html`: on the left the
 * available balance, the rule line and the answer of the last press; on the right the items (`listShop`), two per
 * row, each with its price and 「兑换」; below, 兑换记录 (`listShopOrders`). Used by the profile tab and by `/shop`.
 *
 * One order per press: one request at a time (a second click while one is in flight sends nothing, every button is
 * disabled), with an `Idempotency-Key` per item and intent: a 5xx, `REQUEST_IN_PROGRESS` or a lost connection keeps
 * that item's key (also across a press on another item) and reads the balance and the list again, so pressing
 * 「兑换」 on the same item again cannot order twice; any definitive answer ends the intent, and the next press is a
 * new order. The server decides the balance (E1 `INSUFFICIENT_BALANCE`): its message is shown with
 * 「去充值」, and the balance is read again. No client-side balance check, so the button is never disabled by a
 * stale balance.
 */
export function ShopPanel({
  userId,
  page,
  onPage,
}: {
  userId: string;
  page: number;
  onPage: (page: number) => void;
}) {
  const { token } = theme.useToken();
  const qc = useQueryClient();
  // One `Idempotency-Key` per item while its outcome is unknown, so pressing another item first does not lose it.
  const keys = useRef(new Map<string, string>());
  const inFlight = useRef(false);
  const [busy, setBusy] = useState<string | null>(null);
  const [note, setNote] = useState<Note | null>(null);
  const wallet = useQuery({
    queryKey: ['wallet'],
    queryFn: () => unwrap(api.GET('/api/v1/wallet')),
  });
  const items = useQuery({
    queryKey: shopItemsKey,
    queryFn: () => unwrap(api.GET('/api/v1/shop')),
  });

  // After an unknown outcome the order may exist: read the balance and the list again, so the user can see it.
  const reread = () => {
    void qc.invalidateQueries({ queryKey: ['wallet'] });
    void qc.invalidateQueries({ queryKey: ['shop', 'orders', userId] });
  };

  const buy = async (item: ShopItem) => {
    if (inFlight.current) return;
    inFlight.current = true;
    setBusy(item.id);
    setNote(null);
    const body = { item_id: item.id };
    let key = keys.current.get(item.id);
    if (!key) {
      key = newIdempotencyKey();
      keys.current.set(item.id, key);
    }
    try {
      const { data, error, response } = await api.POST('/api/v1/shop/orders', {
        params: { header: { 'Idempotency-Key': key } },
        body,
      });
      if (data) {
        keys.current.delete(item.id);
        setNote({ ok: true, text: `已兑换「${data.item_name ?? item.name}」，扣除 ${data.price} 积分` });
        qc.setQueryData<Wallet>(['wallet'], (old) =>
          old ? { ...old, available: old.available - data.price } : old,
        );
        void qc.invalidateQueries({ queryKey: ['wallet'] });
        void qc.invalidateQueries({ queryKey: ['shop', 'orders', userId] });
        onPage(1);
        return;
      }
      const e = toUiError(error, response);
      if ((e.status ?? 500) >= 500 || e.code === 'REQUEST_IN_PROGRESS') {
        setNote({ ok: false, text: `${errorText(e)}。${SHOP_UNKNOWN}` });
        reread();
        return;
      }
      keys.current.delete(item.id);
      if (e.code === 'INSUFFICIENT_BALANCE') {
        void wallet.refetch();
        setNote({ ok: false, text: errorText(e), topup: true });
      } else {
        // 403 ACCOUNT_FROZEN (CI-A-037 (7)): the server's message; the wallet re-reads frozen_by_reconcile.
        if (e.code === 'ACCOUNT_FROZEN') void wallet.refetch();
        setNote({ ok: false, text: errorText(e) });
      }
    } catch {
      setNote({ ok: false, text: `${networkError().message}。${SHOP_UNKNOWN}` });
      reread();
    } finally {
      inFlight.current = false;
      setBusy(null);
    }
  };

  let grid: ReactNode;
  if (items.isPending) grid = <Spin />;
  else if (items.isLoadingError)
    grid = <QueryError error={items.error} onRetry={() => void items.refetch()} />;
  else if (items.data.length === 0)
    grid = (
      <Typography.Text type="secondary" data-testid="shop-empty">
        暂时没有可兑换的商品。
      </Typography.Text>
    );
  else
    grid = (
      <Row gutter={[16, 16]}>
        {items.data.map((it) => (
          <Col key={it.id} xs={24} md={12}>
            <article
              data-testid="shop-item"
              style={{
                border: `${token.lineWidth}px ${token.lineType} ${token.colorBorder}`,
                borderRadius: token.borderRadiusLG,
                padding: token.padding,
                height: '100%',
                ...column(token.marginXXS),
              }}
            >
              <Typography.Text strong style={{ fontSize: token.fontSizeLG }}>
                {it.name}
              </Typography.Text>
              <div style={{ whiteSpace: 'pre-wrap' }}>{it.description}</div>
              <Typography.Text type="secondary">{UNLIMITED_TEXT}</Typography.Text>
              <div
                style={{
                  display: 'flex',
                  justifyContent: 'space-between',
                  alignItems: 'center',
                  marginTop: token.marginXXS,
                }}
              >
                <Typography.Text strong data-testid="shop-price">{`${it.price} 积分`}</Typography.Text>
                <Button
                  type="primary"
                  size="large"
                  loading={busy === it.id}
                  disabled={busy !== null && busy !== it.id}
                  autoInsertSpace={false}
                  onClick={() => void buy(it)}
                  aria-label={`兑换「${it.name}」`}
                  style={{ fontWeight: token.fontWeightStrong }}
                >
                  兑换
                </Button>
              </div>
            </article>
          </Col>
        ))}
      </Row>
    );

  return (
    <Space direction="vertical" size={22} style={{ width: '100%' }} data-testid="shop">
      <Row gutter={[48, 22]}>
        <Col xs={24} lg={8}>
          <section
            data-testid="shop-account"
            style={{
              background: token.colorFillAlter,
              borderRadius: token.borderRadiusLG,
              padding: token.paddingLG,
              ...column(token.marginXS),
            }}
          >
            {wallet.isPending ? (
              <Spin />
            ) : wallet.isLoadingError ? (
              <QueryError error={wallet.error} onRetry={() => void wallet.refetch()} />
            ) : (
              <>
                {/* CI-C-020: a failed refetch (after 兑换) keeps the balance, with the bar above it. */}
                <RefetchError query={wallet} />
                <div>
                  可用积分{' '}
                  <Typography.Text strong style={{ fontSize: 26 }} data-testid="shop-available">
                    {wallet.data.available}
                  </Typography.Text>
                </div>
              </>
            )}
            <Typography.Text type="secondary">{SHOP_RULE_TEXT}</Typography.Text>
            <div role="status" data-testid="shop-note">
              {note && (
                <Typography.Text strong type={note.ok ? 'success' : 'danger'}>
                  {note.text}
                </Typography.Text>
              )}
              {note?.topup && (
                <>
                  {' '}
                  <Link to="/wallet/topup" data-testid="shop-topup">
                    去充值
                  </Link>
                </>
              )}
            </div>
          </section>
        </Col>
        <Col xs={24} lg={16}>
          <RefetchError query={items} />
          {grid}
        </Col>
      </Row>
      <Orders userId={userId} items={items.data} page={page} onPage={onPage} />
    </Space>
  );
}
