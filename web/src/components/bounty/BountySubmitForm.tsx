import { Alert, Button, Card, Form, Input, Radio, Space, Typography, type UploadFile } from 'antd';
import { useRef, useState } from 'react';
import type { FormInstance } from 'antd';
import type { components } from '../../api/schema';
import { SUBMIT_MAX_ITEMS, SUBMIT_NOTE_MAX, fieldPath } from '../../lib/bountyRules';
import { charLength } from '../../lib/claimRules';
import {
  EVIDENCE_BODY_MAX,
  MATERIAL_MAX_COUNT,
  SOURCE_REQUIRED_MESSAGE,
  evidenceBodyError,
  evidenceSourceError,
  materialFileError,
  sourceUrlValue,
} from '../../lib/evidenceRules';
import { materialListError, useMaterialUploads } from '../../lib/materialUploads';
import { MaterialPicker } from '../MaterialPicker';
import type { ActionResult, BountyAction } from './useBountyAction';

type SubmissionEvidence = components['schemas']['SubmissionEvidence'];

interface ItemValues {
  stance?: 'support' | 'refute';
  body?: string;
  source_url?: string;
  material_keys?: UploadFile[];
}

interface SubmitValues {
  evidence?: ItemValues[];
  note?: string;
}

/**
 * The taker's submission (FR-BT-4, FR-BT-5, spec 13.4 提交证据): 1 to 10 evidence items, each like FR-CL-5 (stance,
 * explanation, a http(s) link or up to 5 materials, at least one of the two), and an optional note of at most
 * 1000 characters. An item without a source, or more than 10 items, is refused before anything is sent (E52).
 * The deadline is checked by the server only (E53, server time): its 409 is shown and the bounty is read again.
 *
 * Materials are uploaded on submit (presign, then PUT); an uploaded file keeps its `object_key`, so a retry does
 * not upload it again, and the same content keeps the same `Idempotency-Key`. A file whose upload failed is never
 * sent: the form stays blocked until it is uploaded again (重试) or removed (移除). A 400 on
 * `evidence[i].material_keys` marks that item's files failed with the server's message.
 */
export function BountySubmitForm({
  run,
  submitting,
  left,
}: {
  run: (a: BountyAction) => Promise<ActionResult>;
  submitting: boolean;
  /** Submissions left, 1 to 3 (「还可提交 n 次」). */
  left: number;
}) {
  const [form] = Form.useForm<SubmitValues>();
  const [alert, setAlert] = useState<string | null>(null);
  const [uploading, setUploading] = useState(false);
  const uploads = useMaterialUploads(form);
  /** Set synchronously: Enter in a field submits too, and `loading` on the button does not stop that. */
  const inFlight = useRef(false);

  const onFinish = async (v: SubmitValues) => {
    if (inFlight.current) return;
    setAlert(null);
    const items = v.evidence ?? [];
    if (items.length < 1 || items.length > SUBMIT_MAX_ITEMS) {
      setAlert(`每次提交 1 到 ${SUBMIT_MAX_ITEMS} 条证据`);
      return;
    }
    // E52: every item needs a link or a material; checked from the submitted values (CI-C-003 journal: a field
    // rule that reads the material field races the Upload's async write).
    const missing = items
      .map((it, i) => ({ i, m: evidenceSourceError(it.source_url, it.material_keys?.length ?? 0) }))
      .filter((x) => x.m !== null);
    if (missing.length > 0) {
      form.setFields(missing.map((x) => ({ name: ['evidence', x.i, 'source_url'], errors: [x.m!] })));
      return;
    }
    inFlight.current = true;
    try {
      let evidence: SubmissionEvidence[];
      setUploading(true);
      try {
        evidence = [];
        for (const [i, it] of items.entries()) {
          const keys = await uploads.keysFor(['evidence', i, 'material_keys'], it.material_keys ?? []);
          if (keys === null) return;
          const url = sourceUrlValue(it.source_url);
          evidence.push({
            stance: it.stance!,
            body: (it.body ?? '').trim(),
            ...(url ? { source_url: url } : {}),
            ...(keys.length ? { material_keys: keys } : {}),
          });
        }
      } finally {
        setUploading(false);
      }
      const note = (v.note ?? '').trim();
      const r = await run({ kind: 'submit', body: { evidence, ...(note ? { note } : {}) } });
      if (r.ok) {
        uploads.clear();
        form.resetFields();
        return;
      }
      // Field errors go next to their fields here; any other failure is shown by the caller.
      const fields = r.failure.error.fields;
      if (fields.length) setAlert(placeFieldErrors(form, fields));
      for (const f of fields) {
        const path = fieldPath(f.field);
        if (path?.[0] === 'evidence' && typeof path[1] === 'number' && path[2] === 'material_keys')
          uploads.refuse(['evidence', path[1], 'material_keys'], f.message);
      }
    } finally {
      inFlight.current = false;
    }
  };

  // A running 重试 counts too: no item may be added or removed while it writes its result back (review, 2026-12-24).
  const busy = submitting || uploading || uploads.retrying;

  return (
    <Card size="small" title="提交证据" data-testid="submit-form">
      <Typography.Paragraph type="secondary" data-testid="submissions-left">
        还可提交 {left} 次。提交后先经 AI 初审，初审只检查证据是否回应验收标准，不判断说法真假。
      </Typography.Paragraph>
      <Form<SubmitValues>
        form={form}
        layout="vertical"
        initialValues={{ evidence: [{}] }}
        onFinish={(v) => void onFinish(v)}
        onValuesChange={(changed: SubmitValues, all: SubmitValues) => {
          setAlert(null);
          // Choosing a file answers 「请填写来源链接或上传材料」 on that item's source field.
          changed.evidence?.forEach((c, i) => {
            if (!c?.material_keys?.length) return;
            const name = ['evidence', i, 'source_url'] as ['evidence', number, 'source_url'];
            if (form.getFieldError(name)[0] === SOURCE_REQUIRED_MESSAGE && all.evidence?.[i])
              form.setFields([{ name, errors: [] }]);
          });
        }}
      >
        <Form.List name="evidence">
          {(fields, { add, remove }) => (
            <Space direction="vertical" style={{ width: '100%' }}>
              {fields.map((field, i) => (
                <Card
                  key={field.key}
                  size="small"
                  type="inner"
                  title={`证据 ${i + 1}`}
                  data-testid="submit-item"
                  extra={
                    fields.length > 1 ? (
                      <Button size="small" type="link" onClick={() => remove(field.name)} disabled={busy}>
                        删除
                      </Button>
                    ) : null
                  }
                >
                  <Form.Item
                    label="立场"
                    name={[field.name, 'stance']}
                    rules={[{ required: true, message: '请选择支持或反驳' }]}
                  >
                    <Radio.Group>
                      <Radio value="support">支持</Radio>
                      <Radio value="refute">反驳</Radio>
                    </Radio.Group>
                  </Form.Item>
                  <Form.Item
                    label="证据说明"
                    name={[field.name, 'body']}
                    rules={[{ validator: (_, val: string | undefined) => check(evidenceBodyError(val)) }]}
                  >
                    <Input.TextArea
                      autoSize={{ minRows: 2 }}
                      placeholder="说明这条证据如何满足验收标准"
                      count={{ show: true, max: EVIDENCE_BODY_MAX, strategy: charLength }}
                    />
                  </Form.Item>
                  <Form.Item
                    label="来源链接"
                    name={[field.name, 'source_url']}
                    extra="来源链接和材料至少填一个；链接只检查格式"
                    rules={[
                      { validator: (_, val: string | undefined) => check(evidenceSourceError(val, 1)) },
                    ]}
                  >
                    <Input placeholder="https://..." />
                  </Form.Item>
                  <Form.Item
                    label={`材料（可选，最多 ${MATERIAL_MAX_COUNT} 个，图片或 PDF，每个不超过 10 MB）`}
                    name={[field.name, 'material_keys']}
                    valuePropName="fileList"
                    getValueFromEvent={(e: { fileList: UploadFile[] }) => e.fileList}
                    rules={[
                      {
                        validator: (_, list: UploadFile[] | undefined) => {
                          const l = list ?? [];
                          if (l.length > MATERIAL_MAX_COUNT)
                            return check(`最多上传 ${MATERIAL_MAX_COUNT} 个文件`);
                          const bad = l.map((f) =>
                            materialFileError({ type: f.type ?? '', size: f.size ?? 0 }),
                          );
                          return check(bad.find((m) => m !== null) ?? materialListError(l));
                        },
                      },
                    ]}
                  >
                    <MaterialPicker
                      disabled={busy}
                      onRetry={(uid) => void uploads.retry(['evidence', field.name, 'material_keys'], uid)}
                    />
                  </Form.Item>
                </Card>
              ))}
              <Button
                onClick={() => add({})}
                disabled={busy || fields.length >= SUBMIT_MAX_ITEMS}
                data-testid="add-item"
              >
                添加一条证据（{fields.length}/{SUBMIT_MAX_ITEMS}）
              </Button>
            </Space>
          )}
        </Form.List>
        <Form.Item
          label="补充说明（可选）"
          name="note"
          style={{ marginTop: 16 }}
          rules={[
            {
              validator: (_, val: string | undefined) =>
                check(
                  charLength((val ?? '').trim()) > SUBMIT_NOTE_MAX
                    ? `补充说明最长 ${SUBMIT_NOTE_MAX} 个字`
                    : null,
                ),
            },
          ]}
        >
          <Input.TextArea
            autoSize={{ minRows: 2 }}
            count={{ show: true, max: SUBMIT_NOTE_MAX, strategy: charLength }}
          />
        </Form.Item>
        {alert && (
          <Alert
            type="error"
            showIcon
            message={alert}
            data-testid="submit-alert"
            style={{ marginBottom: 16 }}
          />
        )}
        <Button type="primary" htmlType="submit" loading={busy}>
          提交证据
        </Button>
      </Form>
    </Card>
  );
}

/**
 * Server field errors (`evidence[2].source_url`, `note`) next to their fields; returns the text of those that
 * have no field here, or null when every one found its field.
 */
function placeFieldErrors(form: FormInstance, fields: { field: string; message: string }[]): string | null {
  const placed: { name: (string | number)[]; errors: string[] }[] = [];
  const rest: string[] = [];
  for (const f of fields) {
    const path = fieldPath(f.field);
    const known =
      path !== null &&
      (path.join('.') === 'note' ||
        (path[0] === 'evidence' &&
          typeof path[1] === 'number' &&
          ['stance', 'body', 'source_url', 'material_keys'].includes(String(path[2]))));
    if (known) placed.push({ name: path!, errors: [f.message] });
    else rest.push(f.message);
  }
  if (placed.length) form.setFields(placed);
  return rest.length ? rest.join('；') : null;
}

function check(message: string | null): Promise<void> {
  return message ? Promise.reject(new Error(message)) : Promise.resolve();
}
