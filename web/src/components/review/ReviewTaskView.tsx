import { Alert, Button, Col, Input, Row, Space, Spin, Tag, Typography, theme } from 'antd';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useRef, useState } from 'react';
import { Link } from 'react-router-dom';
import { api, session } from '../../api/client';
import { errorText, networkError, toUiError } from '../../api/errors';
import { unwrap } from '../../api/query';
import type { components } from '../../api/schema';
import { DOMAIN_LABEL } from '../../lib/claimLabels';
import { charLength } from '../../lib/claimRules';
import {
  DECISIONS,
  PANEL_RULE,
  REASON_MAX,
  REASON_MIN,
  REVIEW_CRITERION,
  assignedKey,
  decisionError,
  reasonError,
  type ReviewDecision,
  type ReviewDrafts,
} from '../../lib/reviewRules';
import { formatTime } from '../../lib/time';
import { ExternalLink, MaterialLinks } from '../ExternalLink';
import { QueryError, RefetchError } from '../QueryError';

type ReviewTask = components['schemas']['ReviewTask'];
type Evidence = components['schemas']['Evidence'];

/** `listEvidences` page size for the review page: the contract's maximum. */
const EVIDENCE_PAGE_SIZE = 50;
const DECISION_LABEL_ID = 'review-decision-label';
/** Said after a vote whose result is unknown (network error or 5xx). A task takes one vote, so it cannot count twice. */
const UNKNOWN = '结果未知，请再次提交确认（同一评审任务只记一票）';

function EvidenceItem({ e }: { e: Evidence }) {
  if (e.status === 'folded') {
    return (
      <div data-testid="review-evidence">
        <Typography.Text type="secondary">该证据已折叠</Typography.Text>
      </div>
    );
  }
  return (
    <div data-testid="review-evidence" style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
      <Space wrap size={8}>
        <Tag color={e.stance === 'support' ? 'green' : 'red'}>{e.stance === 'support' ? '支持' : '反驳'}</Tag>
        <Link to={`/users/${e.author.id}`}>{e.author.nickname}</Link>
        <Typography.Text type="secondary">{formatTime(e.created_at)}</Typography.Text>
      </Space>
      {/* Evidence is user text: plain text, line breaks kept. */}
      <Typography.Paragraph style={{ whiteSpace: 'pre-wrap', margin: 0 }}>{e.body}</Typography.Paragraph>
      {e.source_url && (
        <Typography.Text>
          来源：
          <ExternalLink url={e.source_url} />
        </Typography.Text>
      )}
      <MaterialLinks materials={e.materials} />
    </div>
  );
}

/**
 * 证据 of the review page: the claim's evidence (`listEvidences`, the first 50, oldest first as the server lists
 * them). Not numbered: the claim page's [n] are the AI summary's references, not list positions, so a number here
 * quoted in a public reason could point readers of the claim page to another item. More than one page → a link to
 * the claim page for the rest. A folded item shows 「该证据已折叠」 only.
 */
function EvidenceList({ claimId }: { claimId: string }) {
  const q = useQuery({
    queryKey: ['reviews', 'evidences', claimId],
    queryFn: () =>
      unwrap(
        api.GET('/api/v1/claims/{claim_id}/evidences', {
          params: { path: { claim_id: claimId }, query: { page: 1, page_size: EVIDENCE_PAGE_SIZE } },
        }),
      ),
  });
  let body;
  if (q.isPending) body = <Spin />;
  else if (q.isLoadingError) body = <QueryError error={q.error} onRetry={() => void q.refetch()} />;
  else if (q.data.items.length === 0) body = <Typography.Text type="secondary">还没有证据。</Typography.Text>;
  else
    body = (
      <>
        {q.data.items.map((e) => (
          <EvidenceItem key={e.id} e={e} />
        ))}
        {q.data.has_more && (
          <Link to={`/claims/${claimId}`} data-testid="review-evidence-more">
            还有更多证据，到说法页查看全部
          </Link>
        )}
      </>
    );
  return (
    <section style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
      <Typography.Text strong>证据</Typography.Text>
      <RefetchError query={q} />
      {body}
    </section>
  );
}

/**
 * The workspace for one open review task, laid out as the prototype `Review.dc.html`: the claim title and the panel
 * rule above; 证据 and 你的结论 on the left; 评审进度 on the right.
 *
 * 你的结论 (FR-RV-1, FR-RV-2): the criterion line (CI-B-018 (3)), the three choices of `ReviewVoteRequest.decision`
 * (属实, 不实, 证据不足), the signed reason (10 to 500 characters after trimming, counted in code points as the
 * server does) and 「提交评审」, which calls `voteReview` with an `Idempotency-Key`. The same task, choice and reason
 * keep the same key until a definitive answer, so a retry after a network error or a 5xx replays the first answer;
 * a 4xx ends the intent. The draft and the key live in the page's `ReviewDrafts`, so switching to another task and
 * back keeps both. A second click while a request is in flight sends nothing. A refusal shows the server's message
 * (`errorText`): a field error under its field, anything else under the button; a 403, 404 or 409 (voted already,
 * the panel closed, or the task was handed to another reviewer after the deadline) goes to the page (`onRefused`),
 * because the task lists are read again and the task may leave them. An answer that arrives after a sign-out or an account
 * switch is dropped. On success `onVoted` tells the page, and the task lists are read again (the task leaves the open
 * list: `listAssignedReviews` lists a voted task again only once its panel has closed).
 *
 * 评审进度 shows only the caller's own state: the contract tells nobody how the others voted, or whether they did,
 * before the panel closes. Not built from the prototype (no contract for them): the AI 定论条件检查 box, the other
 * reviewers' progress and their example votes, the five-way choice (the contract has three, CI-B-018 (3)).
 */
export function ReviewTaskView({
  task,
  drafts,
  onVoted,
  onRefused,
}: {
  task: ReviewTask;
  drafts: ReviewDrafts;
  onVoted: (task: ReviewTask, decision: ReviewDecision) => void;
  /** A 403, 404 or 409: the task may leave the list on the re-read, so the page keeps the message. */
  onRefused: (task: ReviewTask, text: string) => void;
}) {
  const { token } = theme.useToken();
  const qc = useQueryClient();
  const inFlight = useRef(false);
  const [decision, setDecisionState] = useState<ReviewDecision | null>(() => drafts.get(task.id).decision);
  const [reason, setReasonState] = useState(() => drafts.get(task.id).reason);
  const setDecision = (d: ReviewDecision) => {
    setDecisionState(d);
    drafts.set(task.id, { decision: d, reason });
  };
  const setReason = (r: string) => {
    setReasonState(r);
    drafts.set(task.id, { decision, reason: r });
  };
  const [busy, setBusy] = useState(false);
  const [errors, setErrors] = useState<{ decision?: string; reason?: string; form?: string }>({});
  const c = task.claim;

  const submit = async () => {
    if (inFlight.current) return;
    const dErr = decisionError(decision);
    const rErr = reasonError(reason);
    if (dErr || rErr) {
      setErrors({ decision: dErr ?? undefined, reason: rErr ?? undefined });
      return;
    }
    const body = { decision: decision!, reason: reason.trim() };
    const sentBy = session.getState().user?.id ?? null;
    const stillSameUser = () => (session.getState().user?.id ?? null) === sentBy;
    inFlight.current = true;
    setBusy(true);
    setErrors({});
    try {
      const r = await api.POST('/api/v1/reviews/{review_id}/vote', {
        params: {
          path: { review_id: task.id },
          header: { 'Idempotency-Key': drafts.keyFor(task.id, body) },
        },
        body,
      });
      if (!stillSameUser()) return;
      if (r.data) {
        drafts.done(task.id, true);
        onVoted(task, body.decision);
        void qc.invalidateQueries({ queryKey: assignedKey });
        return;
      }
      const e = toUiError(r.error, r.response);
      const status = e.status ?? 500;
      if (status >= 500 || e.code === 'REQUEST_IN_PROGRESS') {
        setErrors({ form: `${errorText(e)}。${UNKNOWN}` });
        return;
      }
      drafts.done(task.id);
      if (status === 403 || status === 404 || status === 409) {
        // The re-read may drop this task (voted, closed, handed on): the page keeps the message, not this view.
        onRefused(task, errorText(e));
        void qc.invalidateQueries({ queryKey: assignedKey });
        return;
      }
      const byField = Object.fromEntries(e.fields.map((f) => [f.field, f.message]));
      if (byField.decision || byField.reason)
        setErrors({ decision: byField.decision, reason: byField.reason });
      else setErrors({ form: errorText(e) });
    } catch {
      if (stillSameUser()) setErrors({ form: `${networkError().message}。${UNKNOWN}` });
    } finally {
      inFlight.current = false;
      setBusy(false);
    }
  };

  const count = charLength(reason.trim());
  const mine = decision ? '已选择，未提交' : '未提交';

  return (
    <div data-testid="review-task" style={{ display: 'flex', flexDirection: 'column', gap: 18 }}>
      <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
        <Typography.Text type="secondary" data-testid="review-task-meta">
          {`待评审说法 · ${DOMAIN_LABEL[c.domain] ?? c.domain}${
            task.due_at ? ` · 请在 ${formatTime(task.due_at)} 前提交` : ''
          }`}
        </Typography.Text>
        <Typography.Title level={2} style={{ margin: 0, fontSize: 24 }}>
          <Link to={`/claims/${c.id}`}>{c.title}</Link>
        </Typography.Title>
        <Typography.Text>{PANEL_RULE}</Typography.Text>
      </div>
      <Row gutter={[48, 24]}>
        <Col xs={24} lg={16} style={{ minWidth: 0, display: 'flex', flexDirection: 'column', gap: 18 }}>
          <EvidenceList claimId={c.id} />
          <section style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
            <Typography.Text strong id={DECISION_LABEL_ID}>
              你的结论
            </Typography.Text>
            <Typography.Text type="secondary" id="review-criterion" data-testid="review-criterion">
              {REVIEW_CRITERION}
            </Typography.Text>
            <div
              role="group"
              aria-labelledby={DECISION_LABEL_ID}
              aria-invalid={errors.decision ? true : undefined}
              aria-describedby={
                errors.decision ? 'review-criterion review-decision-error' : 'review-criterion'
              }
              data-testid="review-decisions"
              style={{ display: 'flex', flexWrap: 'wrap', gap: 8 }}
            >
              {DECISIONS.map((d) => {
                const on = decision === d.value;
                return (
                  <Button
                    key={d.value}
                    type={on ? 'primary' : 'default'}
                    aria-pressed={on}
                    autoInsertSpace={false}
                    onClick={() => {
                      setDecision(d.value);
                      setErrors((x) => ({ ...x, decision: undefined, form: undefined }));
                    }}
                    style={{ height: 44, padding: '0 16px', fontWeight: on ? 700 : 400 }}
                  >
                    {d.label}
                  </Button>
                );
              })}
            </div>
            {errors.decision && (
              <Typography.Text type="danger" id="review-decision-error">
                {errors.decision}
              </Typography.Text>
            )}
            <Input.TextArea
              aria-label="评审理由"
              placeholder="写明依据了哪些证据。理由将署名公开"
              value={reason}
              status={errors.reason ? 'error' : undefined}
              aria-invalid={errors.reason ? true : undefined}
              aria-describedby={errors.reason ? 'review-reason-error' : 'review-reason-count'}
              onChange={(e) => {
                setReason(e.target.value);
                setErrors((x) => ({ ...x, reason: undefined, form: undefined }));
              }}
              rows={4}
            />
            <Typography.Text type="secondary" id="review-reason-count" data-testid="review-reason-count">
              {`${count} / ${REASON_MAX} 字，至少 ${REASON_MIN} 字`}
            </Typography.Text>
            {errors.reason && (
              <Typography.Text type="danger" id="review-reason-error">
                {errors.reason}
              </Typography.Text>
            )}
            <Button
              type="primary"
              size="large"
              loading={busy}
              onClick={() => void submit()}
              style={{ height: 48, fontWeight: 700 }}
            >
              提交评审
            </Button>
            {errors.form && (
              <Typography.Text type="danger" strong role="alert" data-testid="review-error">
                {errors.form}
              </Typography.Text>
            )}
          </section>
        </Col>
        <Col xs={24} lg={8} style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
          <Typography.Text strong>评审进度</Typography.Text>
          <div
            data-testid="review-progress"
            style={{ border: `1px solid ${token.colorBorder}`, borderRadius: 10, padding: 14 }}
          >
            {`你：${mine}`}
            <br />
            其他两位评审员：评审结束前对你不可见
          </div>
          <Alert
            type="info"
            message="评审结束后，三位评审员的结论、理由和昵称都会公开显示在说法页的「评审记录」里。"
          />
        </Col>
      </Row>
    </div>
  );
}
