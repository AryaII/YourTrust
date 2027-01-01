import { Alert, Button, Input, Popconfirm, Spin, Steps, Tag, Typography, theme } from 'antd';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useRef, useState, type ReactNode } from 'react';
import { Link, useParams } from 'react-router-dom';
import { api, session } from '../api/client';
import { errorText, networkError, toUiError } from '../api/errors';
import { asUiError, unwrap } from '../api/query';
import { useSession } from '../auth/useSession';
import { QueryError, RefetchError } from '../components/QueryError';
import { bountyKey } from '../components/bounty/useBountyAction';
import { charLength } from '../lib/claimRules';
import { useIntentKey } from '../lib/intentKey';
import {
  KIND_LABEL,
  RECUSE_REASON,
  ROLE_LABEL,
  RULES,
  STATEMENT,
  VOTE_CHOICES,
  VOTE_LABEL,
  VOTE_REASON,
  arbitrationKey,
  currentRound,
  deadlineNote,
  outcomeText,
  ratioText,
  steps,
  textError,
  type ArbVote,
  type ArbitrationView,
  type TextRule,
} from '../lib/arbitrationRules';
import { formatTime } from '../lib/time';

/** Said after an action whose result is unknown (network error or 5xx): the same key replays the first answer. */
const UNKNOWN = '结果未知，请再次提交确认（同一操作只会生效一次）';

type Sent = { ok: true } | { ok: false; form?: string; field?: string } | null;
type Key = ReturnType<typeof useIntentKey>;
type Sender = ReturnType<typeof useSend>;
type Call = (key: string) => Promise<{ data?: unknown; error?: unknown; response: Response }>;

/**
 * Sends one action of the case with its `Idempotency-Key` (conventions §6) and applies the answer: an
 * `ArbitrationView` replaces the page's copy. 5xx or network → the key is kept, so the next click replays; a 4xx
 * ends the intent, and a 403, 404 or 409 also reads the case again (its state moved). An answer that arrives after
 * a sign-out or an account switch is dropped (null).
 */
function useSend(id: string) {
  const qc = useQueryClient();
  const inFlight = useRef(false);
  const [busy, setBusy] = useState(false);
  const send = async (key: Key, body: unknown, call: Call): Promise<Sent> => {
    if (inFlight.current) return null;
    const by = session.getState().user?.id ?? null;
    const same = () => (session.getState().user?.id ?? null) === by;
    inFlight.current = true;
    setBusy(true);
    try {
      const r = await call(key.keyFor(body));
      if (!same()) return null;
      if (r.data !== undefined) {
        key.done();
        if (typeof r.data === 'object' && r.data !== null && 'allowed_actions' in r.data)
          qc.setQueryData(arbitrationKey(id), r.data as ArbitrationView);
        else void qc.invalidateQueries({ queryKey: arbitrationKey(id) });
        return { ok: true };
      }
      const e = toUiError(r.error, r.response);
      const status = e.status ?? 500;
      if (status >= 500 || e.code === 'REQUEST_IN_PROGRESS')
        return { ok: false, form: `${errorText(e)}。${UNKNOWN}` };
      key.done();
      if (status === 403 || status === 404 || status === 409)
        void qc.invalidateQueries({ queryKey: arbitrationKey(id) });
      const f = e.fields[0];
      return f ? { ok: false, field: f.message } : { ok: false, form: errorText(e) };
    } catch {
      return same() ? { ok: false, form: `${networkError().message}。${UNKNOWN}` } : null;
    } finally {
      inFlight.current = false;
      setBusy(false);
    }
  };
  return { send, busy };
}

function Box({ title, children, testId }: { title: ReactNode; children: ReactNode; testId?: string }) {
  const { token } = theme.useToken();
  return (
    <section
      data-testid={testId}
      style={{
        border: `1px solid ${token.colorBorder}`,
        borderRadius: 10,
        padding: 12,
        display: 'flex',
        flexDirection: 'column',
        gap: 6,
      }}
    >
      <Typography.Text strong>{title}</Typography.Text>
      {children}
    </section>
  );
}

/** A text field with its count and error, and the button that sends it (statement, vote reason, recusal reason). */
function TextForm({
  label,
  placeholder,
  rule,
  button,
  busy,
  onSend,
  before,
  confirm,
}: {
  label: string;
  placeholder: string;
  rule: TextRule;
  button: string;
  busy: boolean;
  onSend: (text: string) => Promise<Sent>;
  before?: ReactNode;
  /** Asked before sending an action that cannot be undone. */
  confirm?: string;
}) {
  const [text, setText] = useState('');
  const [err, setErr] = useState<{ field?: string; form?: string }>({});
  const go = async () => {
    const e = textError(text, rule);
    if (e) return setErr({ field: e });
    setErr({});
    const r = await onSend(text.trim());
    if (r?.ok) setText('');
    else if (r) setErr({ field: r.field, form: r.form });
  };
  const btn = (
    <Button
      type="primary"
      loading={busy}
      onClick={confirm ? undefined : () => void go()}
      style={{ alignSelf: 'flex-start' }}
    >
      {button}
    </Button>
  );
  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
      {before}
      <Input.TextArea
        aria-label={label}
        placeholder={placeholder}
        value={text}
        rows={4}
        status={err.field ? 'error' : undefined}
        onChange={(e) => {
          setText(e.target.value);
          setErr({});
        }}
      />
      <Typography.Text type="secondary">{`${charLength(text.trim())} / ${rule.max} 字，至少 ${rule.min} 字`}</Typography.Text>
      {err.field && <Typography.Text type="danger">{err.field}</Typography.Text>}
      {confirm ? (
        <Popconfirm title={confirm} okText="确认" cancelText="取消" onConfirm={() => void go()}>
          {btn}
        </Popconfirm>
      ) : (
        btn
      )}
      {err.form && (
        <Typography.Text type="danger" strong role="alert">
          {err.form}
        </Typography.Text>
      )}
    </div>
  );
}

/** 双方陈述: who wrote what. Before the statement step is over a reader sees only their own (CI-A-022 (4)). */
function Statements({ v }: { v: ArbitrationView }) {
  const early = v.status === 'accepted' || v.status === 'awaiting_statements';
  const text = (s: string | null, mine: boolean, defaulted: boolean) => {
    if (s)
      return <Typography.Paragraph style={{ whiteSpace: 'pre-wrap', margin: 0 }}>{s}</Typography.Paragraph>;
    if (mine && early) return <Typography.Text type="secondary">你还没有提交陈述</Typography.Text>;
    if (early) return <Typography.Text type="secondary">陈述期结束后可见</Typography.Text>;
    return (
      <Typography.Text type="secondary">
        {defaulted ? '没有在期限内提交，视为败诉' : '没有陈述'}
      </Typography.Text>
    );
  };
  const applicantMine = v.my_role === 'taker' || v.my_role === 'dissenter';
  if (v.kind === 'review')
    return (
      <Box title="申请人陈述" testId="arb-statement-applicant">
        {text(v.applicant_statement, applicantMine, v.applicant_defaulted)}
      </Box>
    );
  return (
    <div style={{ display: 'flex', gap: 16, flexWrap: 'wrap' }}>
      <div style={{ flex: '1 1 280px' }}>
        <Box title="发起人陈述" testId="arb-statement-respondent">
          {text(v.respondent_statement, v.my_role === 'poster', v.respondent_defaulted)}
        </Box>
      </div>
      <div style={{ flex: '1 1 280px' }}>
        <Box title="接单人陈述" testId="arb-statement-applicant">
          {text(v.applicant_statement, applicantMine, v.applicant_defaulted)}
        </Box>
      </div>
    </div>
  );
}

const RESPONSE = { accept: '已接受', reject: '已拒绝' } as const;

/** 调解 (FR-AR-3, E8): the current round's ratio, both answers, and 接受 / 拒绝 when the server allows them. */
function Mediation({ v, id, sender }: { v: ArbitrationView; id: string; sender: Sender }) {
  const key = useIntentKey();
  const { send, busy } = sender;
  const [err, setErr] = useState<string | null>(null);
  const r = currentRound(v);
  if (v.kind !== 'bounty' || v.status !== 'mediating' || !r) return null;
  const respond = async (response: 'accept' | 'reject') => {
    setErr(null);
    const body = { response };
    // The intent is the answer to this round: a later round with the same answer gets a new key (review 1).
    const out = await send(key, { round: r.n, response }, (k) =>
      api.POST('/api/v1/arbitrations/{arbitration_id}/mediation', {
        params: { path: { arbitration_id: id }, header: { 'Idempotency-Key': k } },
        body,
      }),
    );
    if (out && !out.ok) setErr(out.form ?? out.field ?? null);
  };
  const party = v.my_role === 'poster' || v.my_role === 'taker';
  return (
    <section
      data-testid="arb-mediation"
      style={{
        background: '#fdf0d5',
        borderRadius: 10,
        padding: 12,
        display: 'flex',
        flexDirection: 'column',
        gap: 8,
      }}
    >
      <Typography.Text strong>{`第 ${r.n} / 3 次调解方案（系统提议）`}</Typography.Text>
      <Typography.Text>{`${ratioText(r.ratio)}，双方信誉都不受影响，不收补偿。`}</Typography.Text>
      <Typography.Text type="secondary">
        {party
          ? `你：${r.my_response ? RESPONSE[r.my_response] : '未回应'} · 对方：${r.other_response ? RESPONSE[r.other_response] : '未回应'}。任一方接受即按此方案结案；双方都拒绝才进入下一次调解。`
          : '任一方接受即按此方案结案；3 次都被双方拒绝后由仲裁组裁决。'}
      </Typography.Text>
      <div style={{ display: 'flex', gap: 10, flexWrap: 'wrap' }}>
        {v.allowed_actions.includes('mediation_accept') && (
          <Button type="primary" loading={busy} onClick={() => void respond('accept')}>
            接受调解
          </Button>
        )}
        {v.allowed_actions.includes('mediation_reject') && (
          <Button loading={busy} onClick={() => void respond('reject')}>
            拒绝，继续仲裁
          </Button>
        )}
      </div>
      {err && (
        <Typography.Text type="danger" strong role="alert">
          {err}
        </Typography.Text>
      )}
    </section>
  );
}

/** 仲裁组: each member, recused or not; vote and signed reason only once the case is closed (CI-A-023 (2)). */
function Members({ v }: { v: ArbitrationView }) {
  const closed = v.status === 'closed';
  return (
    <Box title="仲裁组" testId="arb-members">
      {v.members.length === 0 && (
        <Typography.Text type="secondary">正在指派 3 名与双方无利益关系的仲裁员</Typography.Text>
      )}
      {v.members.map((m, i) => (
        <div
          key={`${m.nickname}-${i}`}
          data-testid="arb-member"
          style={{ display: 'flex', flexDirection: 'column' }}
        >
          <span>
            <Typography.Text strong>{m.nickname}</Typography.Text>{' '}
            {m.status === 'recused' ? (
              <Tag>已回避</Tag>
            ) : closed ? (
              <Tag color={m.vote ? 'blue' : undefined}>{m.vote ? VOTE_LABEL[m.vote] : '未投票'}</Tag>
            ) : (
              <Tag>{m.voted ? '已投票' : '未投票'}</Tag>
            )}
          </span>
          {closed && m.reason && (
            <Typography.Paragraph
              style={{ whiteSpace: 'pre-wrap', margin: 0 }}
            >{`理由：${m.reason}`}</Typography.Paragraph>
          )}
        </div>
      ))}
      {!closed && v.members.length > 0 && (
        <Typography.Text type="secondary">
          投票互相不可见；结案后，每位仲裁员的投票和理由署名公开。
        </Typography.Text>
      )}
    </Box>
  );
}

/** 裁决 (FR-AR-2, A7): two choices by kind and the signed reason. */
function VoteForm({ v, id, sender }: { v: ArbitrationView; id: string; sender: Sender }) {
  const key = useIntentKey();
  const { send, busy } = sender;
  const [vote, setVote] = useState<ArbVote | null>(null);
  const [voteErr, setVoteErr] = useState<string | null>(null);
  return (
    <Box title="你的裁决" testId="arb-vote">
      <TextForm
        label="裁决理由"
        placeholder="写明依据了哪些陈述和证据。理由将在结案后署名公开"
        rule={VOTE_REASON}
        button="提交裁决"
        busy={busy}
        before={
          <>
            <div role="group" aria-label="裁决" style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
              {VOTE_CHOICES[v.kind].map((c) => (
                <Button
                  key={c.value}
                  type={vote === c.value ? 'primary' : 'default'}
                  aria-pressed={vote === c.value}
                  autoInsertSpace={false}
                  onClick={() => {
                    setVote(c.value);
                    setVoteErr(null);
                  }}
                >
                  {c.label}
                </Button>
              ))}
            </div>
            {voteErr && <Typography.Text type="danger">{voteErr}</Typography.Text>}
          </>
        }
        onSend={async (reason) => {
          if (!vote) {
            setVoteErr('请选择裁决');
            return null;
          }
          const body = { vote, reason };
          return send(key, body, (k) =>
            api.POST('/api/v1/arbitrations/{arbitration_id}/vote', {
              params: { path: { arbitration_id: id }, header: { 'Idempotency-Key': k } },
              body,
            }),
          );
        }}
      />
    </Box>
  );
}

/**
 * Route `/arbitrations/:arbitrationId` (login only): one case for its parties and its active arbitrators
 * (`getArbitration`), laid out as the prototype `Arbitration.dc.html` (FR-AR-1…6, FR-RV-8). Reached from the bounty
 * page (`BountyDetail.arbitration_id`).
 * - Head: kind, my role, the bounty's or the claim's title (a link), the rules of the kind, the steps, the current
 *   deadline and what passing it means.
 * - 陈述: both statements (kind `review`: the applicant's); `submitStatement` when `allowed_actions` has `statement`.
 * - 调解: the round's ratio and both answers; `respondMediation` accept / reject when allowed.
 * - Arbitrators: `voteArbitration` (two choices by kind, signed reason) and `recuseArbitrator` (with a confirm; the
 *   case closes to them afterwards, so the page says so instead of reading it again).
 * - Closed: the result (`outcome`, `closed_by`, the default flags, `compensation`) and each member's vote and reason.
 * Not built (no contract): the prototype's list of my cases, the AI 证据要点整理 box, the extra evidence link of a
 * statement, the 仲裁记录 log, and points in the mediation line (the contract gives the ratio).
 */
export default function ArbitrationPage() {
  const { arbitrationId = '' } = useParams();
  // The router keeps the page mounted when only the id changes: a new case gets fresh keys, forms and notes.
  return <ArbitrationCase key={arbitrationId} arbitrationId={arbitrationId} />;
}

function ArbitrationCase({ arbitrationId }: { arbitrationId: string }) {
  const q = useQuery({
    queryKey: arbitrationKey(arbitrationId),
    queryFn: () =>
      unwrap(
        api.GET('/api/v1/arbitrations/{arbitration_id}', {
          params: { path: { arbitration_id: arbitrationId } },
        }),
      ),
  });
  const statementKey = useIntentKey();
  const recuseKey = useIntentKey();
  // One sender for every action of the case: one request at a time (review 4).
  const sender = useSend(arbitrationId);
  const { send, busy } = sender;
  const [recused, setRecused] = useState<string | null>(null);
  const owner = useSession().user?.id ?? null;
  const v = q.data;
  const bounty = useQuery({
    queryKey: bountyKey(v?.bounty_id ?? ''),
    queryFn: () =>
      unwrap(api.GET('/api/v1/bounties/{bounty_id}', { params: { path: { bounty_id: v!.bounty_id! } } })),
    enabled: !!v?.bounty_id,
  });
  const claim = useQuery({
    queryKey: ['claims', v?.claim_id ?? '', 'detail'],
    queryFn: () =>
      unwrap(api.GET('/api/v1/claims/{claim_id}', { params: { path: { claim_id: v!.claim_id! } } })),
    enabled: !!v?.claim_id && !v?.bounty_id,
  });

  if (recused !== null && recused === owner)
    return (
      <Alert
        type="success"
        showIcon
        data-testid="arb-recused"
        message="你已回避这个案件"
        description="系统会补派一名仲裁员。回避后你不能再查看或进入这个案件。"
      />
    );
  if (q.isPending) return <Spin />;
  // CI-C-020: the whole-page box only when there is nothing to show; otherwise the bar above the case.
  // A 404 replaces the case, also one on screen (no vote or statement on a case the server does not show).
  if (q.isError && asUiError(q.error).status === 404) return <QueryError error={q.error} />;
  if (q.isLoadingError) return <QueryError error={q.error} onRetry={() => void q.refetch()} />;
  if (!v) return null;

  const title = v.bounty_id ? bounty.data?.bounty.claim.title : claim.data?.claim.title;
  const link = v.bounty_id ? `/bounties/${v.bounty_id}` : `/claims/${v.claim_id}`;
  const st = steps(v.kind);
  const at = Math.max(
    0,
    st.findIndex((s) => s.status === v.status),
  );
  const can = (a: ArbitrationView['allowed_actions'][number]) => v.allowed_actions.includes(a);
  const result = outcomeText(v);
  const note = deadlineNote(v);

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 14, maxWidth: 960 }}>
      <RefetchError query={q} />
      <div>
        <Typography.Text type="secondary" data-testid="arb-meta">
          {`${KIND_LABEL[v.kind]} · 你的身份：${ROLE_LABEL[v.my_role]}${
            v.kind === 'bounty' && v.compensation_hold > 0
              ? ` · 补偿金 ${v.compensation_hold} 积分（发布悬赏时已冻结）`
              : ''
          }`}
        </Typography.Text>
        <Typography.Title level={1} style={{ margin: 0, fontSize: 28 }}>
          <Link to={link}>{title ?? (v.bounty_id ? '查看悬赏' : '查看说法')}</Link>
        </Typography.Title>
      </div>
      <Typography.Text type="secondary">
        {v.kind === 'bounty'
          ? '悬赏出现验收争议时，由 3 名与双方无利益关系的仲裁员裁决。'
          : '评审团 2:1 时，落单的评审员可以对结论提出异议，由 3 名与评审团和说法作者无关的仲裁员裁决。'}
      </Typography.Text>
      <Alert
        type="warning"
        role="note"
        data-testid="arb-rules"
        message={<b>仲裁规则</b>}
        description={RULES[v.kind]}
      />
      <Steps
        size="small"
        current={at}
        status={v.status === 'closed' ? 'finish' : 'process'}
        items={st.map((s) => ({ title: s.title }))}
      />
      {v.status !== 'closed' && v.due_at && (
        <Typography.Text strong data-testid="arb-deadline">
          {`当前：${st[at]!.title} · 截止 ${formatTime(v.due_at)}`}
          {note && <Typography.Text type="danger">{`（${note}）`}</Typography.Text>}
        </Typography.Text>
      )}
      {result && (
        <Alert
          type="success"
          role="status"
          data-testid="arb-result"
          message={<b>裁决结果</b>}
          description={result}
        />
      )}
      <Statements v={v} />
      {can('statement') && (
        <Box title="我的陈述" testId="arb-statement-form">
          <TextForm
            label="我的陈述"
            placeholder="说明事实经过和你的主张。只能提交一次"
            rule={STATEMENT}
            button="提交陈述"
            busy={busy}
            onSend={(text) => {
              const body = { text };
              return send(statementKey, body, (k) =>
                api.POST('/api/v1/arbitrations/{arbitration_id}/statement', {
                  params: { path: { arbitration_id: arbitrationId }, header: { 'Idempotency-Key': k } },
                  body,
                }),
              );
            }}
          />
        </Box>
      )}
      <Mediation v={v} id={arbitrationId} sender={sender} />
      {can('vote') && <VoteForm v={v} id={arbitrationId} sender={sender} />}
      <Members v={v} />
      {can('recuse') && (
        <Box title="申请回避" testId="arb-recuse">
          <Typography.Text type="secondary">
            与案件有利益关系时请回避。回避后不能再进入这个案件，系统会补派一名仲裁员。
          </Typography.Text>
          <TextForm
            label="回避原因"
            placeholder="说明需要回避的原因"
            rule={RECUSE_REASON}
            button="申请回避"
            busy={busy}
            confirm="回避后不能再进入这个案件，确定回避？"
            onSend={async (reason) => {
              const body = { reason };
              const out = await send(recuseKey, body, (k) =>
                api.POST('/api/v1/arbitrations/{arbitration_id}/recuse', {
                  params: { path: { arbitration_id: arbitrationId }, header: { 'Idempotency-Key': k } },
                  body,
                }),
              );
              if (out?.ok) setRecused(owner);
              return out;
            }}
          />
        </Box>
      )}
    </div>
  );
}
