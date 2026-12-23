import {
  Alert,
  Button,
  Card,
  Descriptions,
  Form,
  Input,
  InputNumber,
  List,
  Radio,
  Space,
  Spin,
  Tag,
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
import { QueryError } from '../components/QueryError';
import { MODE_LABEL } from '../lib/bountyLabels';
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
}

/** Server field names (`VALIDATION_FAILED` `details.fields`) that have a field in this form. */
const FIELDS = ['acceptance_criteria', 'reward', 'deadline', 'mode', 'min_reputation'] as const;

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
      <Input.Search
        placeholder="搜索要悬赏核实的说法"
        enterButton="搜索"
        maxLength={MAX_KEYWORD_LENGTH}
        onSearch={(v) => setQ(firstChars(v.trim(), MAX_KEYWORD_LENGTH))}
      />
      {q && result.isPending && <Spin />}
      {q && result.isError && <QueryError error={result.error} />}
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
 * Route `/bounties/new` (FR-BT-1, login only). The claim comes from `?claim_id=` (the claim page's 「发悬赏」) or is
 * picked here. Fields (spec 13.4): acceptance criteria 10 to 500 characters, reward 10 to 10000 integer points
 * (E45), deadline 24 hours to 30 days ahead, default 72 hours (E46), mode human (default) or UTrust AI, optional
 * reputation threshold 0 to 100 (empty → the server's tier for the reward).
 *
 * The cost shown is reward + the publish fee + the compensation hold floor(reward × percent / 100) for a human
 * bounty (CI-022), with the fee and the percent from `Wallet.bounty_fees` (CI-C-004 (4); 1 and 20 when a server
 * does not send it), against the current available points; if it does not fit, a warning says so but the form
 * can still be sent, because the balance may change before the request arrives. The server decides E1:
 * 409 `INSUFFICIENT_BALANCE` shows its numbers (E1, E48: two publishes racing for one balance),
 * 429 `DAILY_PUBLISH_LIMIT` its message (E47). One `Idempotency-Key` per content; the button is disabled until
 * the answer, so a double click publishes once. Records `bounty_form_opened` with the entry (`?from=`).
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
    } catch {
      setAlert({ text: networkError().message });
    } finally {
      inFlight.current = false;
      setSubmitting(false);
    }
  };

  if (!claimId) {
    return (
      <Card title="发布悬赏" style={{ maxWidth: 720, margin: '0 auto' }}>
        <ClaimPicker
          onPick={(id) => setParams({ claim_id: id, ...(from ? { from } : {}) }, { replace: true })}
        />
      </Card>
    );
  }
  if (claim.isPending) return <Spin />;
  if (claim.isError) {
    if (asUiError(claim.error).code === 'NOT_FOUND')
      return <Alert type="error" showIcon message="说法不存在" data-testid="claim-missing" />;
    return <QueryError error={claim.error} onRetry={() => void claim.refetch()} />;
  }
  const c = claim.data.claim;
  if (c.status === 'folded') {
    return <Alert type="warning" showIcon message="该说法已折叠，不能发悬赏" data-testid="claim-folded" />;
  }

  // The input works in whole minutes: round the earliest allowed value up, so the browser's minimum passes E46.
  const minNow = toBeijingInput(new Date(Math.ceil((Date.now() + DEADLINE_MIN_MS) / 60_000) * 60_000));
  const maxNow = toBeijingInput(new Date(Date.now() + DEADLINE_MAX_MS));

  return (
    <Card title="发布悬赏" style={{ maxWidth: 720, margin: '0 auto' }}>
      <Descriptions column={1} size="small" style={{ marginBottom: 16 }}>
        <Descriptions.Item label="说法">
          <Space wrap>
            <Link to={`/claims/${c.id}`}>{c.title}</Link>
            <Tag>{DOMAIN_LABEL[c.domain]}</Tag>
          </Space>
        </Descriptions.Item>
      </Descriptions>
      <Form<PublishForm>
        form={form}
        layout="vertical"
        data-testid="publish-form"
        initialValues={{ mode: 'human', deadline: initialDeadline }}
        onFinish={(v) => void onFinish(v)}
        onValuesChange={() => setAlert(null)}
      >
        <Form.Item
          label="验收标准"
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
            autoSize={{ minRows: 3 }}
            maxLength={CRITERIA_MAX}
            showCount
            placeholder="写清接单人要交付什么，AI 初审和你验收都按它判断"
          />
        </Form.Item>
        <Form.Item label="核实方" name="mode">
          <Radio.Group>
            <Radio value="human">{MODE_LABEL.human}</Radio>
            <Radio value="ai">{MODE_LABEL.ai}</Radio>
          </Radio.Group>
        </Form.Item>
        <Form.Item
          label="赏金（积分）"
          name="reward"
          rules={[{ validator: (_, v: number | null | undefined) => check(rewardError(v)) }]}
        >
          {/* No min, max or precision: InputNumber would silently change the value on blur; the rule refuses it (E45). */}
          <InputNumber style={{ width: 200 }} aria-label="赏金" />
        </Form.Item>
        <Form.Item
          label="截止时间"
          name="deadline"
          extra="按北京时间填写；发布后 24 小时到 30 天之间；发布后不能修改"
          rules={[
            {
              validator: (_, v: string | undefined) => check(deadlineError(fromBeijingInput(v), Date.now())),
            },
          ]}
        >
          <Input
            type="datetime-local"
            min={minNow}
            max={maxNow}
            aria-label="截止时间"
            style={{ width: 240 }}
          />
        </Form.Item>
        <Form.Item
          label="接单信誉门槛（可选）"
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
            style={{ width: 200 }}
            aria-label="接单信誉门槛"
            placeholder={`不填按赏金分档：${defaultMinReputation(rewardOk ? reward : 0)}`}
          />
        </Form.Item>

        <Card size="small" style={{ marginBottom: 16 }} data-testid="publish-cost">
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
              {wallet.data ? '填写赏金后显示需要的积分' : '读取积分和费率后显示需要的积分'}
            </Typography.Text>
          )}
          <div>
            {wallet.isError ? (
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
        </Card>

        {alert && (
          <Alert
            type="error"
            showIcon
            data-testid="publish-alert"
            style={{ marginBottom: 16 }}
            message={alert.text}
            action={alert.topup ? <Link to="/wallet/topup">去充值</Link> : undefined}
          />
        )}
        <Button type="primary" htmlType="submit" loading={submitting}>
          发布
        </Button>
        <Typography.Paragraph type="secondary" style={{ marginTop: 8, marginBottom: 0 }}>
          截止时间按北京时间填写，悬赏页面上的时间也按北京时间显示。
        </Typography.Paragraph>
      </Form>
    </Card>
  );
}
