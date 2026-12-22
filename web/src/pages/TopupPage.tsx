import { Alert, Button, Card, Descriptions, InputNumber, Radio, Result, Space, Spin, Typography } from 'antd';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useEffect, useRef, useState } from 'react';
import { useNavigate, useSearchParams } from 'react-router-dom';
import { api } from '../api/client';
import { errorText, networkError, toUiError } from '../api/errors';
import { unwrap } from '../api/query';
import { QueryError } from '../components/QueryError';
import { useIntentKey } from '../lib/intentKey';
import { POINTS_PER_CNY, TOPUP_DEFAULT_CNY, TOPUP_TIERS, topupAmountError } from '../lib/points';
import { formatTime } from '../lib/time';
import { safeHref } from '../lib/urlInput';

/** How often a pending order is read again while the user pays in the gateway page. */
export const TOPUP_POLL_MS = 3000;

/** `pay_url` may be a path on this site (the mock gateway, CI-038); only http(s) becomes a link. */
function payHref(payUrl: string): string | null {
  try {
    return safeHref(new URL(payUrl, window.location.origin).href);
  } catch {
    return null;
  }
}

/**
 * One order (`getTopup`), read again every few seconds while it is `pending`. The website never calls the
 * gateway callback: the callback is signed with the gateway secret, which only the server side holds (CI-038).
 * `paid` → the points are in the wallet (E43: the server credits once however often the gateway calls back);
 * `closed` → nothing was credited (E44: not paid within 30 minutes).
 */
function OrderStatus({ orderId, onNew }: { orderId: string; onNew: () => void }) {
  const qc = useQueryClient();
  const navigate = useNavigate();
  const order = useQuery({
    queryKey: ['topup', orderId],
    queryFn: () => unwrap(api.GET('/api/v1/topup/{order_id}', { params: { path: { order_id: orderId } } })),
    // Only while pending, and not after a failed read (the page then shows the error and a retry button).
    refetchInterval: (q) =>
      q.state.status !== 'error' && q.state.data?.status === 'pending' ? TOPUP_POLL_MS : false,
    // The user pays in the gateway tab, so this tab is in the background exactly while it must keep reading.
    refetchIntervalInBackground: true,
  });
  const credited = useRef(false);
  const status = order.data?.status;
  useEffect(() => {
    if (status === 'paid' && !credited.current) {
      credited.current = true;
      void qc.invalidateQueries({ queryKey: ['wallet'] });
    }
  }, [status, qc]);

  if (order.isPending) return <Spin />;
  if (order.isError) return <QueryError error={order.error} onRetry={() => void order.refetch()} />;
  const o = order.data;

  if (o.status === 'paid') {
    return (
      <div data-testid="topup-paid">
        <Result
          status="success"
          title="充值成功"
          subTitle={`已到账 ${o.points} 积分`}
          extra={[
            <Button type="primary" key="wallet" onClick={() => navigate('/wallet')}>
              去钱包
            </Button>,
            <Button key="again" onClick={onNew}>
              再充一笔
            </Button>,
          ]}
        />
      </div>
    );
  }
  if (o.status === 'closed') {
    return (
      <div data-testid="topup-closed">
        <Result
          status="warning"
          title="订单已关闭"
          subTitle="超过 30 分钟未支付，没有入账"
          extra={
            <Button type="primary" onClick={onNew}>
              重新下单
            </Button>
          }
        />
      </div>
    );
  }
  const href = payHref(o.pay_url);
  return (
    <Space direction="vertical" style={{ width: '100%' }} data-testid="topup-pending">
      <Descriptions column={1} bordered size="small">
        <Descriptions.Item label="金额">{o.amount_cny} 元</Descriptions.Item>
        <Descriptions.Item label="积分">{o.points}</Descriptions.Item>
        <Descriptions.Item label="请在此之前支付">{formatTime(o.expires_at)}</Descriptions.Item>
      </Descriptions>
      {href ? (
        <Button type="primary" href={href} target="_blank" rel="noopener noreferrer">
          去支付
        </Button>
      ) : (
        <Alert type="error" showIcon message="支付页面地址无效，请重新下单" />
      )}
      <Typography.Text type="secondary">
        <Spin size="small" /> 等待支付结果，支付完成后本页会自动更新；关闭本页不影响订单。
      </Typography.Text>
    </Space>
  );
}

/**
 * Route `/wallet/topup` (FR-AC-3, login only). Choose an amount (quick tiers 10, 50, 100, 500 CNY, default 100, or
 * another whole amount from 10 to 5000; E42), see the points (1 CNY = 10 points), and 「确认支付」 creates the order
 * with an `Idempotency-Key`; the button is disabled until the answer. The order id goes into `?order=`, so a reload
 * keeps following the same order.
 */
export default function TopupPage() {
  const [params, setParams] = useSearchParams();
  const orderId = params.get('order');
  const keys = useIntentKey();
  const [tier, setTier] = useState<number | 'other'>(TOPUP_DEFAULT_CNY);
  const [other, setOther] = useState<number | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const inFlight = useRef(false);

  if (orderId) return <OrderStatus orderId={orderId} onNew={() => setParams({}, { replace: true })} />;

  const amount = tier === 'other' ? other : tier;
  const amountError = topupAmountError(amount);

  const confirm = async () => {
    if (inFlight.current || amountError || amount === null) return;
    inFlight.current = true;
    setSubmitting(true);
    setError(null);
    const body = { amount_cny: amount };
    try {
      const {
        data,
        error: e,
        response,
      } = await api.POST('/api/v1/topup', {
        params: { header: { 'Idempotency-Key': keys.keyFor(body) } },
        body,
      });
      if (data) {
        keys.done();
        setParams({ order: data.id }, { replace: true });
        return;
      }
      setError(errorText(toUiError(e, response)));
    } catch {
      setError(networkError().message);
    } finally {
      inFlight.current = false;
      setSubmitting(false);
    }
  };

  return (
    <Card title="充值" style={{ maxWidth: 560, margin: '0 auto' }}>
      <Space direction="vertical" size="middle" style={{ width: '100%' }}>
        <Radio.Group value={tier} onChange={(e) => setTier(e.target.value as number | 'other')}>
          {TOPUP_TIERS.map((t) => (
            <Radio.Button key={t} value={t}>
              {t} 元
            </Radio.Button>
          ))}
          <Radio.Button value="other">其他金额</Radio.Button>
        </Radio.Group>
        {tier === 'other' && (
          <InputNumber
            aria-label="充值金额（元）"
            // No min, max or precision: InputNumber would silently change 9 to 10 or 10.5 to 11 on blur.
            // The amount stays as typed and the rule refuses it (E42).
            value={other}
            onChange={(v) => setOther(typeof v === 'number' ? v : null)}
            addonAfter="元"
            style={{ width: 200 }}
          />
        )}
        {amountError ? (
          <Typography.Text type="danger" data-testid="amount-error">
            {amountError}
          </Typography.Text>
        ) : (
          <Typography.Text data-testid="topup-points">
            {`${amount} 元 = ${amount! * POINTS_PER_CNY} 积分`}
          </Typography.Text>
        )}
        {error && <Alert type="error" showIcon message={error} data-testid="topup-error" />}
        <Button
          type="primary"
          loading={submitting}
          disabled={amountError !== null}
          onClick={() => void confirm()}
        >
          确认支付
        </Button>
        <Typography.Text type="secondary">
          模拟支付：在打开的支付页面点「支付」即成功，积分立即到账。
        </Typography.Text>
      </Space>
    </Card>
  );
}
