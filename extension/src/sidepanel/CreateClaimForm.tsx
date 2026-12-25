import { useEffect, useRef, useState } from 'react';
import { Button, Input, Typography, theme } from 'antd';
import { NETWORK_MESSAGE, errorText, type Api, type UiError } from '../api/http';
import type { Schemas } from '../api/types';
import { webUrl } from '../shared/config';
import { DOMAIN_LABEL, verdictText } from './labels';

type Domain = Schemas['Domain'];
type ClaimDetail = Schemas['ClaimDetail'];

/** `CreateClaimRequest.title`: 5 to 120 characters. */
export const TITLE_MIN = 5;
export const TITLE_MAX = 120;
/** The prototype's preselected domain (民生). */
const DEFAULT_DOMAIN: Domain = 'livelihood';
const DOMAINS = Object.keys(DOMAIN_LABEL) as Domain[];

export const MSG_TITLE_EMPTY = '请写明要核实的说法';
export const MSG_TITLE_SHORT = '说法太短，请写清楚谁在什么时候说了什么';
export const MSG_TITLE_LONG = `说法最多 ${TITLE_MAX} 个字`;

export function titleProblem(raw: string): string | null {
  const t = raw.trim();
  if (!t) return MSG_TITLE_EMPTY;
  // Counted in characters (code points), as the server counts runes and as the prefill is cut.
  const n = Array.from(t).length;
  if (n < TITLE_MIN) return MSG_TITLE_SHORT;
  if (n > TITLE_MAX) return MSG_TITLE_LONG;
  return null;
}

/**
 * 「发起核实」 inside the panel (FR-CL-2 with `via: plugin`; prototype `Main.dc.html`, 未匹配): the claim text
 * (prefilled with the page title, editable), the domain, and the page address attached as the source when the
 * settings allow it. For a `related` result the candidates above are the similar claims (E30). A guest gets the login prompt
 * (trigger `create_claim`) and nothing is sent.
 *
 * `sourceUrl` is what the form shows; `sourceAtClick` is asked again at the click, because the settings may have
 * changed since the lookup (E11, E12, E24: no address is sent then). Idempotency (conventions §6): one
 * `Idempotency-Key` per request body until it succeeds, so a retry after a lost answer never creates two claims and
 * a changed text gets a new key. On success the form is replaced by 「已创建说法」 with links to the website.
 */
export function CreateClaimForm({
  api,
  heading,
  initialTitle,
  sourceUrl,
  sourceNote,
  sourceAtClick,
  ensureUser,
  onCreated,
  userId,
}: {
  api: Api;
  /** The signed-in user, or null. */
  userId: string | null;
  heading: string;
  initialTitle: string;
  sourceUrl: string | null;
  /** Why no address is attached, when `sourceUrl` is null. */
  sourceNote: string | null;
  sourceAtClick: () => string | null;
  /** Resolves true for a signed-in user; for a guest it shows the login prompt and resolves false. */
  ensureUser: () => Promise<boolean>;
  onCreated: (detail: ClaimDetail) => void;
}) {
  const { token } = theme.useToken();
  const prefilled = Array.from(initialTitle.trim()).slice(0, TITLE_MAX).join('');
  const [title, setTitle] = useState(prefilled);
  const [domain, setDomain] = useState<Domain>(DEFAULT_DOMAIN);
  const [problem, setProblem] = useState<string | null>(null);
  const [error, setError] = useState<UiError | null>(null);
  const [busy, setBusy] = useState(false);
  const [created, setCreated] = useState<ClaimDetail | null>(null);
  const inFlight = useRef(false);
  const slot = useRef<{ body: string; key: string } | null>(null);
  // Bumped when the user changes: a late answer from before is dropped, the key slot starts empty (the typed text
  // stays, so a guest who signs in from the prompt does not lose it).
  const epoch = useRef(0);
  useEffect(() => {
    epoch.current += 1;
    inFlight.current = false;
    slot.current = null;
    setBusy(false);
    setError(null);
  }, [userId]);

  if (created) {
    const id = created.claim.id;
    return (
      <div
        data-testid="claim-created"
        style={{
          background: token.colorSuccessBg,
          borderRadius: token.borderRadiusLG,
          padding: 14,
          display: 'flex',
          flexDirection: 'column',
          gap: 6,
        }}
      >
        <Typography.Text strong>已创建说法，状态：{verdictText(created.claim)}</Typography.Text>
        <Typography.Text>你可以补充证据，或发起悬赏请人核实。</Typography.Text>
        <div style={{ display: 'flex', justifyContent: 'space-between' }}>
          <Typography.Link href={webUrl.claim(id)} target="_blank" rel="noreferrer">
            打开说法页
          </Typography.Link>
          <Typography.Link href={webUrl.createBounty(id)} target="_blank" rel="noreferrer">
            发起悬赏核实
          </Typography.Link>
        </div>
      </div>
    );
  }

  async function submit() {
    if (inFlight.current) return;
    inFlight.current = true;
    setBusy(true);
    setError(null);
    const at = epoch.current;
    try {
      // FR-AC-8: a guest gets the login prompt first (before any check of the text), and nothing is sent.
      if (!(await ensureUser())) return;
      const p = titleProblem(title);
      if (p) {
        setProblem(p);
        return;
      }
      const url = sourceAtClick();
      const body = {
        title: title.trim(),
        domain,
        ...(url ? { source_url: url } : {}),
        via: 'plugin' as const,
      };
      const text = JSON.stringify(body);
      if (slot.current?.body !== text) slot.current = { body: text, key: crypto.randomUUID() };
      const sent = slot.current;
      const r = await api
        .POST('/api/v1/claims', { headers: { 'Idempotency-Key': sent.key }, body })
        .catch(() => null);
      // Signed out or another account meanwhile: this answer belongs to nobody on screen now.
      if (at !== epoch.current) return;
      if (!r) {
        setError({ code: 'NETWORK', message: NETWORK_MESSAGE });
        return;
      }
      if (r.error) {
        // LOGIN_REQUIRED: the session handler already shows the login prompt.
        if (r.error.code !== 'LOGIN_REQUIRED') setError(r.error);
        return;
      }
      slot.current = null;
      setCreated(r.data);
      onCreated(r.data);
    } finally {
      if (at === epoch.current) {
        inFlight.current = false;
        setBusy(false);
      }
    }
  }

  return (
    <div
      data-testid="create-claim"
      style={{
        border: `2px solid ${token.colorPrimary}`,
        borderRadius: token.borderRadiusLG,
        padding: 14,
        display: 'flex',
        flexDirection: 'column',
        gap: 10,
        background: token.colorFillQuaternary,
      }}
    >
      <Typography.Text strong>{heading}</Typography.Text>
      <label style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
        <Typography.Text strong>要核实的说法</Typography.Text>
        <Input.TextArea
          aria-label="要核实的说法"
          placeholder="写清楚谁在什么时候说了什么"
          value={title}
          maxLength={TITLE_MAX}
          autoSize={{ minRows: 3 }}
          status={problem ? 'error' : undefined}
          onChange={(e) => {
            setTitle(e.target.value);
            setProblem(null);
            setError(null);
          }}
        />
      </label>
      <Typography.Text type="secondary">
        {prefilled ? '已从页面标题填入，可以修改。' : '直接输入要核实的说法。'}
      </Typography.Text>
      <div role="group" aria-label="领域" style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
        {DOMAINS.map((d) => (
          <Button
            key={d}
            type={domain === d ? 'primary' : 'default'}
            aria-pressed={domain === d}
            onClick={() => setDomain(d)}
          >
            {DOMAIN_LABEL[d]}
          </Button>
        ))}
      </div>
      <Typography.Text type="secondary" data-testid="create-claim-source">
        {sourceUrl ? `来源：${sourceUrl}（自动附上）` : `来源网址不会附上：${sourceNote ?? ''}`}
      </Typography.Text>
      <Typography.Text type="secondary">只受理可以查证的事实，观点、预测和广告不受理。</Typography.Text>
      <Button type="primary" size="large" loading={busy} onClick={() => void submit()}>
        发起核实
      </Button>
      {(problem || error) && (
        <Typography.Text role="alert" type="danger" strong>
          {problem ?? errorText(error!)}
        </Typography.Text>
      )}
    </div>
  );
}
