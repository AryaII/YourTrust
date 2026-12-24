import { Button, Space, Spin, Typography, theme as antTheme } from 'antd';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useRef, useState } from 'react';
import { api } from '../../api/client';
import { errorText, networkError, toUiError } from '../../api/errors';
import { unwrap } from '../../api/query';
import type { components } from '../../api/schema';
import { useRequireLogin, useSession } from '../../auth/useSession';
import { useIntentKey } from '../../lib/intentKey';

type Evidence = components['schemas']['Evidence'];

/** The amounts the prototype offers (`Claim.dc.html`), all within `TipRequest.amount` (1 to 1000). */
const TIP_AMOUNTS = [10, 20, 50] as const;
const TIP_DEFAULT = 20;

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
 * error never tips twice; a second click while a request is in flight sends nothing.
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

  const confirm = async () => {
    if (inFlight.current) return;
    if (available !== undefined && amount > available) {
      setNote({ ok: false, text: `积分不足，还差 ${amount - available} 积分` });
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
        setOpen(false);
        setNote({ ok: true, text: `已打赏 ${data.amount} 积分给 ${evidence.author.nickname}` });
        void qc.invalidateQueries({ queryKey: ['claims', claimId, 'evidences'] });
        void qc.invalidateQueries({ queryKey: ['wallet'] });
        return;
      }
      const e = toUiError(error, response);
      if (e.code === 'INSUFFICIENT_BALANCE') void wallet.refetch();
      setNote({ ok: false, text: errorText(e) });
    } catch {
      setNote({ ok: false, text: networkError().message });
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
                disabled={busy}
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
