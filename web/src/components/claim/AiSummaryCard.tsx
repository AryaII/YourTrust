import { Button, Card, Space, Spin, Typography } from 'antd';
import { Fragment } from 'react';
import { asUiError } from '../../api/query';
import { evidenceAnchor, splitSummary } from '../../lib/summaryRefs';
import { formatTime } from '../../lib/time';
import { isBeingMade, type AiSummaryQuery } from './useAiSummary';

/** Spec 13.1: with fewer than 3 evidence items the summary is still made, and says how many it used. */
const FEW_EVIDENCE = 3;

/**
 * The AI summary card (FR-PL-3; the query is `useAiSummary`). Nothing is shown before the vote, and a 403 from
 * the server is treated the same way (E58). While the summary is being made the card says 「生成中」. When it
 * cannot be had (retries used up, a 503 without `Retry-After`, timeout, any other failure) the card says
 * 「AI 暂不可用」 with a retry button, and the rest of the page works as usual (E57). The text is the model's
 * organisation of the evidence: plain text, never markup, with a note that it is not a true/false judgement.
 * Each marker `[n]` that has an entry in `references` is a link to that evidence item (`onReference`); a marker
 * without one stays plain text, and without `references` the text is shown as it is (CI-C-008 (9)).
 */
export function AiSummaryCard({
  summary: { voted, q },
  onReference,
}: {
  summary: AiSummaryQuery;
  onReference: (evidenceId: string) => void;
}) {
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
        <Typography.Paragraph style={{ whiteSpace: 'pre-wrap' }} data-testid="ai-summary-text">
          {splitSummary(q.data.summary, q.data.references).map((p, i) =>
            'text' in p ? (
              <Fragment key={i}>{p.text}</Fragment>
            ) : (
              <a
                key={i}
                href={`#${evidenceAnchor(p.evidenceId)}`}
                data-testid="ai-summary-ref"
                aria-label={`查看证据 [${p.n}]`}
                onClick={(ev) => {
                  ev.preventDefault();
                  onReference(p.evidenceId);
                }}
              >
                [{p.n}]
              </a>
            ),
          )}
        </Typography.Paragraph>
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
