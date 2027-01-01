import { useEffect, useRef, useState } from 'react';
import { Alert, Button, Col, Form, Input, Row, Space, Typography, theme } from 'antd';
import type { Rule } from 'antd/es/form';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useNavigate, useSearchParams } from 'react-router-dom';
import { api } from '../api/client';
import type { components } from '../api/schema';
import { networkError, toUiError } from '../api/errors';
import { newIdempotencyKey } from '../api/query';
import { applyFieldErrors } from '../auth/formErrors';
import { DOMAIN_LABEL, verdictText, type ClaimSummary, type Domain } from '../lib/claimLabels';
import {
  charLength,
  firstChars,
  MAX_KEYWORD_LENGTH,
  sourceUrlError,
  titleError,
  TITLE_MAX,
  TITLE_MIN,
} from '../lib/claimRules';
import { checkUrlInput, domainHash, SIMILAR_UNAVAILABLE_MESSAGE } from '../lib/urlInput';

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

/**
 * The URL query (lookupClaims): claims bound to the URL first, then the related candidates by rank. `unavailable`:
 * the server could not compute the related claims now (CI-B-036 (1)); the list then holds the exact matches only.
 */
type UrlSimilar = { items: ClaimSummary[]; unavailable: boolean };

async function similarByUrl(url: string, host: string): Promise<UrlSimilar> {
  try {
    const { data } = await api.POST('/api/v1/claims/lookup', {
      body: { url, domain_hash: await domainHash(host) },
    });
    if (!data) return { items: [], unavailable: false };
    const related = [...data.candidates].sort((a, b) => a.rank - b.rank).map((c) => c.claim);
    const items = [...data.exact, ...related].filter((c) => c.status === 'normal').slice(0, SIMILAR_SHOWN);
    return { items, unavailable: data.similar_unavailable === true };
  } catch {
    return { items: [], unavailable: false };
  }
}

const DOMAINS = Object.keys(DOMAIN_LABEL) as Domain[];
const DOMAIN_LABEL_ID = 'create-claim-domain-label';

/**
 * 领域 as the prototype draws it: nine buttons in one group named 「领域」, the chosen one pressed (`aria-pressed`).
 * They wrap, so a phone shows them on two or three lines instead of one wide row. Form.Item passes `id`, `value`
 * and `onChange`, and on a failed check `aria-invalid` and `aria-describedby` (the error text): both go on the group,
 * so a screen reader hears 「请选择领域」 with it, as it did with the old select. `autoInsertSpace={false}`: Ant Design
 * would otherwise show 「民 生」 for a two-character label.
 */
function DomainPicker({
  id,
  value,
  onChange,
  'aria-invalid': invalid,
  'aria-describedby': describedBy,
}: {
  id?: string;
  value?: Domain;
  onChange?: (d: Domain) => void;
  'aria-invalid'?: boolean | 'true' | 'false';
  'aria-describedby'?: string;
}) {
  return (
    <div
      id={id}
      role="group"
      aria-labelledby={DOMAIN_LABEL_ID}
      aria-invalid={invalid}
      aria-describedby={describedBy}
      data-testid="domain-picker"
      style={{ display: 'flex', flexWrap: 'wrap', gap: 8 }}
    >
      {DOMAINS.map((d) => {
        const on = value === d;
        return (
          <Button
            key={d}
            type={on ? 'primary' : 'default'}
            aria-pressed={on}
            autoInsertSpace={false}
            onClick={() => onChange?.(d)}
            style={{ height: 44, padding: '0 16px', fontWeight: on ? 700 : 400 }}
          >
            {DOMAIN_LABEL[d]}
          </Button>
        );
      })}
    </div>
  );
}

/**
 * 发起之后 and 怎样写标题 (prototype `Create.dc.html`). Line 1 says 「登录用户」 where the prototype says 「任何人」:
 * every write needs a login (PRD v1.4 访客规则, FR-AC-8). Line 2 is `CreateClaimRequest.source_url` (bind the URL to
 * the new claim) and the exact match of the side panel's lookup; line 4 is C1 and FR-RV-4.
 */
function AfterCreate() {
  const { token } = theme.useToken();
  return (
    <aside
      data-testid="after-create"
      style={{
        background: token.colorFillAlter,
        borderRadius: 10,
        padding: 20,
        display: 'flex',
        flexDirection: 'column',
        gap: 12,
      }}
    >
      <Typography.Text strong>发起之后</Typography.Text>
      <span>1. 生成说法页，登录用户都可以投可信度票、提交证据、评论。</span>
      <span>2. 填了网址的话，这个网页会关联到说法；之后别人打开同一网页，插件会显示它。</span>
      <span>3. 想更快查清，可以在说法页发悬赏，请人或 UTrust AI 核实。</span>
      <span>4. 证据足够后进入评审，先给出暂定结论，观察期后成为定论。</span>
      <Typography.Text strong>怎样写标题</Typography.Text>
      <span>
        写成一句可以判断真假的陈述，例如「本市本周末全城停水 48 小时」。不要写成问题，也不要带评价。
      </span>
    </aside>
  );
}

/**
 * Route `/claims/new` (FR-CL-2 发起说法), signed-in users only (FR-AC-8, trigger `create_claim`). It is reached
 * from the top navigation, the hot list and the search results. Laid out as the prototype `Create.dc.html`: the form
 * on the left (title with the count line under it, 领域 as buttons, URL, the similar-claims notice, the button, the
 * error, the rule line), 发起之后 and 怎样写标题 on the right. The prototype's 「演示用：填入示例」 is a demo control;
 * its success line is not shown because the page opens the new claim instead. 社区规则 is plain text: there is no
 * rules page yet.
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

  const rawTitle = (Form.useWatch('title', form) as string | undefined) ?? initialTitle;
  const title = rawTitle.trim();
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
    queryFn: () =>
      urlCheck.ok
        ? similarByUrl(urlCheck.url, urlCheck.host)
        : Promise.resolve({ items: [], unavailable: false }),
    enabled: debouncedUrl !== '' && urlCheck.ok && sourceUrlError(debouncedUrl) === null,
    // CI-B-036 (1): an answer without its related claims is not kept for a minute; the URL is asked again when used.
    staleTime: (q) => (q.state.data?.unavailable ? 0 : SIMILAR_STALE_MS),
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
  const urlCurrent = debouncedUrl === url && url !== '';
  if (urlCurrent) add(byUrl.data?.items);
  const similarUnavailable = urlCurrent && byUrl.data?.unavailable === true;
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

  // The count line under the title (prototype: 「N / 120，至少 5 个字」), in characters as the server counts them.
  // Trimmed, as `titleError` and the server count it.
  const titleLength = charLength(title);

  return (
    <Row gutter={[48, 24]}>
      <Col xs={24} lg={16} style={{ minWidth: 0 }}>
        <Space direction="vertical" size={18} style={{ width: '100%' }}>
          <Typography.Title level={1} style={{ margin: 0, fontSize: 28 }}>
            发起核实
          </Typography.Title>
          <Typography.Text type="secondary">
            把一条可以查证的说法提交出来，大家一起投票、找证据。发起不花积分。
          </Typography.Text>
          <Form<CreateForm>
            form={form}
            layout="vertical"
            requiredMark={false}
            initialValues={{ title: initialTitle, source_url: initialUrl }}
            onFinish={(v) => void onFinish(v, titleAnswered)}
            onValuesChange={() => setAlert(null)}
          >
            <Form.Item
              label={<b>说法标题</b>}
              name="title"
              rules={[rule(titleError)]}
              extra={
                <span data-testid="title-count">{`${titleLength} / ${TITLE_MAX}，至少 ${TITLE_MIN} 个字`}</span>
              }
            >
              {/* `count` stops typing at 120 characters (code points); a native maxlength counts UTF-16 units and
                  would stop at 60 emoji. One line: Enter submits the form (the old text area took a line break,
                  which a title cannot hold anyway). */}
              <Input
                count={{
                  max: TITLE_MAX,
                  strategy: charLength,
                  exceedFormatter: (txt, { max }) => firstChars(txt, max),
                }}
                placeholder="用一句话写清要核实的说法"
                style={{ height: 44 }}
              />
            </Form.Item>
            <Form.Item
              label={<b id={DOMAIN_LABEL_ID}>领域</b>}
              name="domain"
              rules={[{ required: true, message: '请选择领域' }]}
            >
              <DomainPicker />
            </Form.Item>
            <Form.Item label={<b>网址（可选）</b>} name="source_url" rules={[rule(sourceUrlError)]}>
              <Input placeholder="出现这条说法的网页地址，填了会自动关联到新说法" style={{ height: 44 }} />
            </Form.Item>

            {hasSimilar && (
              <Alert
                type="warning"
                data-testid="similar-claims"
                message={<b>已有相似说法，先看看</b>}
                description={
                  <Space direction="vertical" style={{ width: '100%' }}>
                    {shown.map((c) => (
                      <div
                        key={c.id}
                        style={{
                          display: 'flex',
                          justifyContent: 'space-between',
                          gap: 16,
                          flexWrap: 'wrap',
                        }}
                      >
                        <Link to={`/claims/${c.id}`}>{c.title}</Link>
                        <Typography.Text type="secondary">
                          {`${DOMAIN_LABEL[c.domain] ?? c.domain} · ${verdictText(c)}`}
                        </Typography.Text>
                      </div>
                    ))}
                    <Typography.Text type="secondary">都不是你要的？可以继续发起。</Typography.Text>
                  </Space>
                }
                style={{ marginBottom: 18 }}
              />
            )}
            {similarUnavailable && (
              // CI-B-036 (1): the related claims for this URL could not be looked up now; creating is never blocked.
              <Space data-testid="similar-unavailable" style={{ marginBottom: 18 }} wrap>
                <Typography.Text type="secondary">{SIMILAR_UNAVAILABLE_MESSAGE}</Typography.Text>
                <Button size="small" loading={byUrl.isFetching} onClick={() => void byUrl.refetch()}>
                  重试
                </Button>
              </Space>
            )}

            <Button
              type="primary"
              htmlType="submit"
              size="large"
              block
              loading={submitting}
              autoInsertSpace={false}
              style={{ height: 48, fontWeight: 700 }}
            >
              {hasSimilar ? '仍然发起' : '发起'}
            </Button>
            {alert && (
              <Alert
                type="error"
                showIcon
                message={alert}
                data-testid="form-alert"
                style={{ marginTop: 12 }}
              />
            )}
          </Form>
          <Typography.Text type="secondary" data-testid="create-rule">
            发起即表示遵守社区规则：不涉及人肉搜索或他人隐私。
          </Typography.Text>
        </Space>
      </Col>
      <Col xs={24} lg={8}>
        <AfterCreate />
      </Col>
    </Row>
  );
}
