import { useRef, useState } from 'react';
import { Alert, Button, Form, Input, Space, Typography } from 'antd';
import { useQueryClient } from '@tanstack/react-query';
import { api } from '../../api/client';
import { networkError, toUiError } from '../../api/errors';
import type { components } from '../../api/schema';
import { applyFieldErrors } from '../../auth/formErrors';
import { useIntentKey } from '../../lib/intentKey';
import { APPEAL_REASON_MAX, APPEAL_REASON_MIN, MY_TICKETS_KEY, lengthError } from '../../lib/moderation';

type AppealRequest = components['schemas']['AppealRequest'];
type TicketView = components['schemas']['TicketView'];

export const MSG_APPEAL_CLOSED = '此处理已不能再申诉（已申诉或已超过 7 天），申诉工单见「我的工单」列表';
export const APPEAL_RULE =
  '结果发出后 7 天内可以申诉一次，由没参与原处理的审核员复核；申诉期间原处理保持不变。';

const FIELDS = ['reason'] as const;

/**
 * FR-MD-5 on one ticket of 我的工单: 「申诉」 while the server says `can_appeal` (it applies the 7 days and the one
 * appeal, E21), then the reason (10 to 1000 characters) sent with `createAppeal` and an `Idempotency-Key` per intent.
 * After a 201 the list is read again, so 「申诉」 leaves this ticket and the appeal ticket appears; the message stays.
 * A refusal (`APPEAL_NOT_ALLOWED`, E21) shows the server's message and also reads the list again. Who reviews the
 * appeal (not the original handler, E22) is the server's rule; the page only says it.
 */
export function AppealBox({ t, open: openAtStart = false }: { t: TicketView; open?: boolean }) {
  const [form] = Form.useForm<{ reason?: string }>();
  const keys = useIntentKey();
  const qc = useQueryClient();
  const [open, setOpen] = useState(openAtStart && t.can_appeal);
  const [submitting, setSubmitting] = useState(false);
  const [alert, setAlert] = useState<string | null>(null);
  const [sent, setSent] = useState<TicketView | null>(null);
  const inFlight = useRef(false);

  if (sent) {
    return (
      <Alert
        type="success"
        showIcon
        data-testid="appeal-sent"
        message={`申诉已提交，编号 ${sent.id}`}
        description="由没参与原处理的审核员复核，进度见「我的工单」。"
      />
    );
  }
  if (!t.can_appeal) {
    // Closed while the form was open (an E21 refusal, an appeal that went through before a network error, or a
    // background refetch): say so instead of dropping the form without a word.
    if (!open && !alert) return null;
    return (
      <Alert
        type="info"
        showIcon
        data-testid="appeal-closed"
        message={MSG_APPEAL_CLOSED}
        description={alert}
      />
    );
  }
  if (!open) {
    return (
      <div>
        <Button onClick={() => setOpen(true)} data-testid="appeal-open">
          申诉
        </Button>
      </div>
    );
  }

  const onFinish = async (v: { reason?: string }) => {
    if (inFlight.current) return;
    inFlight.current = true;
    setAlert(null);
    setSubmitting(true);
    const body: AppealRequest = { ticket_id: t.id, reason: (v.reason ?? '').trim() };
    try {
      const { data, error, response } = await api.POST('/api/v1/appeals', {
        params: { header: { 'Idempotency-Key': keys.keyFor(body) } },
        body,
      });
      if (data) {
        keys.done();
        setSent(data);
        void qc.invalidateQueries({ queryKey: MY_TICKETS_KEY });
        return;
      }
      const e = toUiError(error, response);
      // E21: past the 7 days or already appealed; the list is read again so 「申诉」 goes away.
      if (e.code === 'APPEAL_NOT_ALLOWED') void qc.invalidateQueries({ queryKey: MY_TICKETS_KEY });
      setAlert(applyFieldErrors(form, e, FIELDS));
    } catch {
      setAlert(networkError().message);
    } finally {
      inFlight.current = false;
      setSubmitting(false);
    }
  };

  return (
    <Form
      form={form}
      layout="vertical"
      data-testid="appeal-form"
      onFinish={(v) => void onFinish(v)}
      onValuesChange={() => setAlert(null)}
    >
      <Typography.Paragraph type="secondary" style={{ marginBottom: 8 }}>
        {APPEAL_RULE}
      </Typography.Paragraph>
      <Form.Item
        label="申诉理由"
        name="reason"
        rules={[
          {
            validator: (_, v: string | undefined) => {
              const m = lengthError(v, APPEAL_REASON_MIN, APPEAL_REASON_MAX, '申诉理由');
              return m ? Promise.reject(new Error(m)) : Promise.resolve();
            },
          },
        ]}
      >
        <Input.TextArea
          aria-label="申诉理由"
          autoSize={{ minRows: 3 }}
          maxLength={APPEAL_REASON_MAX}
          showCount
          placeholder="说明你认为处理有误的地方，至少 10 个字"
        />
      </Form.Item>
      {alert && (
        <Alert
          type="error"
          showIcon
          message={alert}
          data-testid="appeal-alert"
          style={{ marginBottom: 16 }}
        />
      )}
      <Space>
        <Button type="primary" htmlType="submit" loading={submitting}>
          提交申诉
        </Button>
        <Button
          onClick={() => {
            setOpen(false);
            setAlert(null);
          }}
          disabled={submitting}
        >
          取消
        </Button>
      </Space>
    </Form>
  );
}
