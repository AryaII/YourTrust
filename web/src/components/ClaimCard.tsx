import { Card, Space, Tag, Typography } from 'antd';
import type { ReactNode } from 'react';
import { Link } from 'react-router-dom';
import { DOMAIN_LABEL, verdictText, type ClaimSummary } from '../lib/claimLabels';

/**
 * One claim in a list (hot list, search, URL lookup). Clicking it opens the claim page, guests included
 * (spec 13.2 交互). No vote numbers here: before a credibility vote nobody sees vote statistics (spec 13.2,
 * FR-PL-2), so a list shows evidence and comment counts only. All text is plain text.
 */
export function ClaimCard({ claim, extra }: { claim: ClaimSummary; extra?: ReactNode }) {
  return (
    <Card size="small" data-testid="claim-card">
      <Space direction="vertical" size={4} style={{ width: '100%' }}>
        <Link to={`/claims/${claim.id}`}>
          <Typography.Text strong>{claim.title}</Typography.Text>
        </Link>
        <Space size={8} wrap>
          <Tag>{DOMAIN_LABEL[claim.domain] ?? claim.domain}</Tag>
          <Tag color={claim.verdict_state === 'final' ? 'blue' : undefined}>{verdictText(claim)}</Tag>
          <Typography.Text type="secondary">证据 {claim.evidence_count}</Typography.Text>
          <Typography.Text type="secondary">评论 {claim.comment_count}</Typography.Text>
          {extra}
        </Space>
      </Space>
    </Card>
  );
}
