import { useEffect, useRef, useState } from 'react';
import { Button, Input, Typography, theme } from 'antd';
import { NETWORK_MESSAGE, errorText, type Api } from '../api/http';
import type { Schemas } from '../api/types';
import { webUrl } from '../shared/config';
import { STANCE_LABEL } from './labels';

type Stance = Schemas['CreateEvidenceRequest']['stance'];

/** `CreateEvidenceRequest.body`: 1 to 1000 characters; `source_url`: at most 2048, `^https?://`. */
export const EVIDENCE_BODY_MAX = 1000;
export const SOURCE_URL_MAX = 2048;

export const MSG_STANCE = '请先选择支持或反驳';
export const MSG_BODY_EMPTY = '请用一句话说明这条证据';
export const MSG_BODY_LONG = `证据说明最长 ${EVIDENCE_BODY_MAX} 个字`;
export const MSG_LINK_EMPTY = '请粘贴来源链接';
export const MSG_LINK_SCHEME = '来源链接必须以 http:// 或 https:// 开头';
export const MSG_LINK_LONG = `来源链接最长 ${SOURCE_URL_MAX} 个字符`;
export const MSG_LINK_BAD = '来源链接格式不正确';
export const MSG_SENT = '已提交证据';

const STANCES: Stance[] = ['support', 'refute'];

/**
 * The source link as the contract takes it: trimmed, the scheme in lower case (the contract's pattern is
 * case-sensitive and a scheme is not). Null when empty.
 */
export function sourceUrlValue(raw: string): string | null {
  const t = raw.trim();
  if (!t) return null;
  const m = /^(https?):\/\//i.exec(t);
  return m ? `${m[1]!.toLowerCase()}${t.slice(m[1]!.length)}` : t;
}

/**
 * The first problem of the form, in the order of its fields, or null. In the panel the source is a link only (no
 * materials), so the link is required (E31); it is checked for its form and never fetched (E32).
 */
export function evidenceProblem(stance: Stance | null, body: string, link: string): string | null {
  if (!stance) return MSG_STANCE;
  const b = body.trim();
  if (!b) return MSG_BODY_EMPTY;
  // Counted in characters (code points), as the server counts runes.
  if (Array.from(b).length > EVIDENCE_BODY_MAX) return MSG_BODY_LONG;
  const url = sourceUrlValue(link);
  if (url === null) return MSG_LINK_EMPTY;
  if (!/^https?:\/\//.test(url)) return MSG_LINK_SCHEME;
  if (url.length > SOURCE_URL_MAX) return MSG_LINK_LONG;
  try {
    if (!new URL(url).hostname) return MSG_LINK_BAD;
  } catch {
    return MSG_LINK_BAD;
  }
  return null;
}

export type EvidenceField = 'stance' | 'body' | 'link';

/** The field a check message belongs to, so the message is shown next to it (E31: 「在字段旁提示」). */
export function fieldOf(message: string): EvidenceField {
  if (message === MSG_STANCE) return 'stance';
  if (message === MSG_BODY_EMPTY || message === MSG_BODY_LONG) return 'body';
  return 'link';
}

function FieldError({
  field,
  problem,
}: {
  field: EvidenceField;
  problem: { field: EvidenceField; text: string } | null;
}) {
  if (problem?.field !== field) return null;
  return (
    <Typography.Text role="alert" type="danger" data-testid={`evidence-error-${field}`}>
      {problem.text}
    </Typography.Text>
  );
}

/**
 * 「提交证据」 inside an opened claim card (CI-C-009 (4) option (b), prototype `Main.dc.html`, 已匹配): stance
 * (支持 / 反驳), one sentence, a source link, and 「提交证据」, through the existing `createEvidence` with no materials;
 * the line under the form sends the reader to the claim page for pictures and files.
 *
 * A guest gets the login prompt first (trigger `evidence`, FR-AC-8), before any check, and nothing is sent; what
 * they typed stays, so they can send it after signing in. One `Idempotency-Key` per request body until it succeeds
 * (conventions §6): a retry after a lost answer is the same request and never creates two items, a changed text
 * gets a new key. An answer that arrives after a sign-out, an account switch or for another claim is dropped. On
 * success the form is emptied, 「已提交证据」 is shown and `onSubmitted` lets the card read its evidence again.
 */
export function EvidenceForm({
  api,
  claimId,
  userId,
  waiting,
  onLoginPrompt,
  onSubmitted,
}: {
  api: Api;
  claimId: string;
  /** The signed-in user, or null for a guest. */
  userId: string | null;
  /** The session is restored or the user's claim is read: whether they may add evidence is not known yet. */
  waiting: boolean;
  onLoginPrompt: () => void;
  onSubmitted: () => void;
}) {
  const { token } = theme.useToken();
  const [stance, setStance] = useState<Stance | null>(null);
  const [body, setBody] = useState('');
  const [link, setLink] = useState('');
  /** A check of the form, shown next to its field. */
  const [problem, setProblem] = useState<{ field: EvidenceField; text: string } | null>(null);
  /** The server's answer (or the network failure), shown under the button. */
  const [status, setStatus] = useState<{ ok: boolean; text: string } | null>(null);
  const [busy, setBusy] = useState(false);
  const inFlight = useRef(false);
  const slot = useRef<{ body: string; key: string } | null>(null);
  // Bumped when the user or the claim changes: a late answer from before is dropped and the key slot starts empty.
  const epoch = useRef(0);
  const lastUser = useRef(userId);
  useEffect(() => {
    epoch.current += 1;
    inFlight.current = false;
    slot.current = null;
    setBusy(false);
    setStatus(null);
    setProblem(null);
    // A signed-in user's draft is theirs: it goes when they sign out or another account takes over. A guest's draft
    // stays, so they can send it after signing in from the prompt.
    if (lastUser.current !== null && lastUser.current !== userId) {
      setStance(null);
      setBody('');
      setLink('');
    }
    lastUser.current = userId;
  }, [claimId, userId]);

  function edited() {
    setStatus(null);
    setProblem(null);
  }

  async function submit() {
    if (inFlight.current || waiting) return;
    // FR-AC-8: a guest gets the login prompt first (before any check of the text), and nothing is sent.
    if (userId === null) {
      onLoginPrompt();
      return;
    }
    const p = evidenceProblem(stance, body, link);
    if (p) {
      setProblem({ field: fieldOf(p), text: p });
      return;
    }
    const req = { stance: stance!, body: body.trim(), source_url: sourceUrlValue(link)! };
    const text = JSON.stringify(req);
    if (slot.current?.body !== text) slot.current = { body: text, key: crypto.randomUUID() };
    const sent = slot.current;
    inFlight.current = true;
    setBusy(true);
    setStatus(null);
    const at = epoch.current;
    const r = await api
      .POST('/api/v1/claims/{claim_id}/evidences', {
        path: { claim_id: claimId },
        headers: { 'Idempotency-Key': sent.key },
        body: req,
      })
      .catch(() => null);
    // Signed out, another account, or another claim meanwhile: this answer belongs to nobody on screen now.
    if (at !== epoch.current) return;
    inFlight.current = false;
    setBusy(false);
    if (!r) {
      setStatus({ ok: false, text: NETWORK_MESSAGE });
      return;
    }
    if (r.error) {
      // LOGIN_REQUIRED: the session handler already shows the login prompt.
      if (r.error.code !== 'LOGIN_REQUIRED') setStatus({ ok: false, text: errorText(r.error) });
      return;
    }
    if (slot.current === sent) slot.current = null;
    setStance(null);
    setBody('');
    setLink('');
    setStatus({ ok: true, text: MSG_SENT });
    onSubmitted();
  }

  return (
    <div
      data-testid="evidence-form"
      style={{
        border: `1px solid ${token.colorBorderSecondary}`,
        borderRadius: token.borderRadiusLG,
        padding: 12,
        display: 'flex',
        flexDirection: 'column',
        gap: 8,
      }}
    >
      <Typography.Text strong>提交证据</Typography.Text>
      <div role="group" aria-label="立场" style={{ display: 'flex', gap: 8 }}>
        {STANCES.map((s) => (
          <Button
            key={s}
            style={{ flex: 1 }}
            size="large"
            type={stance === s ? 'primary' : 'default'}
            aria-pressed={stance === s}
            disabled={busy}
            onClick={() => {
              setStance(s);
              edited();
            }}
          >
            {STANCE_LABEL[s]}
          </Button>
        ))}
      </div>
      <FieldError field="stance" problem={problem} />
      <Input.TextArea
        aria-label="证据说明"
        placeholder="用一句话说明这条证据能证明什么"
        value={body}
        autoSize={{ minRows: 2 }}
        disabled={busy}
        status={problem?.field === 'body' ? 'error' : undefined}
        aria-invalid={problem?.field === 'body'}
        onChange={(e) => {
          setBody(e.target.value);
          edited();
        }}
      />
      <FieldError field="body" problem={problem} />
      <Input
        aria-label="证据链接"
        placeholder="粘贴来源链接"
        size="large"
        value={link}
        disabled={busy}
        status={problem?.field === 'link' ? 'error' : undefined}
        aria-invalid={problem?.field === 'link'}
        onChange={(e) => {
          setLink(e.target.value);
          edited();
        }}
        onPressEnter={() => void submit()}
      />
      <FieldError field="link" problem={problem} />
      <Button type="primary" size="large" loading={busy} disabled={waiting} onClick={() => void submit()}>
        提交证据
      </Button>
      {status && (
        <Typography.Text
          role={status.ok ? 'status' : 'alert'}
          strong
          type={status.ok ? 'success' : 'danger'}
          data-testid="evidence-form-status"
        >
          {status.text}
        </Typography.Text>
      )}
      <Typography.Text type="secondary">
        要上传图片或文件，请到
        <Typography.Link href={webUrl.claim(claimId)} target="_blank" rel="noreferrer">
          说法页
        </Typography.Link>
        提交。
      </Typography.Text>
    </div>
  );
}
