import { Button, Space, Spin, Typography, theme as antTheme } from 'antd';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useRef, useState } from 'react';
import { api, isApiError } from '../../api/client';
import { errorText, networkError, toUiError } from '../../api/errors';
import { asUiError, unwrap } from '../../api/query';
import type { components } from '../../api/schema';
import { useRequireLogin, useSession } from '../../auth/useSession';
import { useIntentKey } from '../../lib/intentKey';

type Evidence = components['schemas']['Evidence'];
type Wallet = components['schemas']['Wallet'];

/** The amounts the prototype offers (`Claim.dc.html`), all within `TipRequest.amount` (1 to 1000). */
const TIP_AMOUNTS = [10, 20, 50] as const;
const TIP_DEFAULT = 20;
/** Said after a tip whose result is unknown: the amount is locked, so a retry reuses the key and cannot tip twice. */
const UNKNOWN = '上次结果未知，请再次确认（不会重复打赏）';
/** Shown for 403 `details.reason` = `author_not_tippable` when the body has no message (CI-A-016 (4)). */
const NOT_TIPPABLE = '该证据的作者不能接受打赏';

/** True for the 403 of an author who is banned or an AI account (`details.reason` = `author_not_tippable`). */
function authorNotTippable(error: unknown): boolean {
  if (!isApiError(error) || error.code !== 'FORBIDDEN') return false;
  const d: unknown = error.details;
  return typeof d === 'object' && d !== null && (d as { reason?: unknown }).reason === 'author_not_tippable';
}

/**
 * 「打赏」 on one evidence item (FR-CL-6), laid out as in the prototype: the button, 「已收到打赏 N 积分」
 * (`tips_total`), and a row that opens below with the amounts 10, 20, 50, 「确认打赏 N 积分」 and the caller's
 * available points. Points go straight from the tipper's available balance to the author's (P-TIP); there is no
 * reputation effect and no undo, which the row says.
 *
 * The author never sees the button (the server refuses a tip on one's own evidence with 403). A guest gets the
 * login prompt (trigger `other`: the telemetry schema has no `tip` trigger). The balance is read only when the
 * row is opened; when it is below the amount nothing is sent and the row says how many points are missing. The
 * same evidence and amount keep the same `Idempotency-Key` until the tip succeeds, so a retry after a network
 * error never tips twice. After a result that is unknown (network error or 5xx) the amount is locked until a
 * retry settles it, so changing the amount and back cannot make a new key and tip twice; a 4xx unlocks it. A second
 * click while a request is in flight sends nothing. The local balance check uses only a finished fresh read.
 *
 * Refused tips (CI-A-016 (4)): 409 `CLAIM_FOLDED` (the evidence or its claim is folded) and 403 `FORBIDDEN` with
 * `details.reason` = `author_not_tippable` (the author is banned or an AI account) show the server's message in
 * this box, and the row stays open. Nothing is read again after a refusal: reading the claim or the list would
 * remove the folded item, and with it the message. The button is never hidden by guessing, because the page does
 * not know whether an author is an AI account.
 */
export function TipBox({ claimId, evidence }: { claimId: string; evidence: Evidence }) {
  const { status, user } = useSession();
  const guard = useRequireLogin();
  const qc = useQueryClient();
  const keys = useIntentKey();
  const { token } = antTheme.useToken();
  const [open, setOpen] = useState(false);
  const [amount, setAmount] = useState<number>(TIP_DEFAULT);
  const [busy, setBusy] = useState(false);
  const [note, setNote] = useState<{ ok: boolean; text: string } | null>(null);
  /** The amount of a tip whose result is unknown (network error or 5xx), or null. */
  const [uncertain, setUncertain] = useState<number | null>(null);
  const inFlight = useRef(false);

  const wallet = useQuery({
    queryKey: ['wallet'],
    queryFn: () => unwrap(api.GET('/api/v1/wallet')),
    enabled: open && status === 'user',
    staleTime: 0,
  });

  const own = status === 'user' && user?.id === evidence.author.id;
  const received = (
    <Typography.Text type="secondary" data-testid="tips-total">
      已收到打赏 {evidence.tips_total} 积分
    </Typography.Text>
  );
  if (own) return <div>{received}</div>;

  const available = wallet.data?.available;
  // A balance read before this row opened may be stale: check locally only against a finished fresh read.
  const freshAvailable = wallet.isSuccess && !wallet.isFetching ? available : undefined;
  const locked = uncertain !== null;

  const confirm = async () => {
    if (inFlight.current) return;
    if (!locked && freshAvailable !== undefined && amount > freshAvailable) {
      setNote({ ok: false, text: `积分不足，还差 ${amount - freshAvailable} 积分` });
      return;
    }
    inFlight.current = true;
    setBusy(true);
    setNote(null);
    const body = { amount };
    try {
      const { data, error, response } = await api.POST('/api/v1/evidences/{evidence_id}/tips', {
        params: {
          path: { evidence_id: evidence.id },
          header: { 'Idempotency-Key': keys.keyFor({ evidence_id: evidence.id, ...body }) },
        },
        body,
      });
      if (data) {
        keys.done();
        setUncertain(null);
        setOpen(false);
        setNote({ ok: true, text: `已打赏 ${data.amount} 积分给 ${evidence.author.nickname}` });
        qc.setQueryData<Wallet>(['wallet'], (old) =>
          old ? { ...old, available: data.available_after } : old,
        );
        void qc.invalidateQueries({ queryKey: ['claims', claimId, 'evidences'] });
        void qc.invalidateQueries({ queryKey: ['wallet'] });
        return;
      }
      const e = toUiError(error, response);
      // A 5xx may have committed the tip: keep the amount (and so the key) until a retry settles it.
      if ((e.status ?? 500) >= 500) {
        setUncertain(amount);
        setNote({ ok: false, text: `${errorText(e)}。${UNKNOWN}` });
        return;
      }
      // A 4xx was refused without effect: the amount may change again.
      keys.done();
      setUncertain(null);
      // ACCOUNT_FROZEN (CI-A-037 (7)): the wallet re-reads frozen_by_reconcile; the note shows the server's message.
      if (e.code === 'INSUFFICIENT_BALANCE' || e.code === 'ACCOUNT_FROZEN') void wallet.refetch();
      const serverSaid = isApiError(error) && error.message !== '';
      setNote({ ok: false, text: authorNotTippable(error) && !serverSaid ? NOT_TIPPABLE : errorText(e) });
    } catch {
      setUncertain(amount);
      setNote({ ok: false, text: `${networkError().message}。${UNKNOWN}` });
    } finally {
      inFlight.current = false;
      setBusy(false);
    }
  };

  return (
    <div data-testid="tip-box" style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
      <Space wrap>
        <Button
          aria-expanded={open}
          disabled={status === 'loading'}
          onClick={() =>
            guard('other', () => {
              setNote(null);
              setOpen((o) => !o);
            })
          }
        >
          打赏
        </Button>
        {received}
      </Space>
      {open && (
        <div
          data-testid="tip-row"
          style={{
            background: token.colorWarningBg,
            borderRadius: token.borderRadiusLG,
            padding: 12,
            display: 'flex',
            flexDirection: 'column',
            gap: 8,
          }}
        >
          <Typography.Text strong>打赏 {evidence.author.nickname}</Typography.Text>
          <Space wrap>
            {TIP_AMOUNTS.map((a) => (
              <Button
                key={a}
                type={amount === a ? 'primary' : 'default'}
                aria-pressed={amount === a}
                disabled={busy || (locked && a !== uncertain)}
                onClick={() => {
                  setAmount(a);
                  setNote(null);
                }}
              >
                {a}
              </Button>
            ))}
            <Button type="primary" loading={busy} onClick={() => void confirm()}>
              确认打赏 {amount} 积分
            </Button>
          </Space>
          <Typography.Text type="secondary">
            {available === undefined ? (
              wallet.isError ? (
                '可用积分暂时读不到。'
              ) : (
                <Spin size="small" />
              )
            ) : (
              `可用积分 ${available}。`
            )}
            积分直接转给对方，不影响信誉分，打赏后不可撤回。
            {/* CI-C-020: the balance shown is from the read before; say that the newer one failed, with 重试. */}
            {available !== undefined && wallet.isError && (
              <span data-testid="tip-wallet-refetch-error">
                {` 最新余额读取失败：${errorText(asUiError(wallet.error))} `}
                <Button
                  size="small"
                  type="link"
                  loading={wallet.isFetching}
                  onClick={() => void wallet.refetch()}
                >
                  重试
                </Button>
              </span>
            )}
          </Typography.Text>
        </div>
      )}
      {note && (
        <Typography.Text role="status" data-testid="tip-note" strong type={note.ok ? 'success' : 'danger'}>
          {note.text}
        </Typography.Text>
      )}
    </div>
  );
}
