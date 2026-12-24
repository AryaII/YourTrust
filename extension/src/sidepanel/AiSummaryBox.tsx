import { Fragment } from 'react';
import { Button, Space, Spin, Typography, theme } from 'antd';
import { splitSummary } from './summaryRefs';
import type { useAiSummary } from './useAiSummary';

/** Spec 13.1: with fewer than 3 evidence items the summary is still made, and says how many it used. */
const FEW_EVIDENCE = 3;

/**
 * 「AI 总结（只整理证据，不下结论）」 in an opened claim card (FR-PL-3, prototype `Main.dc.html`). Shown only after
 * the vote; a 403 shows nothing (E58). While it is being made: 「生成中」; when it cannot be had: 「AI 暂不可用」
 * with 「重试」, and the card, the evidence and the votes work as usual (E57). The text is plain text. A marker
 * `[n]` with an entry in `references` whose evidence item is among the items shown is a link to it (`onReference`);
 * any other marker stays plain text (the panel shows 3 items; the claim page has them all).
 */
export function AiSummaryBox({
  summary,
  shown,
  onReference,
}: {
  summary: ReturnType<typeof useAiSummary>;
  /** Ids of the evidence items on screen. */
  shown: ReadonlySet<string>;
  onReference: (evidenceId: string) => void;
}) {
  const { token } = theme.useToken();
  const { status, data } = summary;
  if (status === 'off') return null;

  const generating = (
    <Space data-testid="ai-generating">
      <Spin size="small" />
      <Typography.Text type="secondary">生成中</Typography.Text>
    </Space>
  );
  const unavailable = (
    <Space data-testid="ai-unavailable">
      <Typography.Text type="secondary">AI 暂不可用</Typography.Text>
      <Button size="small" onClick={summary.retry}>
        重试
      </Button>
    </Space>
  );
  const state =
    status === 'generating' ? (
      generating
    ) : status === 'unavailable' ? (
      unavailable
    ) : status === 'loading' ? (
      <Spin size="small" />
    ) : null;

  return (
    <div
      data-testid="ai-summary"
      style={{ background: token.colorFillQuaternary, borderRadius: token.borderRadiusLG, padding: 12 }}
    >
      <Typography.Text strong>AI 总结（只整理证据，不下结论）</Typography.Text>
      {state && <div style={{ marginTop: 4 }}>{state}</div>}
      {data && (
        <>
          <Typography.Paragraph
            style={{ whiteSpace: 'pre-wrap', margin: '4px 0' }}
            data-testid="ai-summary-text"
          >
            {splitSummary(data.summary, data.references).map((p, i) =>
              'text' in p ? (
                <Fragment key={i}>{p.text}</Fragment>
              ) : shown.has(p.evidenceId) ? (
                <a
                  key={i}
                  href="#"
                  data-testid="ai-summary-ref"
                  aria-label={`查看证据 [${p.n}]`}
                  onClick={(ev) => {
                    ev.preventDefault();
                    onReference(p.evidenceId);
                  }}
                >
                  [{p.n}]
                </a>
              ) : (
                <Fragment key={i}>[{p.n}]</Fragment>
              ),
            )}
          </Typography.Paragraph>
          {data.evidence_count !== undefined && (
            <Typography.Text type="secondary">
              {`根据 ${data.evidence_count} 条证据整理`}
              {data.evidence_count < FEW_EVIDENCE ? '（证据较少，仅供参考）' : ''}
            </Typography.Text>
          )}
        </>
      )}
    </div>
  );
}
