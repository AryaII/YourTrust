import {
  Alert,
  Button,
  Col,
  Descriptions,
  Flex,
  InputNumber,
  Radio,
  Result,
  Row,
  Space,
  Spin,
  Typography,
  theme,
} from 'antd';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useEffect, useRef, useState, type ReactNode } from 'react';
import { Link, useNavigate, useSearchParams } from 'react-router-dom';
import { api } from '../api/client';
import { errorText, networkError, toUiError } from '../api/errors';
import { asUiError, unwrap } from '../api/query';
import { useSession } from '../auth/useSession';
import { QueryError, RefetchError } from '../components/QueryError';
import { useIntentKey } from '../lib/intentKey';
import {
  POINTS_PER_CNY,
  TOPUP_DEFAULT_CNY,
  TOPUP_MAX_CNY,
  TOPUP_MIN_CNY,
  TOPUP_TIERS,
  topupAmountError,
} from '../lib/points';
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
    // Only while pending, and not after a failed read (the page then shows the error bar and a retry button).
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
  // A 404 replaces the order, also one on screen: no pay link for an order the server does not know (CI-C-020).
  if (order.isError && asUiError(order.error).status === 404)
    return (
      <div data-testid="topup-missing">
        <QueryError error={order.error} />
        <Button type="primary" style={{ marginTop: 12 }} onClick={onNew}>
          重新下单
        </Button>
      </div>
    );
  if (order.isLoadingError) return <QueryError error={order.error} onRetry={() => void order.refetch()} />;
  const o = order.data;
  // CI-C-020: a failed later read keeps the order on screen, with the bar above it; polling waits for 重试.
  const bar = <RefetchError query={order} />;

  if (o.status === 'paid') {
    return (
      <div data-testid="topup-paid">
        {bar}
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
        {bar}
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
      {bar}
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

/** PRD §2: points come only from top-ups and cannot be withdrawn or refunded. The prototype's tick box says this (CI-D-009 (3)). */
export const TOPUP_TERMS = '积分只能在平台内使用，不能提现，充值后不可退款。';
/** The prototype's yellow note, with its last sentence in the contract's words: E44 closes an order unpaid for 30 minutes, E43 credits once (CI-D-009 (7)). */
export const TOPUP_NOTE =
  '积分只能用来发悬赏、打赏、兑换商品。信誉分不能购买。超过 30 分钟未支付的订单自动关闭，不会重复到账。';

type BoxTone = 'fill' | 'border' | 'warning';

/** One box of the right column, coloured from the theme (the prototype's #eef4f8, #cfd8df and #fdf0d5). */
function Box({ testId, tone, children }: { testId: string; tone: BoxTone; children: ReactNode }) {
  const { token } = theme.useToken();
  const look =
    tone === 'fill'
      ? { background: token.colorFillAlter }
      : tone === 'warning'
        ? { background: token.colorWarningBg }
        : { border: `1px solid ${token.colorBorderSecondary}` };
  return (
    <div
      data-testid={testId}
      style={{
        ...look,
        borderRadius: token.borderRadiusLG,
        padding: token.padding,
        display: 'flex',
        flexDirection: 'column',
        gap: token.marginXXS,
      }}
    >
      {children}
    </div>
  );
}

/** 订单摘要 while an amount is being chosen: the points and the balance after paying (null amount = not valid yet). */
function OrderSummary({ amount, available }: { amount: number | null; available: number | undefined }) {
  const points = amount === null ? null : amount * POINTS_PER_CNY;
  return (
    <Box testId="topup-summary" tone="fill">
      <Typography.Text strong>订单摘要</Typography.Text>
      {points === null ? (
        <span>{`选择 ${TOPUP_MIN_CNY} 到 ${TOPUP_MAX_CNY} 元的整数金额后显示`}</span>
      ) : (
        <>
          <span>{`充值 ¥${amount}，获得 ${points} 积分`}</span>
          <span data-testid="topup-after">
            {available === undefined
              ? '支付后余额：读取余额后显示'
              : `支付后余额：${available + points} 积分`}
          </span>
        </>
      )}
    </Box>
  );
}

/**
 * The right column of `TopUp.dc.html`: 订单摘要 (only while choosing), 充值记录 and the note. 充值记录: the contract
 * has no list of the caller's top-up orders, so the box links to the wallet's entries instead of building a second
 * ledger list (CI-D-009 (4)).
 */
function TopupAside({ summary }: { summary?: ReactNode }) {
  return (
    <Space direction="vertical" size="middle" style={{ width: '100%' }} data-testid="topup-aside">
      {summary}
      <Box testId="topup-records" tone="border">
        <Typography.Text strong>充值记录</Typography.Text>
        <span>
          到账的充值记在积分流水里：<Link to="/wallet">去钱包查看</Link>
        </span>
      </Box>
      <Box testId="topup-note" tone="warning">
        {TOPUP_NOTE}
      </Box>
    </Space>
  );
}

/** The frame of `TopUp.dc.html`: the heading with 「返回个人主页」, then the main column and the right column. */
function TopupFrame({ main, aside }: { main: ReactNode; aside: ReactNode }) {
  const s = useSession();
  const { token } = theme.useToken();
  return (
    <Space direction="vertical" size="middle" style={{ width: '100%' }} data-testid="topup-frame">
      <Flex justify="space-between" align="baseline" wrap="wrap" gap="small">
        <Typography.Title level={1} style={{ margin: 0 }}>
          积分充值
        </Typography.Title>
        {s.status === 'user' && <Link to={`/users/${s.user.id}`}>返回个人主页</Link>}
      </Flex>
      <Row gutter={[token.marginXXL, token.marginLG]}>
        <Col xs={24} lg={14} style={{ minWidth: 0 }}>
          {main}
        </Col>
        <Col xs={24} lg={10} style={{ minWidth: 0 }}>
          {aside}
        </Col>
      </Row>
    </Space>
  );
}

/** Read only while choosing an amount: following an order shows neither the balance nor the summary. */
function useWallet(enabled: boolean) {
  return useQuery({
    queryKey: ['wallet'],
    queryFn: () => unwrap(api.GET('/api/v1/wallet')),
    enabled,
  });
}

/** 当前可用积分 from `getWallet`; a failed read shows the error with a retry and does not block the form. */
function Balance({ wallet }: { wallet: ReturnType<typeof useWallet> }) {
  if (wallet.isLoadingError) return <QueryError error={wallet.error} onRetry={() => void wallet.refetch()} />;
  // CI-C-020: a failed later read keeps the balance, with the bar above it.
  return (
    <Space direction="vertical">
      <RefetchError query={wallet} />
      <BalanceLine available={wallet.data?.available} />
    </Space>
  );
}

function BalanceLine({ available }: { available: number | undefined }) {
  const { token } = theme.useToken();
  return (
    <Space align="baseline">
      <span>当前可用积分</span>
      {available !== undefined ? (
        <Typography.Text strong style={{ fontSize: token.fontSizeHeading3 }} data-testid="topup-available">
          {available}
        </Typography.Text>
      ) : (
        <Spin size="small" />
      )}
    </Space>
  );
}

/**
 * Route `/wallet/topup` (FR-AC-3, login only), laid out as the prototype `TopUp.dc.html`. Choose an amount (quick
 * tiers 10, 50, 100, 500 CNY, default 100, or another whole amount from 10 to 5000; E42), see the points (1 CNY = 10
 * points) and the balance after paying, and 「确认支付」 creates the order with an `Idempotency-Key`; the button is
 * disabled until the answer. The order id goes into `?order=`, so a reload keeps following the same order. What the
 * prototype shows and the contract lacks (payment methods, the tick box, a list of top-ups) is not built: CI-D-009.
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
  const wallet = useWallet(!orderId);

  if (orderId) {
    return (
      <TopupFrame
        main={<OrderStatus orderId={orderId} onNew={() => setParams({}, { replace: true })} />}
        aside={<TopupAside />}
      />
    );
  }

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

  const main = (
    <Space direction="vertical" size="middle" style={{ width: '100%' }} data-testid="topup-main">
      <Balance wallet={wallet} />
      <Typography.Text strong id="topup-amount-heading">
        {`选择金额（1 元 = ${POINTS_PER_CNY} 积分）`}
      </Typography.Text>
      {/* Radio.Group renders a plain div: the group role and its name are on this wrapper. */}
      <div role="radiogroup" aria-labelledby="topup-amount-heading">
        <Radio.Group value={tier} onChange={(e) => setTier(e.target.value as number | 'other')}>
          {TOPUP_TIERS.map((t) => (
            <Radio.Button key={t} value={t}>
              {t} 元
            </Radio.Button>
          ))}
          <Radio.Button value="other">其他金额</Radio.Button>
        </Radio.Group>
      </div>
      {tier === 'other' && (
        <Space direction="vertical" size={4}>
          <label htmlFor="topup-other">
            <Typography.Text strong>充值金额（元）</Typography.Text>
          </label>
          <InputNumber
            id="topup-other"
            aria-describedby="topup-other-help"
            // No min, max or precision: InputNumber would silently change 9 to 10 or 10.5 to 11 on blur.
            // The amount stays as typed and the rule refuses it (E42).
            value={other}
            onChange={(v) => setOther(typeof v === 'number' ? v : null)}
            addonAfter="元"
            style={{ width: 200 }}
          />
          <Typography.Text type="secondary" id="topup-other-help">
            {`${TOPUP_MIN_CNY} 到 ${TOPUP_MAX_CNY} 的整数`}
          </Typography.Text>
        </Space>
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
      <Typography.Text strong>支付方式</Typography.Text>
      <Typography.Text data-testid="topup-method">
        模拟支付（不会真的扣款）：在打开的支付页面点「支付」即成功，积分立即到账。
      </Typography.Text>
      <Typography.Text data-testid="topup-terms">{TOPUP_TERMS}</Typography.Text>
      <Button
        type="primary"
        size="large"
        block
        loading={submitting}
        disabled={amountError !== null}
        onClick={() => void confirm()}
      >
        确认支付
      </Button>
      {error && <Alert type="error" showIcon message={error} data-testid="topup-error" />}
    </Space>
  );

  return (
    <TopupFrame
      main={main}
      aside={
        <TopupAside
          summary={<OrderSummary amount={amountError ? null : amount} available={wallet.data?.available} />}
        />
      }
    />
  );
}
