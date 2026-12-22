import { Alert, Button, Form, Input, Space } from 'antd';
import { useQueryClient } from '@tanstack/react-query';
import { useRef, useState } from 'react';
import { api } from '../../api/client';
import { networkError, toUiError } from '../../api/errors';
import { applyFieldErrors } from '../../auth/formErrors';
import { useRequireLogin, useSession } from '../../auth/useSession';
import { COMMENT_BODY_MAX, commentBodyError } from '../../lib/evidenceRules';
import { useIntentKey } from '../../lib/intentKey';

const FIELDS = ['body'] as const;

/**
 * Write a comment (spec 13.2 评论: 1 to 500 characters, plain text). Comments are separate from evidence, in the
 * data and on the page (FR-CL-5). The same text keeps the same `Idempotency-Key` until it is posted, so a retry
 * never posts it twice. A guest sees the button only, which opens the login prompt (trigger `comment`).
 */
export function CommentForm({ claimId, allowed }: { claimId: string; allowed: boolean }) {
  const { status } = useSession();
  const guard = useRequireLogin();
  const qc = useQueryClient();
  const keys = useIntentKey();
  const [form] = Form.useForm<{ body?: string }>();
  const [submitting, setSubmitting] = useState(false);
  const [alert, setAlert] = useState<string | null>(null);
  /** Set synchronously on submit, so a second submit while one is in flight sends nothing. */
  const inFlight = useRef(false);

  if (status !== 'user') {
    // While the session is restoring the button is disabled: no login prompt for a user about to be known.
    return (
      <Button disabled={status === 'loading'} onClick={() => guard('comment', () => undefined)}>
        发表评论
      </Button>
    );
  }
  if (!allowed) return null;

  const onFinish = async (v: { body?: string }) => {
    if (inFlight.current) return;
    inFlight.current = true;
    setAlert(null);
    setSubmitting(true);
    const body = { body: (v.body ?? '').trim() };
    try {
      const { data, error, response } = await api.POST('/api/v1/claims/{claim_id}/comments', {
        params: { path: { claim_id: claimId }, header: { 'Idempotency-Key': keys.keyFor(body) } },
        body,
      });
      if (data) {
        keys.done();
        form.resetFields();
        void qc.invalidateQueries({ queryKey: ['claims', claimId] });
        return;
      }
      const e = toUiError(error, response);
      setAlert(applyFieldErrors(form, e, FIELDS));
      if (e.code === 'CLAIM_FOLDED') void qc.invalidateQueries({ queryKey: ['claims', claimId, 'detail'] });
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
      data-testid="comment-form"
      onFinish={(v) => void onFinish(v)}
      onValuesChange={() => setAlert(null)}
    >
      <Form.Item
        name="body"
        rules={[
          {
            validator: (_, v: string | undefined) => {
              const m = commentBodyError(v);
              return m ? Promise.reject(new Error(m)) : Promise.resolve();
            },
          },
        ]}
      >
        <Input.TextArea
          autoSize={{ minRows: 2 }}
          maxLength={COMMENT_BODY_MAX}
          showCount
          placeholder="说说你的看法（证据请用上方的「提交证据」）"
          aria-label="评论内容"
        />
      </Form.Item>
      {alert && (
        <Alert
          type="error"
          showIcon
          message={alert}
          data-testid="comment-alert"
          style={{ marginBottom: 16 }}
        />
      )}
      <Space>
        <Button type="primary" htmlType="submit" loading={submitting}>
          发表评论
        </Button>
      </Space>
    </Form>
  );
}
