import { Card, Spin, Typography } from 'antd';
import { useQuery } from '@tanstack/react-query';
import { api } from '../../api/client';
import { asUiError, unwrap } from '../../api/query';
import type { components } from '../../api/schema';
import { useSession } from '../../auth/useSession';
import { formatTime } from '../../lib/time';

type ClaimDetail = components['schemas']['ClaimDetail'];

/** Spec 13.1: with fewer than 3 evidence items the summary is still made, and says how many it used. */
const FEW_EVIDENCE = 3;

/**
 * The AI summary (FR-PL-3, spec 13.1): only after the caller's credibility vote. Before that (and for every
 * guest) nothing is requested and nothing is shown (E58); a 403 from the server is treated the same way. When
 * the summary cannot be had (503 `AI_UNAVAILABLE`, timeout, any other failure) the card says 「AI 暂不可用」 and
 * the rest of the page works as usual (E57). The text is the model's organisation of the evidence: plain text,
 * never markup, with a note that it is not a true/false judgement.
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
    retry: false,
    staleTime: 60_000,
  });
  if (!voted) return null;
  if (q.isError && asUiError(q.error).status === 403) return null;

  return (
    <Card title="AI 总结" size="small" data-testid="ai-summary">
      {q.isPending ? (
        <Spin />
      ) : q.isError ? (
        <Typography.Text type="secondary" data-testid="ai-unavailable">
          AI 暂不可用
        </Typography.Text>
      ) : (
        <>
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
      )}
    </Card>
  );
}
