import { useRef, useState } from 'react';
import { Alert, Button, Card, Form, Input, Radio, Result, Space, Typography } from 'antd';
import { useQueryClient } from '@tanstack/react-query';
import { Link, useLocation, useNavigate, useSearchParams } from 'react-router-dom';
import { api } from '../api/client';
import { networkError, toUiError } from '../api/errors';
import type { components } from '../api/schema';
import { applyFieldErrors } from '../auth/formErrors';
import { TicketProgress } from '../components/moderation/TicketProgress';
import { charLength } from '../lib/claimRules';
import { useIntentKey } from '../lib/intentKey';
import {
  CATEGORIES,
  MSG_CATEGORY_REQUIRED,
  REPORT_DETAIL_MAX,
  TARGET_LABEL,
  MY_TICKETS_KEY,
  isReportTarget,
  type ReportCategory,
  type ReportState,
} from '../lib/moderation';

type ReportRequest = components['schemas']['ReportRequest'];
type TicketView = components['schemas']['TicketView'];

export const MSG_NO_TARGET = '请从要举报的内容旁边的「举报」进入';
export const MSG_REPORTED = '举报已提交';

interface Values {
  category?: ReportCategory;
  detail?: string;
}

const FIELDS = ['category', 'detail'] as const;
/** The box shows at most this many characters of the reported text. */
const TEXT_PREVIEW = 120;

/**
 * Route `/reports/new?type=…&id=…` (FR-MD-1, prototype `docs/prototype/Report.dc.html`): the target comes from
 * the entry next to it (the claim, an evidence item or an opinion on the claim page), so the page does not offer a
 * choice of target; 「违反了什么规章」 (`category`, required), 「具体说明」 (`detail`, optional as in the contract,
 * CI-C-021 (2)), sent with an `Idempotency-Key`. The reporter stays anonymous to the reported side, and a report on
 * a target that already has one is merged into that ticket (E16, done by the server): the page shows the ticket the
 * server answers with, its progress (FR-MD-3), and the way to the moderation centre.
 */
export default function ReportPage() {
  const [params] = useSearchParams();
  const loc = useLocation();
  // 返回: back in the site's history; opened directly (a new tab, a link, after login) there is none, so home
  const back = () => (loc.key === 'default' ? navigate('/') : navigate(-1));
  const navigate = useNavigate();
  const type = params.get('type');
  const id = params.get('id') ?? '';
  const text = ((loc.state as ReportState | null)?.text ?? '').trim();
  const [form] = Form.useForm<Values>();
  const keys = useIntentKey();
  const qc = useQueryClient();
  const [submitting, setSubmitting] = useState(false);
  const [alert, setAlert] = useState<string | null>(null);
  const [ticket, setTicket] = useState<TicketView | null>(null);
  const inFlight = useRef(false);

  if (!isReportTarget(type) || !id) {
    return (
      <div data-testid="report-no-target">
        <Result status="info" title="举报" subTitle={MSG_NO_TARGET} extra={<Link to="/">返回首页</Link>} />
      </div>
    );
  }

  const onFinish = async (v: Values) => {
    if (inFlight.current || !v.category) return;
    inFlight.current = true;
    setAlert(null);
    setSubmitting(true);
    const detail = (v.detail ?? '').trim();
    const body: ReportRequest = {
      target_type: type,
      target_id: id,
      category: v.category,
      ...(detail ? { detail } : {}),
    };
    try {
      const { data, error, response } = await api.POST('/api/v1/reports', {
        params: { header: { 'Idempotency-Key': keys.keyFor(body) } },
        body,
      });
      if (data) {
        keys.done();
        form.resetFields();
        setTicket(data);
        void qc.invalidateQueries({ queryKey: MY_TICKETS_KEY });
        return;
      }
      setAlert(applyFieldErrors(form, toUiError(error, response), FIELDS));
    } catch {
      setAlert(networkError().message);
    } finally {
      inFlight.current = false;
      setSubmitting(false);
    }
  };

  const preview =
    charLength(text) > TEXT_PREVIEW ? `${Array.from(text).slice(0, TEXT_PREVIEW).join('')}…` : text;

  return (
    <Space direction="vertical" size="middle" style={{ width: '100%' }}>
      <Space style={{ justifyContent: 'space-between', width: '100%' }}>
        <Typography.Title level={2} style={{ margin: 0 }}>
          举报
        </Typography.Title>
        <Button type="link" onClick={back}>
          返回
        </Button>
      </Space>
      <div style={{ display: 'flex', flexWrap: 'wrap', gap: 24, alignItems: 'flex-start' }}>
        <div style={{ flex: '2 1 480px', minWidth: 0 }}>
          {ticket ? (
            <Space direction="vertical" size="middle" style={{ width: '100%' }} data-testid="report-done">
              <Alert
                type="success"
                showIcon
                message={`${MSG_REPORTED}，编号 ${ticket.id}`}
                description="你可以随时在审核中心查看进度。同一内容的重复举报会合并成一张工单。"
              />
              <Card size="small" title="审核进度">
                <TicketProgress t={ticket} compact />
              </Card>
              <Space wrap>
                <Button type="primary" onClick={() => navigate('/tickets')}>
                  去审核中心查看进度
                </Button>
                <Button onClick={back}>返回</Button>
              </Space>
            </Space>
          ) : (
            <Form<Values>
              form={form}
              layout="vertical"
              data-testid="report-form"
              onFinish={(v) => void onFinish(v)}
              onValuesChange={() => setAlert(null)}
            >
              <Form.Item label="举报什么">
                <Card size="small" data-testid="report-target">
                  <Typography.Text strong>{TARGET_LABEL[type]}</Typography.Text>
                  {preview ? (
                    <Typography.Text style={{ whiteSpace: 'pre-wrap' }}>{`：${preview}`}</Typography.Text>
                  ) : null}
                </Card>
              </Form.Item>
              <Form.Item
                label="违反了什么规章"
                name="category"
                rules={[{ required: true, message: MSG_CATEGORY_REQUIRED }]}
              >
                <Radio.Group optionType="button" disabled={submitting}>
                  {CATEGORIES.map((c) => (
                    <Radio.Button key={c.value} value={c.value}>
                      {c.label}
                    </Radio.Button>
                  ))}
                </Radio.Group>
              </Form.Item>
              <Form.Item
                label="具体说明（选填）"
                name="detail"
                rules={[
                  {
                    validator: (_, v: string | undefined) =>
                      charLength((v ?? '').trim()) > REPORT_DETAIL_MAX
                        ? Promise.reject(new Error(`具体说明最长 ${REPORT_DETAIL_MAX} 个字`))
                        : Promise.resolve(),
                  },
                ]}
              >
                <Input.TextArea
                  aria-label="具体说明"
                  autoSize={{ minRows: 4 }}
                  maxLength={REPORT_DETAIL_MAX}
                  showCount
                  placeholder="指出违规的地方，便于审核员核对"
                />
              </Form.Item>
              {alert && (
                <Alert
                  type="error"
                  showIcon
                  message={alert}
                  data-testid="report-alert"
                  style={{ marginBottom: 16 }}
                />
              )}
              <Button type="primary" danger htmlType="submit" loading={submitting}>
                提交举报
              </Button>
            </Form>
          )}
        </div>
        <Space direction="vertical" size="middle" style={{ flex: '1 1 280px' }}>
          <Card size="small" title="举报须知">
            <Space direction="vertical" size={4}>
              <Typography.Text>
                只举报违反社区规章的内容，不同意某个结论请直接提交证据或投票。
              </Typography.Text>
              <Typography.Text>被举报方看不到举报人是谁。</Typography.Text>
              <Typography.Text>同一内容的重复举报会合并处理。</Typography.Text>
              <Typography.Text>
                内容经审核认定违规后，会被折叠并扣核实信誉；情节严重（泄露隐私、违法）的才会删除。
              </Typography.Text>
            </Space>
          </Card>
          <Card size="small" title="举报之后">
            <Space direction="vertical" size={4}>
              <Typography.Text>1. AI 初筛：判断可能违反哪条规章</Typography.Text>
              <Typography.Text>2. 审核员复核：由人决定怎么处理</Typography.Text>
              <Typography.Text>3. 通知你结果；被处理的一方可以申诉</Typography.Text>
            </Space>
          </Card>
        </Space>
      </div>
    </Space>
  );
}
