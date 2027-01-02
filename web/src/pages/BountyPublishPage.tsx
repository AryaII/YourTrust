import {
  Alert,
  Button,
  Checkbox,
  Col,
  Form,
  Input,
  InputNumber,
  List,
  Radio,
  Row,
  Space,
  Spin,
  Tag,
  theme,
  Typography,
} from 'antd';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useEffect, useRef, useState } from 'react';
import { Link, useNavigate, useSearchParams } from 'react-router-dom';
import { api, isApiError } from '../api/client';
import { networkError, toUiError } from '../api/errors';
import { asUiError, unwrap } from '../api/query';
import type { components } from '../api/schema';
import { applyFieldErrors } from '../auth/formErrors';
import { QueryError, RefetchError } from '../components/QueryError';
import { DOMAIN_LABEL, verdictText } from '../lib/claimLabels';
import { charLength, firstChars, MAX_KEYWORD_LENGTH } from '../lib/claimRules';
import { useIntentKey } from '../lib/intentKey';
import {
  CRITERIA_MAX,
  CRITERIA_MIN,
  DEADLINE_DEFAULT_MS,
  DEADLINE_MAX_MS,
  DEADLINE_MIN_MS,
  DEFAULT_BOUNTY_FEES,
  deadlineError,
  defaultMinReputation,
  fromBeijingInput,
  publishCost,
  rewardError,
  toBeijingInput,
  type BountyFees,
  type BountyMode,
} from '../lib/points';
import { track } from '../lib/telemetry';

type CreateBountyRequest = components['schemas']['CreateBountyRequest'];

interface PublishForm {
  acceptance_criteria?: string;
  reward?: number | null;
  deadline?: string;
  mode?: BountyMode;
  min_reputation?: number | null;
  /** The prototype's pledge; only checked here, never sent (not in `CreateBountyRequest`). */
  agree?: boolean;
}

/** Server field names (`VALIDATION_FAILED` `details.fields`) that have a field in this form. */
const FIELDS = ['acceptance_criteria', 'reward', 'deadline', 'mode', 'min_reputation'] as const;

const AGREE_MESSAGE = '请先勾选：不涉及人肉搜索或他人隐私';

/** 谁来核实 (prototype `Bounty.dc.html`): the two modes as cards with the prototype's hints. */
const MODES: { value: BountyMode; label: string; hint: string }[] = [
  { value: 'human', label: '真人核实', hint: '适合需要实地或采访的问题' },
  { value: 'ai', label: 'UTrust AI', hint: '适合可公开检索的问题' },
];

function check(message: string | null): Promise<void> {
  return message ? Promise.reject(new Error(message)) : Promise.resolve();
}

/** E1: the server's 409 `INSUFFICIENT_BALANCE` carries `details {required, available}`. */
function insufficientText(error: unknown): string | null {
  if (!isApiError(error) || error.code !== 'INSUFFICIENT_BALANCE') return null;
  const d = error.details as { required?: unknown; available?: unknown } | undefined;
  if (typeof d?.required === 'number' && typeof d.available === 'number')
    return `余额不足：需要 ${d.required} 积分，可用 ${d.available} 积分`;
  return null;
}

/**
 * The mode cards: native radios with one `name`, so the arrow keys move between them, inside an element with role
 * `radiogroup` named 「谁来核实」 (antd's Radio.Group passes no `role` through), so screen readers announce one
 * choice of two.
 */
function ModePicker({ value, onChange }: { value?: BountyMode; onChange?: (v: BountyMode) => void }) {
  const { token } = theme.useToken();
  return (
    <div role="radiogroup" aria-label="谁来核实">
      <Radio.Group
        name="mode"
        value={value}
        onChange={(e) => onChange?.(e.target.value as BountyMode)}
        style={{ display: 'flex', gap: 12, width: '100%' }}
        data-testid="mode-picker"
      >
        {MODES.map((m) => {
          const on = value === m.value;
          return (
            <Radio.Button
              key={m.value}
              value={m.value}
              style={{
                flex: 1,
                height: 'auto',
                padding: '10px 14px',
                lineHeight: 1.6,
                borderRadius: 8,
                borderWidth: 2,
                borderColor: on ? token.colorPrimary : token.colorBorder,
                background: on ? token.colorPrimaryBg : token.colorBgContainer,
                color: token.colorText,
              }}
            >
              <b>{m.label}</b>
              <br />
              <span style={{ color: token.colorTextSecondary }}>{m.hint}</span>
            </Radio.Button>
          );
        })}
      </Radio.Group>
    </div>
  );
}

/**
 * 发布之后 (prototype `Bounty.dc.html`), in the words of the PRD (FR-BT-2 to FR-BT-9, CI-022). The fee and the
 * hold percent are shown only once the wallet answered with them (or without `bounty_fees`, the defaults), as the
 * cost line does. The prototype's "the investigating taker gets a share when nobody can prove it" is not in the
 * PRD: CI-C-012. Publication is the one line of CI-C-012 (3) (FR-BT-9, B10): conclusion and key sources at once,
 * the full report 30 days later.
 */
function AfterPublish({ fees, mode }: { fees: BountyFees | null; mode: BountyMode }) {
  const { token } = theme.useToken();
  return (
    <aside
      data-testid="after-publish"
      style={{
        background: token.colorFillAlter,
        borderRadius: 10,
        padding: 20,
        display: 'flex',
        flexDirection: 'column',
        gap: 12,
      }}
    >
      <Typography.Text strong>发布之后</Typography.Text>
      <span>1. 接单人提交证据（选 UTrust AI 时只有 UTrust AI 能接单）</span>
      <span>2. AI 初审，不合格最多退回 2 次</span>
      <span>3. 你验收；48 小时未处理视为通过</span>
      {/* A UTrust AI bounty cannot go to arbitration (state machine B13, PRD §6): a rejection refunds it (B12). */}
      <span>
        {mode === 'human'
          ? '4. 验收不通过时，接单人可以接受结果或申请仲裁'
          : '4. 验收不通过时，赏金退回给你（UTrust AI 核实不进入仲裁）'}
      </span>
      <span>
        {fees
          ? `每次发布收 ${fees.publish_fee} 积分发布费，无论悬赏结果如何都不退还。`
          : '每次发布收发布费，无论悬赏结果如何都不退还。'}
      </span>
      <span>无人接单或截止前没有提交证据时，赏金退还给你。</span>
      <span>
        {`真人核实另冻结${fees ? `赏金的 ${fees.compensation_percent}% ` : '赏金的一部分'}作补偿金，悬赏结束时解冻；只有仲裁判你败诉且双方未接受调解时，用来补偿接单人和仲裁员。`}
      </span>
      <span>完整报告在悬赏完成 30 天后公开，在那之前只有你和接单人能看。</span>
    </aside>
  );
}

/** Without `?claim_id=`: find an existing claim by keyword, or go and create one (spec 13.4 说法). */
function ClaimPicker({ onPick }: { onPick: (id: string) => void }) {
  const [q, setQ] = useState('');
  const result = useQuery({
    queryKey: ['claims', 'search', q, 1],
    queryFn: () => unwrap(api.GET('/api/v1/claims', { params: { query: { q, page: 1, page_size: 10 } } })),
    enabled: q.length > 0,
  });
  const items = (result.data?.items ?? []).filter((c) => c.status === 'normal');
  return (
    <Space direction="vertical" style={{ width: '100%' }} data-testid="claim-picker">
      <Typography.Text type="secondary">先选要核实的说法：</Typography.Text>
      <Input.Search
        placeholder="搜索要悬赏核实的说法"
        enterButton="搜索"
        maxLength={MAX_KEYWORD_LENGTH}
        onSearch={(v) => setQ(firstChars(v.trim(), MAX_KEYWORD_LENGTH))}
      />
      {q && result.isPending && <Spin />}
      {q && result.isLoadingError && (
        <QueryError error={result.error} onRetry={() => void result.refetch()} />
      )}
      {q && <RefetchError query={result} />}
      {q && result.isSuccess && items.length === 0 && (
        <Typography.Text type="secondary">没有找到相关说法</Typography.Text>
      )}
      {items.length > 0 && (
        <List
          size="small"
          dataSource={items}
          rowKey="id"
          renderItem={(c) => (
            <List.Item
              actions={[
                <Button key="pick" size="small" onClick={() => onPick(c.id)}>
                  选择
                </Button>,
              ]}
            >
              <Space wrap>
                <Typography.Text>{c.title}</Typography.Text>
                <Tag>{DOMAIN_LABEL[c.domain]}</Tag>
                <Typography.Text type="secondary">{verdictText(c)}</Typography.Text>
              </Space>
            </List.Item>
          )}
        />
      )}
      <Typography.Text type="secondary">
        没有合适的说法？<Link to="/claims/new">先发起核实</Link>，再从说法页发悬赏。
      </Typography.Text>
    </Space>
  );
}

/**
 * Route `/bounties/new` (FR-BT-1, login only), 发起悬赏 laid out as the prototype `Bounty.dc.html`: the heading
 * 「发起悬赏核实」, the claim line, 验收标准, 谁来核实 as two cards, 悬赏积分 and 截止时间 side by side, the pledge
 * checkbox, the button 「冻结 N 积分并发布（另收 F 积分发布费）」, and the column 「发布之后」. The claim comes from
 * `?claim_id=` (the claim page's 「发悬赏」) or is picked here. Fields (spec 13.4): acceptance criteria 10 to 500
 * characters, reward 10 to 10000 integer points (E45), deadline 24 hours to 30 days ahead, default 72 hours, in
 * Beijing time (E46, CI-C-004 (3)), mode human (default) or UTrust AI, optional reputation threshold 0 to 100
 * (empty → the server's tier for the reward; not in the prototype, kept because the contract has it).
 * The prototype's 「你想查清什么」 is not built: `CreateBountyRequest` has no such field (CI-C-012).
 *
 * The cost shown is reward + the publish fee + the compensation hold floor(reward × percent / 100) for a human
 * bounty (CI-022), with the fee and the percent from `Wallet.bounty_fees` (CI-C-004 (4); 1 and 20 when a server
 * does not send it), against the current available points; the button names what is frozen (reward + hold) and the
 * fee apart. If it does not fit, a warning says so but the form can still be sent, because the balance may change
 * before the request arrives. The server decides E1: 409 `INSUFFICIENT_BALANCE` shows its numbers (E1, E48: two
 * publishes racing for one balance), 429 `DAILY_PUBLISH_LIMIT` its message (E47). One `Idempotency-Key` per
 * content; the button is disabled until the answer, so a double click publishes once. Records
 * `bounty_form_opened` with the entry (`?from=`).
 */
export default function BountyPublishPage() {
  const [params, setParams] = useSearchParams();
  const claimId = params.get('claim_id');
  const navigate = useNavigate();
  const qc = useQueryClient();
  const keys = useIntentKey();
  const [form] = Form.useForm<PublishForm>();
  const [alert, setAlert] = useState<{ text: string; topup?: boolean } | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const inFlight = useRef(false);
  const [initialDeadline] = useState(() => toBeijingInput(new Date(Date.now() + DEADLINE_DEFAULT_MS)));

  const from = params.get('from');
  useEffect(() => {
    track('bounty_form_opened', { entry: from && /^[a-z_]{1,32}$/.test(from) ? from : 'direct' });
    // Once per visit of the page.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const claim = useQuery({
    queryKey: ['claims', claimId, 'detail'],
    queryFn: () => unwrap(api.GET('/api/v1/claims/{claim_id}', { params: { path: { claim_id: claimId! } } })),
    enabled: claimId !== null,
  });
  // Always read the balance fresh here: a top-up in another tab must show at once (no 30 s cache).
  const wallet = useQuery({
    queryKey: ['wallet'],
    queryFn: () => unwrap(api.GET('/api/v1/wallet')),
    staleTime: 0,
  });

  const reward = Form.useWatch('reward', form);
  const mode = Form.useWatch('mode', form) ?? 'human';
  const rewardOk = typeof reward === 'number' && rewardError(reward) === null;
  // The fee and the hold percentage come from the server (`Wallet.bounty_fees`, CI-C-004 (4)); a server without
  // the field gets the defaults. No cost is shown before the wallet answered, so the defaults never stand in for
  // numbers the server has not sent yet (or could not send).
  const fees = wallet.data?.bounty_fees ?? DEFAULT_BOUNTY_FEES;
  const cost = rewardOk && wallet.data ? publishCost(reward, mode, fees) : null;
  const available = wallet.data?.available;
  // E1 is decided by the server: the balance may change before the request arrives (a top-up, another publish,
  // E48) and the parameters may change too. So a cost above the balance is a warning, never a block.
  const short = cost !== null && available !== undefined && cost.total > available;

  const onFinish = async (v: PublishForm) => {
    if (inFlight.current || !claimId) return;
    setAlert(null);
    const deadline = fromBeijingInput(v.deadline);
    const dErr = deadlineError(deadline, Date.now());
    if (dErr) {
      form.setFields([{ name: 'deadline', errors: [dErr] }]);
      return;
    }
    inFlight.current = true;
    setSubmitting(true);
    const body: CreateBountyRequest = {
      claim_id: claimId,
      reward: v.reward!,
      acceptance_criteria: (v.acceptance_criteria ?? '').trim(),
      deadline: deadline!.toISOString(),
      mode: v.mode ?? 'human',
      ...(typeof v.min_reputation === 'number' ? { min_reputation: v.min_reputation } : {}),
    };
    try {
      const { data, error, response } = await api.POST('/api/v1/bounties', {
        params: { header: { 'Idempotency-Key': keys.keyFor(body) } },
        body,
      });
      if (data) {
        keys.done();
        void qc.invalidateQueries({ queryKey: ['wallet'] });
        void qc.invalidateQueries({ queryKey: ['bounties'] });
        navigate(`/bounties/${data.bounty.id}`, { replace: true });
        return;
      }
      const e = toUiError(error, response);
      const short = insufficientText(error);
      if (short) {
        setAlert({ text: short, topup: true });
        void qc.invalidateQueries({ queryKey: ['wallet'] });
        return;
      }
      const rest = applyFieldErrors(form, e, FIELDS);
      if (rest) setAlert({ text: rest });
      if (e.code === 'CLAIM_FOLDED') void qc.invalidateQueries({ queryKey: ['claims', claimId, 'detail'] });
      // 403 ACCOUNT_FROZEN (CI-A-037 (7)): the message is shown above; the wallet re-reads frozen_by_reconcile.
      if (e.code === 'ACCOUNT_FROZEN') void qc.invalidateQueries({ queryKey: ['wallet'] });
    } catch {
      setAlert({ text: networkError().message });
    } finally {
      inFlight.current = false;
      setSubmitting(false);
    }
  };

  const heading = (
    <Typography.Title level={1} style={{ margin: 0, fontSize: 28 }}>
      发起悬赏核实
    </Typography.Title>
  );

  if (!claimId) {
    return (
      <Space direction="vertical" size={18} style={{ width: '100%', maxWidth: 720 }}>
        {heading}
        <ClaimPicker
          onPick={(id) => setParams({ claim_id: id, ...(from ? { from } : {}) }, { replace: true })}
        />
      </Space>
    );
  }
  if (claim.isPending) return <Spin />;
  if (claim.isError && asUiError(claim.error).code === 'NOT_FOUND')
    return <Alert type="error" showIcon message="说法不存在" data-testid="claim-missing" />;
  // CI-C-020: a failed later read keeps the form (and what is typed in it), with the bar above it.
  if (claim.isLoadingError) return <QueryError error={claim.error} onRetry={() => void claim.refetch()} />;
  const c = claim.data.claim;
  if (c.status === 'folded') {
    return <Alert type="warning" showIcon message="该说法已折叠，不能发悬赏" data-testid="claim-folded" />;
  }

  // The input works in whole minutes: round the earliest allowed value up, so the browser's minimum passes E46.
  const minNow = toBeijingInput(new Date(Math.ceil((Date.now() + DEADLINE_MIN_MS) / 60_000) * 60_000));
  const maxNow = toBeijingInput(new Date(Date.now() + DEADLINE_MAX_MS));

  return (
    <Row gutter={[48, 24]}>
      <Col xs={24} lg={16} style={{ minWidth: 0 }}>
        <Space direction="vertical" size={18} style={{ width: '100%' }}>
          <RefetchError query={claim} />
          {heading}
          <Typography.Text type="secondary" data-testid="publish-claim">
            关联说法：<Link to={`/claims/${c.id}`}>{c.title}</Link> <Tag>{DOMAIN_LABEL[c.domain]}</Tag>
          </Typography.Text>
          <Form<PublishForm>
            form={form}
            layout="vertical"
            requiredMark={false}
            data-testid="publish-form"
            initialValues={{ mode: 'human', deadline: initialDeadline, agree: false }}
            onFinish={(v) => void onFinish(v)}
            onValuesChange={() => setAlert(null)}
          >
            <Form.Item
              label={<b>验收标准</b>}
              name="acceptance_criteria"
              rules={[
                {
                  validator: (_, v: string | undefined) => {
                    const n = charLength((v ?? '').trim());
                    return check(
                      n < CRITERIA_MIN || n > CRITERIA_MAX
                        ? `验收标准需要 ${CRITERIA_MIN} 到 ${CRITERIA_MAX} 个字`
                        : null,
                    );
                  },
                },
              ]}
            >
              <Input.TextArea
                autoSize={{ minRows: 4 }}
                maxLength={CRITERIA_MAX}
                showCount
                aria-label="验收标准"
                placeholder="例如：需要供水单位的公告或热线记录，附原始链接。AI 初审和你验收都按它判断"
              />
            </Form.Item>
            <Form.Item label={<b>谁来核实</b>} name="mode">
              <ModePicker />
            </Form.Item>
            <Row gutter={16}>
              <Col xs={24} sm={12}>
                <Form.Item
                  label={<b>悬赏积分</b>}
                  name="reward"
                  rules={[{ validator: (_, v: number | null | undefined) => check(rewardError(v)) }]}
                >
                  {/* No min, max or precision: InputNumber would silently change the value on blur; the rule refuses it (E45). */}
                  <InputNumber
                    style={{ width: '100%' }}
                    size="large"
                    aria-label="悬赏积分"
                    placeholder="10 到 10000"
                  />
                </Form.Item>
              </Col>
              <Col xs={24} sm={12}>
                <Form.Item
                  label={<b>截止时间</b>}
                  name="deadline"
                  extra="按北京时间填写；发布后 24 小时到 30 天之间；发布后不能修改"
                  rules={[
                    {
                      validator: (_, v: string | undefined) =>
                        check(deadlineError(fromBeijingInput(v), Date.now())),
                    },
                  ]}
                >
                  <Input type="datetime-local" size="large" min={minNow} max={maxNow} aria-label="截止时间" />
                </Form.Item>
              </Col>
            </Row>
            <Form.Item
              label={<b>接单信誉门槛（可选）</b>}
              name="min_reputation"
              extra="0 到 100，按说法所在领域的信誉计算"
              rules={[
                {
                  validator: (_, v: number | null | undefined) =>
                    check(
                      v === null || v === undefined || (Number.isInteger(v) && v >= 0 && v <= 100)
                        ? null
                        : '信誉门槛须为 0 到 100 之间的整数',
                    ),
                },
              ]}
            >
              <InputNumber
                style={{ width: 240 }}
                aria-label="接单信誉门槛"
                placeholder={`不填按赏金分档：${defaultMinReputation(rewardOk ? reward : 0)}`}
              />
            </Form.Item>

            <div data-testid="publish-cost" style={{ marginBottom: 16 }}>
              {cost ? (
                <Space direction="vertical" size={2}>
                  <Typography.Text>
                    {mode === 'human'
                      ? `赏金 ${cost.reward} + 发布费 ${cost.fee} + 补偿金 ${cost.hold} = ${cost.total} 积分`
                      : `赏金 ${cost.reward} + 发布费 ${cost.fee} = ${cost.total} 积分`}
                  </Typography.Text>
                  <Typography.Text type="secondary">
                    {mode === 'human'
                      ? `赏金和补偿金（赏金的 ${fees.compensation_percent}%）发布时冻结，悬赏结束后结算或解冻；发布费不退。`
                      : '赏金发布时冻结，悬赏结束后结算或退回；发布费不退。'}
                  </Typography.Text>
                </Space>
              ) : (
                <Typography.Text type="secondary">
                  {wallet.data ? '填写悬赏积分后显示需要的积分' : '读取积分和费率后显示需要的积分'}
                </Typography.Text>
              )}
              <div>
                {/* CI-C-020: a failed later read keeps the balance line, with the bar above it. */}
                <RefetchError query={wallet} />
                {wallet.isLoadingError ? (
                  <QueryError error={wallet.error} onRetry={() => void wallet.refetch()} />
                ) : (
                  <Typography.Text data-testid="available-points">
                    {available === undefined ? '可用积分读取中' : `可用积分 ${available}`}
                  </Typography.Text>
                )}{' '}
                <Link to="/wallet/topup">充值</Link>
              </div>
              {short && (
                <Typography.Text type="warning" data-testid="balance-warning">
                  {`余额可能不足：需要 ${cost!.total} 积分，可用 ${available} 积分`}
                </Typography.Text>
              )}
            </div>

            <Form.Item
              name="agree"
              valuePropName="checked"
              rules={[{ validator: (_, v: boolean | undefined) => check(v ? null : AGREE_MESSAGE) }]}
            >
              <Checkbox data-testid="publish-agree">不涉及人肉搜索或他人隐私，遵守社区规则</Checkbox>
            </Form.Item>
            <Button
              type="primary"
              htmlType="submit"
              size="large"
              block
              loading={submitting}
              style={{ height: 48, fontWeight: 700 }}
            >
              {cost
                ? `冻结 ${cost.reward + cost.hold} 积分并发布（另收 ${cost.fee} 积分发布费）`
                : '冻结积分并发布'}
            </Button>
            {alert && (
              <Alert
                type="error"
                showIcon
                role="alert"
                data-testid="publish-alert"
                style={{ marginTop: 12 }}
                message={alert.text}
                action={alert.topup ? <Link to="/wallet/topup">去充值</Link> : undefined}
              />
            )}
          </Form>
        </Space>
      </Col>
      <Col xs={24} lg={8}>
        <AfterPublish fees={wallet.data ? fees : null} mode={mode} />
      </Col>
    </Row>
  );
}
