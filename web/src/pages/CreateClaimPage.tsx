import { useEffect, useRef, useState } from 'react';
import { Alert, Button, Card, Form, Input, Select, Space, Typography } from 'antd';
import type { Rule } from 'antd/es/form';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useNavigate, useSearchParams } from 'react-router-dom';
import { api } from '../api/client';
import type { components } from '../api/schema';
import { networkError, toUiError } from '../api/errors';
import { newIdempotencyKey } from '../api/query';
import { applyFieldErrors } from '../auth/formErrors';
import { DOMAIN_LABEL, verdictText, type ClaimSummary, type Domain } from '../lib/claimLabels';
import { firstChars, MAX_KEYWORD_LENGTH, sourceUrlError, titleError, TITLE_MAX } from '../lib/claimRules';
import { checkUrlInput, domainHash } from '../lib/urlInput';

type CreateClaimRequest = components['schemas']['CreateClaimRequest'];

interface CreateForm {
  title: string;
  domain?: Domain;
  source_url?: string;
}

const FIELDS = ['title', 'domain', 'source_url'] as const;
/** How many similar claims the E30 check shows. */
const SIMILAR_SHOWN = 5;
/** Typing pause before the similar-claims lookup runs. */
const SIMILAR_DEBOUNCE_MS = 400;
/** A lookup answer is reused for this long: the same title or URL is not asked twice while typing. */
const SIMILAR_STALE_MS = 60_000;

function rule(check: (v: string) => string | null): Rule {
  return {
    validator: (_, v: string | undefined) => {
      const err = check(v ?? '');
      return err ? Promise.reject(new Error(err)) : Promise.resolve();
    },
  };
}

/** `value` once it has not changed for `ms`; `flush` takes the current value at once. */
function useDebounced(value: string, ms: number): [string, () => void] {
  const [v, setV] = useState(value);
  useEffect(() => {
    const t = setTimeout(() => setV(value), ms);
    return () => clearTimeout(t);
  }, [value, ms]);
  return [v, () => setV(value)];
}

/** The keyword search the search page uses, by the first 100 characters (the `q` limit). */
const titleKey = (title: string) => ['claims', 'similar', 'title', firstChars(title, MAX_KEYWORD_LENGTH)];

async function similarByTitle(title: string): Promise<ClaimSummary[]> {
  try {
    const { data } = await api.GET('/api/v1/claims', {
      params: { query: { q: firstChars(title, MAX_KEYWORD_LENGTH), page: 1, page_size: SIMILAR_SHOWN } },
    });
    return data?.items.filter((c) => c.status === 'normal') ?? [];
  } catch {
    return [];
  }
}

/** The URL query (lookupClaims): claims bound to the URL first, then the related candidates by rank. */
async function similarByUrl(url: string, host: string): Promise<ClaimSummary[]> {
  try {
    const { data } = await api.POST('/api/v1/claims/lookup', {
      body: { url, domain_hash: await domainHash(host) },
    });
    if (!data) return [];
    const related = [...data.candidates].sort((a, b) => a.rank - b.rank).map((c) => c.claim);
    return [...data.exact, ...related].filter((c) => c.status === 'normal').slice(0, SIMILAR_SHOWN);
  } catch {
    return [];
  }
}

/**
 * Route `/claims/new` (FR-CL-2 发起说法), signed-in users only (FR-AC-8, trigger `create_claim`). It is reached
 * from the top navigation, the hot list and the search results.
 *
 * E30: while the user types the title or the URL, the page runs the existing lookups (keyword search for the
 * title, `lookupClaims` for the URL) after a short pause and lists the claims found above the submit button
 * (「已有相似说法，先看看」); the button then reads 「仍然发起」. If the user submits before the lookup for the
 * current title has answered (even while a list from the URL is shown), the submit waits for it, and stops to
 * show the list if it found anything. The server does not
 * refuse a similar title (server/internal/claim/README.md), and a failed lookup never blocks creating.
 *
 * Idempotency (docs/conventions.md §6): one `Idempotency-Key` per intent. A retry of the same content (after a
 * network error, say) reuses the key, so a claim is never created twice; changed content gets a new key.
 */
export default function CreateClaimPage() {
  const [form] = Form.useForm<CreateForm>();
  const [params] = useSearchParams();
  const navigate = useNavigate();
  const qc = useQueryClient();
  const [alert, setAlert] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const intent = useRef<{ body: string; key: string } | null>(null);
  const inFlight = useRef(false);

  const initialTitle = firstChars((params.get('title') ?? '').trim(), TITLE_MAX);
  // Never cut a URL: a cut URL is another URL. An over-long one is refused by the field rule.
  const initialUrl = (params.get('source_url') ?? '').trim();

  const title = ((Form.useWatch('title', form) as string | undefined) ?? initialTitle).trim();
  const url = ((Form.useWatch('source_url', form) as string | undefined) ?? initialUrl).trim();
  const [debouncedTitle, flushTitle] = useDebounced(title, SIMILAR_DEBOUNCE_MS);
  const [debouncedUrl] = useDebounced(url, SIMILAR_DEBOUNCE_MS);

  const byTitle = useQuery({
    queryKey: titleKey(debouncedTitle),
    queryFn: () => similarByTitle(debouncedTitle),
    enabled: titleError(debouncedTitle) === null,
    staleTime: SIMILAR_STALE_MS,
    retry: false,
  });
  const urlCheck = checkUrlInput(debouncedUrl);
  const byUrl = useQuery({
    queryKey: ['claims', 'similar', 'url', debouncedUrl],
    queryFn: () => (urlCheck.ok ? similarByUrl(urlCheck.url, urlCheck.host) : Promise.resolve([])),
    enabled: debouncedUrl !== '' && urlCheck.ok && sourceUrlError(debouncedUrl) === null,
    staleTime: SIMILAR_STALE_MS,
    retry: false,
  });

  // Only answers for what the fields hold now: editing the title hides its list until the new one is in.
  const shown: ClaimSummary[] = [];
  const seen = new Set<string>();
  const add = (list: ClaimSummary[] | undefined) =>
    list?.forEach((c) => {
      if (!seen.has(c.id)) {
        seen.add(c.id);
        shown.push(c);
      }
    });
  if (debouncedUrl === url && url !== '') add(byUrl.data);
  if (debouncedTitle === title) add(byTitle.data);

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

  const onFinish = async (v: CreateForm, titleAnswered: boolean) => {
    // Set synchronously: Enter twice submits twice, and `loading` on the button does not stop that.
    if (inFlight.current) return;
    inFlight.current = true;
    setAlert(null);
    setSubmitting(true);
    try {
      const t = v.title.trim();
      if (!titleAnswered) {
        // The lookup for this title has not answered yet (a list from the URL alone does not count): ask now,
        // the same query the list uses, and stop to show what it finds.
        flushTitle();
        const items = await qc.fetchQuery({
          queryKey: titleKey(t),
          queryFn: () => similarByTitle(t),
          staleTime: SIMILAR_STALE_MS,
        });
        if (items.length > 0) return;
      }
      const u = v.source_url?.trim();
      await create({ title: t, domain: v.domain!, ...(u ? { source_url: u } : {}), via: 'web' });
    } finally {
      inFlight.current = false;
      setSubmitting(false);
    }
  };

  const hasSimilar = shown.length > 0;
  // The list on screen already holds the answer for the title as it is now (empty or not).
  const titleAnswered = debouncedTitle === title && byTitle.data !== undefined;

  return (
    <Card title="发起核实" style={{ maxWidth: 720, margin: '0 auto' }}>
      <Form<CreateForm>
        form={form}
        layout="vertical"
        initialValues={{ title: initialTitle, source_url: initialUrl }}
        onFinish={(v) => void onFinish(v, titleAnswered)}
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

        {hasSimilar && (
          <Alert
            type="warning"
            showIcon
            data-testid="similar-claims"
            message="已有相似说法，先看看"
            description={
              <Space direction="vertical" style={{ width: '100%' }}>
                {shown.map((c) => (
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
          {hasSimilar ? '仍然发起' : '发起'}
        </Button>
      </Form>
    </Card>
  );
}
