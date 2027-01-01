import { useRef, useState } from 'react';
import { Alert, Button, Card, Form, Input, Radio, Space, Spin, Tag, Typography, type UploadFile } from 'antd';
import { useInfiniteQuery, useQueryClient } from '@tanstack/react-query';
import { api } from '../api/client';
import { networkError, toUiError } from '../api/errors';
import { unwrap } from '../api/query';
import type { components } from '../api/schema';
import { applyFieldErrors } from '../auth/formErrors';
import { useSession } from '../auth/useSession';
import { MaterialPicker } from '../components/MaterialPicker';
import { QueryError, RefetchError } from '../components/QueryError';
import { DOMAIN_LABEL, type Domain } from '../lib/claimLabels';
import { MATERIAL_MAX_COUNT, materialFileError } from '../lib/evidenceRules';
import { useIntentKey } from '../lib/intentKey';
import { materialListError, useMaterialUploads } from '../lib/materialUploads';
import { formatTime } from '../lib/time';

type CertificationRequest = components['schemas']['CertificationRequest'];
type Certification = components['schemas']['Certification'];
type CertType = CertificationRequest['type'];

export const DETAIL_MAX = 1000;
export const MSG_SUBMITTED = '已提交，审核结果会发到通知中心';
export const MSG_MATERIALS_REQUIRED = '请上传至少 1 个证明材料';

/** The three kinds of PRD FR-AC-2, with the prototype's names and hints (`Certify.dc.html`). */
export const CERT_TYPES: readonly { value: CertType; label: string; hint: string; detail: string }[] = [
  {
    value: 'real_name',
    label: '实名认证',
    hint: '提交真实姓名和证件信息，由审核员核对，证件号不公开。',
    detail: '真实姓名',
  },
  {
    value: 'domain',
    label: '领域专业认证',
    hint: '证明你在某个领域有专业背景，例如医生、律师、工程师。',
    detail: '职业或资质名称',
  },
  {
    value: 'media',
    label: '媒体从业认证',
    hint: '证明你在新闻机构从业，需要机构名称和在职证明。',
    detail: '机构名称',
  },
];

const TYPE_LABEL = Object.fromEntries(CERT_TYPES.map((t) => [t.value, t.label])) as Record<CertType, string>;
const STATUS: Record<Certification['status'], { text: string; color?: string }> = {
  pending: { text: '审核中', color: 'gold' },
  approved: { text: '已通过', color: 'green' },
  rejected: { text: '未通过', color: 'red' },
};

/** 「领域专业认证（健康）」 */
function certTitle(type: string, domain: Domain | null): string {
  const label = (TYPE_LABEL as Record<string, string | undefined>)[type] ?? '认证';
  return domain ? `${label}（${DOMAIN_LABEL[domain]}）` : label;
}

interface Values {
  type: CertType;
  domain?: Domain;
  detail?: string;
  material_keys?: UploadFile[];
}

/** Server field names (`VALIDATION_FAILED` `details.fields`) that have a field in this form. */
const FIELDS = ['type', 'domain', 'detail', 'material_keys'] as const;

/**
 * Route `/certifications/new` (FR-AC-2, prototype `docs/prototype/Certify.dc.html`): type (实名、领域、媒体从业),
 * the domain for a domain certification (sent for that type only, CI-B-030 (4)), a plain-text explanation and 1 to 5
 * materials (image or PDF), sent with an `Idempotency-Key`. Materials are uploaded on submit like evidence materials
 * but with `purpose: "certification"` (CI-B-030 (5)), and are seen by reviewers only. The
 * side column lists the user's approved certifications (`UserMe.certifications`) and 「我的申请」, every
 * application in every status from `listMyCertifications` (CI-C-016 (6)), read again after a submit.
 */
export default function CertificationPage() {
  const state = useSession();
  const approved = (state.status === 'user' ? state.user.certifications : undefined) ?? [];
  const [form] = Form.useForm<Values>();
  const type = Form.useWatch('type', form) ?? 'real_name';
  const keys = useIntentKey();
  const uploads = useMaterialUploads(form, 'certification');
  const [submitting, setSubmitting] = useState(false);
  const [alert, setAlert] = useState<string | null>(null);
  const [done, setDone] = useState(false);
  const qc = useQueryClient();
  const userId = state.status === 'user' ? state.user.id : '';
  const inFlight = useRef(false);
  const t = CERT_TYPES.find((x) => x.value === type)!;

  const onFinish = async (v: Values) => {
    if (inFlight.current) return;
    setAlert(null);
    inFlight.current = true;
    setSubmitting(true);
    try {
      const materialKeys = await uploads.keysFor('material_keys', v.material_keys ?? []);
      if (materialKeys === null) return;
      const detail = (v.detail ?? '').trim();
      const body: CertificationRequest = {
        type: v.type,
        ...(v.type === 'domain' && v.domain ? { domain: v.domain } : {}),
        material_keys: materialKeys,
        ...(detail ? { detail } : {}),
      };
      try {
        const { data, error, response } = await api.POST('/api/v1/certifications', {
          params: { header: { 'Idempotency-Key': keys.keyFor(body) } },
          body,
        });
        if (data) {
          keys.done();
          uploads.clear();
          form.resetFields();
          void qc.invalidateQueries({ queryKey: MY_CERTS_KEY });
          setDone(true);
          return;
        }
        const e = toUiError(error, response);
        // 409 CERTIFICATION_EXISTS (CI-B-030 (4)): the server's message beside the form, everything typed stays,
        // and 我的申请 is read again so the existing application is in view
        if (e.code === 'CERTIFICATION_EXISTS') void qc.invalidateQueries({ queryKey: MY_CERTS_KEY });
        // the domain field exists for a domain certification only; otherwise its error goes to the alert
        const fields = v.type === 'domain' ? FIELDS : FIELDS.filter((f) => f !== 'domain');
        setAlert(applyFieldErrors(form, e, fields));
        const refused = e.fields.find((f) => f.field === 'material_keys');
        if (refused) uploads.refuse('material_keys', refused.message);
      } catch {
        setAlert(networkError().message);
      }
    } finally {
      inFlight.current = false;
      setSubmitting(false);
    }
  };

  return (
    <Space direction="vertical" size="middle" style={{ width: '100%' }}>
      <Typography.Title level={2} style={{ margin: 0 }}>
        认证申请
      </Typography.Title>
      <div style={{ display: 'flex', flexWrap: 'wrap', gap: 16, alignItems: 'flex-start' }}>
        <Card style={{ flex: '2 1 480px' }}>
          <Form<Values>
            form={form}
            layout="vertical"
            initialValues={{ type: 'real_name' }}
            data-testid="certification-form"
            onFinish={(v) => void onFinish(v)}
            onValuesChange={() => {
              setAlert(null);
              setDone(false);
            }}
          >
            <Form.Item label="认证类型" name="type" extra={t.hint}>
              <Radio.Group optionType="button" buttonStyle="solid" disabled={submitting}>
                {CERT_TYPES.map((c) => (
                  <Radio.Button key={c.value} value={c.value}>
                    {c.label}
                  </Radio.Button>
                ))}
              </Radio.Group>
            </Form.Item>
            {type === 'domain' && (
              <Form.Item label="领域" name="domain" rules={[{ required: true, message: '请选择领域' }]}>
                <Radio.Group optionType="button" disabled={submitting}>
                  {(Object.keys(DOMAIN_LABEL) as Domain[]).map((d) => (
                    <Radio.Button key={d} value={d}>
                      {DOMAIN_LABEL[d]}
                    </Radio.Button>
                  ))}
                </Radio.Group>
              </Form.Item>
            )}
            <Form.Item label={`${t.detail}和证明材料说明（可选）`} name="detail">
              <Input.TextArea
                autoSize={{ minRows: 3 }}
                maxLength={DETAIL_MAX}
                showCount
                placeholder="例如：工作证明、执业证书编号、可公开的作品链接"
              />
            </Form.Item>
            <Form.Item
              label={`证明材料（1 到 ${MATERIAL_MAX_COUNT} 个，图片或 PDF，每个不超过 10 MB）`}
              name="material_keys"
              valuePropName="fileList"
              getValueFromEvent={(e: { fileList: UploadFile[] }) => e.fileList}
              rules={[
                {
                  validator: (_, list: UploadFile[] | undefined) => {
                    const l = list ?? [];
                    if (l.length === 0) return check(MSG_MATERIALS_REQUIRED);
                    if (l.length > MATERIAL_MAX_COUNT) return check(`最多上传 ${MATERIAL_MAX_COUNT} 个文件`);
                    const bad = l.map((f) => materialFileError({ type: f.type ?? '', size: f.size ?? 0 }));
                    return check(bad.find((m) => m !== null) ?? materialListError(l));
                  },
                },
              ]}
            >
              <MaterialPicker
                disabled={submitting || uploads.retrying}
                onRetry={(uid) => void uploads.retry('material_keys', uid)}
              />
            </Form.Item>
            {alert && (
              <Alert
                type="error"
                showIcon
                message={alert}
                data-testid="certification-alert"
                style={{ marginBottom: 16 }}
              />
            )}
            <Space direction="vertical">
              <Button type="primary" htmlType="submit" loading={submitting}>
                提交申请
              </Button>
              {done && (
                <Typography.Text type="success" role="status">
                  {MSG_SUBMITTED}
                </Typography.Text>
              )}
            </Space>
          </Form>
        </Card>
        <Space direction="vertical" size="middle" style={{ flex: '1 1 260px' }}>
          <Card size="small" title="已有认证">
            {approved.length > 0 ? (
              <Space direction="vertical" size={4} data-testid="certifications-own">
                {approved.map((c) => (
                  <Typography.Text key={`${c.type}-${c.domain ?? ''}`}>
                    {certTitle(c.type, c.domain)}：已通过
                  </Typography.Text>
                ))}
              </Space>
            ) : (
              <Typography.Text type="secondary">还没有通过的认证</Typography.Text>
            )}
          </Card>
          {userId && <MyApplications userId={userId} />}
          <Card size="small" title="认证的作用">
            <Space direction="vertical" size={4}>
              <Typography.Text>
                认证用来证明你是谁，不会直接增加信誉分，信誉分只来自核实结果。
              </Typography.Text>
              <Typography.Text>材料只给审核员看，不公开。</Typography.Text>
              <Typography.Text>审核结果会发到通知中心。</Typography.Text>
            </Space>
          </Card>
        </Space>
      </div>
    </Space>
  );
}

const MY_CERTS_KEY = ['certifications', 'mine'] as const;
const MY_CERTS_PAGE_SIZE = 20;
export const MSG_NO_APPLICATION = '还没有提交过申请';

/** 「我的申请」 (prototype `Certify.dc.html`): newest first, each with its type, domain, status and time. */
function MyApplications({ userId }: { userId: string }) {
  const list = useInfiniteQuery({
    queryKey: [...MY_CERTS_KEY, userId],
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET('/api/v1/certifications', {
          params: { query: { page: pageParam, page_size: MY_CERTS_PAGE_SIZE } },
        }),
      ),
    initialPageParam: 1,
    // `CertificationPage` has `total`, no `has_more`
    getNextPageParam: (last) => (last.page * last.page_size < last.total ? last.page + 1 : undefined),
  });
  const items = list.data?.pages.flatMap((p) => p.items) ?? [];
  return (
    <Card size="small" title="我的申请">
      {list.isPending ? (
        <Spin size="small" />
      ) : list.isLoadingError ? (
        <QueryError error={list.error} onRetry={() => void list.refetch()} />
      ) : items.length === 0 ? (
        <>
          <RefetchError query={list} />
          <Typography.Text type="secondary">{MSG_NO_APPLICATION}</Typography.Text>
        </>
      ) : (
        <Space direction="vertical" size={4} data-testid="certifications-mine">
          {/* CI-C-020: a failed refetch (after 提交申请) or 加载更多 keeps the rows, with the bar above them. */}
          <RefetchError
            query={list}
            onRetry={list.isFetchNextPageError ? () => void list.fetchNextPage() : undefined}
          />
          {items.map((c) => (
            <Space key={c.id} wrap data-testid="certification-row">
              <Typography.Text strong>{certTitle(c.type, c.domain)}</Typography.Text>
              <Tag color={STATUS[c.status].color}>{STATUS[c.status].text}</Tag>
              <Typography.Text type="secondary">{formatTime(c.created_at)}</Typography.Text>
            </Space>
          ))}
          {list.hasNextPage && (
            <Button size="small" onClick={() => void list.fetchNextPage()} loading={list.isFetchingNextPage}>
              加载更多
            </Button>
          )}
        </Space>
      )}
    </Card>
  );
}

function check(message: string | null): Promise<void> {
  return message ? Promise.reject(new Error(message)) : Promise.resolve();
}
