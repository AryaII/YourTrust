import { Button, Card, Space, Spin, Typography } from 'antd';
import { useQuery } from '@tanstack/react-query';
import { api } from '../../api/client';
import { asUiError, unwrap } from '../../api/query';
import type { components } from '../../api/schema';
import { useSession } from '../../auth/useSession';
import { formatTime } from '../../lib/time';

type ClaimDetail = components['schemas']['ClaimDetail'];

/** Spec 13.1: with fewer than 3 evidence items the summary is still made, and says how many it used. */
const FEW_EVIDENCE = 3;

/** CI-B-013 (2): automatic retries after a 503 with `Retry-After`, per request (the retry button starts again)… */
const MAX_RETRIES = 5;
/** …and never more often than once a second, whatever `Retry-After` says. */
const MIN_RETRY_MS = 1000;

/**
 * A 503 `AI_UNAVAILABLE` with `Retry-After` means "being made, ask again in N seconds" (the first reader after
 * a vote always gets it). Without the header the model is down; any other failure will not change on its own.
 */
function isBeingMade(error: unknown): boolean {
  if (error === null || error === undefined) return false;
  const e = asUiError(error);
  return e.status === 503 && e.code === 'AI_UNAVAILABLE' && e.retryAfter !== undefined;
}

function retry(failures: number, error: unknown): boolean {
  return isBeingMade(error) && failures < MAX_RETRIES;
}

function retryDelay(_failures: number, error: unknown): number {
  return Math.max(MIN_RETRY_MS, (asUiError(error).retryAfter ?? 0) * 1000);
}

/**
 * The AI summary (FR-PL-3, spec 13.1): only after the caller's credibility vote. Before that (and for every
 * guest) nothing is requested and nothing is shown (E58); a 403 from the server is treated the same way. While
 * the server makes the summary (503 `AI_UNAVAILABLE` with `Retry-After`) the card says 「生成中」 and asks again
 * after that many seconds (at least 1), at most MAX_RETRIES times (CI-B-013 (2)). When the summary cannot be had
 * (retries used up, a 503 without `Retry-After`, timeout, any other failure) the card says 「AI 暂不可用」 with a
 * retry button, and the rest of the page works as usual (E57). The text is the model's organisation of the
 * evidence: plain text, never markup, with a note that it is not a true/false judgement.
 */
export function AiSummaryCard({ claimId, detail }: { claimId: string; detail: ClaimDetail }) {
  const { status } = useSession();
  // A guest never asks: the endpoint needs a token, and a 401 would open the login prompt.
  const voted = status === 'user' && (Boolean(detail.my_votes?.credibility) || detail.ai_summary_available);
  const q = useQuery({
    queryKey: ['claims', claimId, 'ai-summary'],
    queryFn: () =>
      unwrap(api.GET('/api/v1/claims/{claim_id}/ai-summary', { params: { path: { claim_id: claimId } } })),
    enabled: voted,
    retry,
    retryDelay,
    staleTime: 60_000,
  });
  if (!voted) return null;
  // 'paused' counts as running: a retry waits for the tab to be focused again before it asks.
  const busy = q.fetchStatus !== 'idle';
  if (q.isError && !busy && asUiError(q.error).status === 403) return null;

  const generating = (
    <Space data-testid="ai-generating">
      <Spin size="small" />
      <Typography.Text type="secondary">生成中</Typography.Text>
    </Space>
  );
  const unavailable = (
    <Space data-testid="ai-unavailable">
      <Typography.Text type="secondary">AI 暂不可用</Typography.Text>
      <Button size="small" onClick={() => void q.refetch()}>
        重试
      </Button>
    </Space>
  );
  // A summary already on screen stays there while a newer one is being made or cannot be had.
  const state = busy && isBeingMade(q.failureReason) ? generating : q.isError && !busy ? unavailable : null;

  let body;
  if (q.data === undefined) {
    body = state ?? <Spin />;
  } else {
    body = (
      <>
        {state && <div style={{ marginBottom: 8 }}>{state}</div>}
        <Typography.Paragraph style={{ whiteSpace: 'pre-wrap' }}>{q.data.summary}</Typography.Paragraph>
        <Typography.Text type="secondary">
          {`根据 ${q.data.evidence_count} 条证据整理`}
          {q.data.evidence_count < FEW_EVIDENCE ? '（证据较少，仅供参考）' : ''}
          {` · ${formatTime(q.data.generated_at)}`}
        </Typography.Text>
        <Typography.Paragraph type="secondary" style={{ marginTop: 8, marginBottom: 0 }}>
          AI 只整理证据，不判断说法真假。
        </Typography.Paragraph>
      </>
    );
  }

  return (
    <Card title="AI 总结" size="small" data-testid="ai-summary">
      {body}
    </Card>
  );
}
