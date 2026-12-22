import { Alert, Button, Form, Input, Radio, Space, Typography, Upload, type UploadFile } from 'antd';
import { useQueryClient } from '@tanstack/react-query';
import { useRef, useState } from 'react';
import { api } from '../../api/client';
import { networkError, toUiError } from '../../api/errors';
import { asUiError } from '../../api/query';
import type { components } from '../../api/schema';
import { applyFieldErrors } from '../../auth/formErrors';
import { useRequireLogin, useSession } from '../../auth/useSession';
import {
  EVIDENCE_BODY_MAX,
  MATERIAL_MAX_COUNT,
  MATERIAL_MIMES,
  SOURCE_REQUIRED_MESSAGE,
  evidenceBodyError,
  evidenceSourceError,
  materialFileError,
  sourceUrlValue,
} from '../../lib/evidenceRules';
import { useIntentKey } from '../../lib/intentKey';
import { uploadMaterial } from '../../lib/upload';

type CreateEvidenceRequest = components['schemas']['CreateEvidenceRequest'];

interface EvidenceFormValues {
  stance?: 'support' | 'refute';
  body?: string;
  source_url?: string;
  material_keys?: UploadFile[];
}

/** Server field names (`VALIDATION_FAILED` `details.fields`) that have a field in this form. */
const FIELDS = ['stance', 'body', 'source_url', 'material_keys'] as const;

/**
 * Submit evidence (FR-CL-5, spec 13.2): stance, a plain-text explanation and a source, which is a http(s) link or
 * up to 5 materials (image or PDF, 10 MB each), at least one of the two. A missing or non-http(s) source is
 * refused next to the source field before anything is sent (E31); the link is never fetched (E32).
 *
 * Materials are uploaded when the form is submitted: `presignUpload`, then a PUT to the object store. An uploaded
 * file keeps its `object_key`, so a retry does not upload it again, and the same content keeps the same
 * `Idempotency-Key`: a retry never creates the evidence twice. A guest gets the login prompt (FR-AC-8).
 */
export function EvidenceForm({ claimId, allowed }: { claimId: string; allowed: boolean }) {
  const { status } = useSession();
  const guard = useRequireLogin();
  const qc = useQueryClient();
  const keys = useIntentKey();
  const [form] = Form.useForm<EvidenceFormValues>();
  const [open, setOpen] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [alert, setAlert] = useState<string | null>(null);
  const [done, setDone] = useState(false);
  /** `UploadFile.uid` → `object_key` of a file already uploaded. */
  const uploaded = useRef(new Map<string, string>());
  /** Set synchronously on submit: Enter in a field submits too, and the button's `loading` does not stop that. */
  const inFlight = useRef(false);

  const guest = status === 'guest';
  const restoring = status === 'loading';
  if (!guest && !restoring && !allowed) return null;

  if (!open) {
    return (
      <Space direction="vertical" style={{ width: '100%' }}>
        {done && <Alert type="success" showIcon message="证据已提交" data-testid="evidence-done" />}
        <Button
          type="primary"
          disabled={restoring}
          onClick={() =>
            guard('evidence', () => {
              setDone(false);
              setOpen(true);
            })
          }
        >
          提交证据
        </Button>
      </Space>
    );
  }

  const uploadAll = async (list: UploadFile[]): Promise<string[]> => {
    const out: string[] = [];
    for (const f of list) {
      let key = uploaded.current.get(f.uid);
      if (!key) {
        key = await uploadMaterial(f.originFileObj as File);
        uploaded.current.set(f.uid, key);
      }
      out.push(key);
    }
    return out;
  };

  const onFinish = async (v: EvidenceFormValues) => {
    if (inFlight.current) return;
    setAlert(null);
    // E31: a link or at least one material.
    const missing = evidenceSourceError(v.source_url, v.material_keys?.length ?? 0);
    if (missing) {
      form.setFields([{ name: 'source_url', errors: [missing] }]);
      return;
    }
    inFlight.current = true;
    setSubmitting(true);
    try {
      let materialKeys: string[];
      try {
        materialKeys = await uploadAll(v.material_keys ?? []);
      } catch (e) {
        form.setFields([{ name: 'material_keys', errors: [asUiError(e).message] }]);
        return;
      }
      const url = sourceUrlValue(v.source_url);
      const body: CreateEvidenceRequest = {
        stance: v.stance!,
        body: (v.body ?? '').trim(),
        ...(url ? { source_url: url } : {}),
        ...(materialKeys.length ? { material_keys: materialKeys } : {}),
      };
      try {
        const { data, error, response } = await api.POST('/api/v1/claims/{claim_id}/evidences', {
          params: { path: { claim_id: claimId }, header: { 'Idempotency-Key': keys.keyFor(body) } },
          body,
        });
        if (data) {
          keys.done();
          uploaded.current.clear();
          form.resetFields();
          setOpen(false);
          setDone(true);
          void qc.invalidateQueries({ queryKey: ['claims', claimId] });
          return;
        }
        const e = toUiError(error, response);
        setAlert(applyFieldErrors(form, e, FIELDS));
        if (e.code === 'CLAIM_FOLDED') void qc.invalidateQueries({ queryKey: ['claims', claimId, 'detail'] });
      } catch {
        setAlert(networkError().message);
      }
    } finally {
      inFlight.current = false;
      setSubmitting(false);
    }
  };

  return (
    <Form<EvidenceFormValues>
      form={form}
      layout="vertical"
      data-testid="evidence-form"
      onFinish={(v) => void onFinish(v)}
      onValuesChange={(changed: EvidenceFormValues) => {
        setAlert(null);
        // Choosing a file answers 「请填写来源链接或上传材料」 on the source field.
        if (changed.material_keys?.length && form.getFieldError('source_url')[0] === SOURCE_REQUIRED_MESSAGE)
          form.setFields([{ name: 'source_url', errors: [] }]);
      }}
    >
      <Form.Item label="立场" name="stance" rules={[{ required: true, message: '请选择支持或反驳' }]}>
        <Radio.Group>
          <Radio value="support">支持</Radio>
          <Radio value="refute">反驳</Radio>
        </Radio.Group>
      </Form.Item>
      <Form.Item
        label="证据说明"
        name="body"
        rules={[{ validator: (_, v: string | undefined) => check(evidenceBodyError(v)) }]}
      >
        <Input.TextArea
          autoSize={{ minRows: 3 }}
          maxLength={EVIDENCE_BODY_MAX}
          showCount
          placeholder="写清这条证据说明了什么"
        />
      </Form.Item>
      <Form.Item
        label="来源链接"
        name="source_url"
        extra="来源链接和材料至少填一个；链接只检查格式，由评审员判断是否有效"
        rules={[
          // The form of the link only; "link or material" is checked on submit, from the submitted values.
          { validator: (_, v: string | undefined) => check(evidenceSourceError(v, 1)) },
        ]}
      >
        <Input placeholder="https://..." />
      </Form.Item>
      <Form.Item
        label={`材料（可选，最多 ${MATERIAL_MAX_COUNT} 个，图片或 PDF，每个不超过 10 MB）`}
        name="material_keys"
        valuePropName="fileList"
        getValueFromEvent={(e: { fileList: UploadFile[] }) => e.fileList}
        rules={[
          {
            validator: (_, list: UploadFile[] | undefined) => {
              const l = list ?? [];
              if (l.length > MATERIAL_MAX_COUNT) return check(`最多上传 ${MATERIAL_MAX_COUNT} 个文件`);
              const bad = l.map((f) => materialFileError({ type: f.type ?? '', size: f.size ?? 0 }));
              return check(bad.find((m) => m !== null) ?? null);
            },
          },
        ]}
      >
        <Upload
          accept={MATERIAL_MIMES.join(',')}
          multiple
          maxCount={MATERIAL_MAX_COUNT}
          beforeUpload={() => false}
        >
          <Button>选择文件</Button>
        </Upload>
      </Form.Item>
      {alert && (
        <Alert
          type="error"
          showIcon
          message={alert}
          data-testid="evidence-alert"
          style={{ marginBottom: 16 }}
        />
      )}
      <Space>
        <Button type="primary" htmlType="submit" loading={submitting}>
          提交
        </Button>
        <Button onClick={() => setOpen(false)} disabled={submitting}>
          取消
        </Button>
      </Space>
      <Typography.Paragraph type="secondary" style={{ marginTop: 8, marginBottom: 0 }}>
        评论请写在下方评论区，证据和评论分开展示。
      </Typography.Paragraph>
    </Form>
  );
}

function check(message: string | null): Promise<void> {
  return message ? Promise.reject(new Error(message)) : Promise.resolve();
}
