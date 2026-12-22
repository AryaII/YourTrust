import { useRef, useState } from 'react';
import { Alert, Button, Card, Form, Input, Select, Space, Typography } from 'antd';
import type { Rule } from 'antd/es/form';
import { Link, useNavigate, useSearchParams } from 'react-router-dom';
import { api } from '../api/client';
import type { components } from '../api/schema';
import { networkError, toUiError } from '../api/errors';
import { newIdempotencyKey } from '../api/query';
import { applyFieldErrors } from '../auth/formErrors';
import { DOMAIN_LABEL, verdictText, type ClaimSummary, type Domain } from '../lib/claimLabels';
import { firstChars, MAX_KEYWORD_LENGTH, sourceUrlError, titleError, TITLE_MAX } from '../lib/claimRules';

type CreateClaimRequest = components['schemas']['CreateClaimRequest'];

interface CreateForm {
  title: string;
  domain?: Domain;
  source_url?: string;
}

const FIELDS = ['title', 'domain', 'source_url'] as const;
/** How many similar claims the E30 check shows. */
const SIMILAR_SHOWN = 5;

function rule(check: (v: string) => string | null): Rule {
  return {
    validator: (_, v: string | undefined) => {
      const err = check(v ?? '');
      return err ? Promise.reject(new Error(err)) : Promise.resolve();
    },
  };
}

/**
 * Route `/claims/new` (FR-CL-2 发起说法), signed-in users only (FR-AC-8, trigger `create_claim`).
 *
 * E30: before the first submit of a title the page searches for similar claims (the server does not refuse a
 * similar title; server/internal/claim/README.md). If any are found they are listed: the user can go to one of
 * them or submit anyway. If that search fails, creating is not blocked.
 *
 * Idempotency (docs/conventions.md §6): one `Idempotency-Key` per intent. A retry of the same content (after a
 * network error, say) reuses the key, so a claim is never created twice; changed content gets a new key.
 */
export default function CreateClaimPage() {
  const [form] = Form.useForm<CreateForm>();
  const [params] = useSearchParams();
  const navigate = useNavigate();
  const [alert, setAlert] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const [similar, setSimilar] = useState<{ title: string; items: ClaimSummary[] } | null>(null);
  const intent = useRef<{ body: string; key: string } | null>(null);

  const initialTitle = firstChars((params.get('title') ?? '').trim(), TITLE_MAX);
  // Never cut a URL: a cut URL is another URL. An over-long one is refused by the field rule.
  const initialUrl = (params.get('source_url') ?? '').trim();

  const findSimilar = async (title: string): Promise<ClaimSummary[]> => {
    try {
      const { data } = await api.GET('/api/v1/claims', {
        // `q` is at most 100 characters; a longer title (up to 120) is searched by its first 100.
        params: { query: { q: firstChars(title, MAX_KEYWORD_LENGTH), page: 1, page_size: SIMILAR_SHOWN } },
      });
      return data?.items.filter((c) => c.status === 'normal') ?? [];
    } catch {
      return [];
    }
  };

  const create = async (body: CreateClaimRequest) => {
    const text = JSON.stringify(body);
    if (intent.current?.body !== text) intent.current = { body: text, key: newIdempotencyKey() };
    try {
      const { data, error, response } = await api.POST('/api/v1/claims', {
        params: { header: { 'Idempotency-Key': intent.current.key } },
        body,
      });
      if (data) {
        navigate(`/claims/${data.claim.id}`, { replace: true });
        return;
      }
      setAlert(applyFieldErrors(form, toUiError(error, response), FIELDS));
    } catch {
      setAlert(networkError().message);
    }
  };

  const onFinish = async (v: CreateForm) => {
    setAlert(null);
    setSubmitting(true);
    try {
      const title = v.title.trim();
      if (similar?.title !== title) {
        const items = await findSimilar(title);
        if (items.length > 0) {
          setSimilar({ title, items });
          return;
        }
        setSimilar(null);
      }
      const url = v.source_url?.trim();
      await create({ title, domain: v.domain!, ...(url ? { source_url: url } : {}), via: 'web' });
    } finally {
      setSubmitting(false);
    }
  };

  // Editing the title hides the list; the next submit checks the new title.
  const watchedTitle = Form.useWatch('title', form) ?? initialTitle;
  const shownSimilar = similar && similar.title === watchedTitle.trim() ? similar : null;

  return (
    <Card title="发起核实" style={{ maxWidth: 720, margin: '0 auto' }}>
      <Form<CreateForm>
        form={form}
        layout="vertical"
        initialValues={{ title: initialTitle, source_url: initialUrl }}
        onFinish={(v) => void onFinish(v)}
        onValuesChange={() => setAlert(null)}
      >
        <Form.Item label="说法标题" name="title" rules={[rule(titleError)]}>
          <Input.TextArea autoSize maxLength={TITLE_MAX} showCount placeholder="用一句话写清要核实的说法" />
        </Form.Item>
        <Form.Item label="领域" name="domain" rules={[{ required: true, message: '请选择领域' }]}>
          <Select
            placeholder="请选择"
            options={(Object.keys(DOMAIN_LABEL) as Domain[]).map((d) => ({
              value: d,
              label: DOMAIN_LABEL[d],
            }))}
          />
        </Form.Item>
        <Form.Item label="网址（可选）" name="source_url" rules={[rule(sourceUrlError)]}>
          <Input placeholder="https://..." />
        </Form.Item>

        {shownSimilar && (
          <Alert
            type="warning"
            showIcon
            data-testid="similar-claims"
            message="已有相似的说法，可以直接去看看"
            description={
              <Space direction="vertical" style={{ width: '100%' }}>
                {shownSimilar.items.map((c) => (
                  <Space key={c.id} wrap>
                    <Link to={`/claims/${c.id}`}>{c.title}</Link>
                    <Typography.Text type="secondary">{verdictText(c)}</Typography.Text>
                  </Space>
                ))}
                <Typography.Text type="secondary">都不是你要的？可以继续发起。</Typography.Text>
              </Space>
            }
            style={{ marginBottom: 16 }}
          />
        )}
        {alert && (
          <Alert
            type="error"
            showIcon
            message={alert}
            data-testid="form-alert"
            style={{ marginBottom: 16 }}
          />
        )}

        <Button type="primary" htmlType="submit" loading={submitting}>
          {shownSimilar ? '仍然发起' : '发起'}
        </Button>
      </Form>
    </Card>
  );
}
