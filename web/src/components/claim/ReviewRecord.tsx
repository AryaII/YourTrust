import { Button, Typography, theme } from 'antd';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { api } from '../../api/client';
import type { components } from '../../api/schema';
import { errorText } from '../../api/errors';
import { asUiError, unwrap } from '../../api/query';
import { VERDICT_LABEL } from '../../lib/claimLabels';
import { formatTime } from '../../lib/time';

type ClaimReviewPanel = components['schemas']['ClaimReviewPanel'];
type Decision = components['schemas']['ClaimReviewVote']['decision'];

/** A reviewer's decision, in the words of the review page's three choices (CI-B-018 (3)). */
export const DECISION_LABEL: Record<Decision, string> = {
  supported: '属实',
  refuted: '不实',
  insufficient: '证据不足',
};

export const reviewsKey = (claimId: string) => ['claims', claimId, 'reviews'];

function Panel({ p }: { p: ClaimReviewPanel }) {
  const { token } = theme.useToken();
  return (
    <article
      data-testid="review-panel"
      style={{
        border: `1px solid ${token.colorBorder}`,
        borderRadius: 10,
        padding: 14,
        display: 'flex',
        flexDirection: 'column',
        gap: 10,
      }}
    >
      <div>
        <Typography.Text strong data-testid="review-panel-result">
          {`第 ${p.round} 轮评审 · ${p.result ? `结果：${VERDICT_LABEL[p.result]}` : '未形成结论'}`}
        </Typography.Text>
        <br />
        <Typography.Text type="secondary">{`${formatTime(p.closed_at)} 结束`}</Typography.Text>
      </div>
      {p.votes.map((v) => (
        <div
          key={v.reviewer.id}
          data-testid="review-vote"
          style={{ display: 'flex', flexDirection: 'column' }}
        >
          <span>
            <Link to={`/users/${v.reviewer.id}`}>{v.reviewer.nickname}</Link>
            {`：${DECISION_LABEL[v.decision]}`}
          </span>
          {/* The signed reason is the reviewer's own text: plain text, line breaks kept. */}
          <Typography.Paragraph style={{ whiteSpace: 'pre-wrap', margin: 0 }}>
            {v.reason}
          </Typography.Paragraph>
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            {formatTime(v.voted_at)}
          </Typography.Text>
        </div>
      ))}
    </article>
  );
}

/**
 * 评审记录 in the side column of the claim page (FR-RV-2, CI-B-017 (2); prototype `Claim.dc.html` 结论记录 and
 * `Review.dc.html`: "评审理由、评审员署名……公开显示在说法页"). `listClaimReviews` returns the closed panels only, newest
 * round first, in the server's order; per panel the round, the result (none: 未形成结论, C3) and when it closed; per
 * vote the reviewer's nickname as a link to the profile, the decision and the signed reason. Guests read it too.
 * Nothing is shown while it loads, for a claim without a closed panel, or on 404 (a folded claim, as `getClaim`).
 * The prototype's 结论记录 also lists the claim's other events (created, evidence received): the contract has no
 * read for them, so the heading is 评审记录.
 */
export function ReviewRecord({ claimId }: { claimId: string }) {
  const q = useQuery({
    queryKey: reviewsKey(claimId),
    queryFn: () =>
      unwrap(api.GET('/api/v1/claims/{claim_id}/reviews', { params: { path: { claim_id: claimId } } })),
  });
  if (q.isPending) return null;
  if (q.isError && asUiError(q.error).code === 'NOT_FOUND') return null;
  if (q.isSuccess && q.data.items.length === 0) return null;

  return (
    <section data-testid="review-record" style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
      <Typography.Text strong>评审记录</Typography.Text>
      {/* CI-C-020: a failed refetch keeps the panels on screen, with the error line above them. */}
      {q.isError && (
        <Typography.Text type="secondary" data-testid="review-record-error">
          {`评审记录读取失败：${errorText(asUiError(q.error))} `}
          <Button size="small" loading={q.isFetching} onClick={() => void q.refetch()}>
            重试
          </Button>
        </Typography.Text>
      )}
      {q.data?.items.map((p) => <Panel key={p.panel_id} p={p} />)}
    </section>
  );
}
