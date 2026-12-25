import { Space, Tag, Typography, theme } from 'antd';
import type { ReactNode } from 'react';
import { Link } from 'react-router-dom';
import { DOMAIN_LABEL, verdictText, type ClaimSummary } from '../lib/claimLabels';

/** Badge colour per verdict state, as the prototype's three badge kinds (grey, amber, green) on Ant Design tags. */
const STATE_COLOR: Record<ClaimSummary['verdict_state'], string | undefined> = {
  no_verdict: undefined,
  in_review: 'processing',
  provisional: 'gold',
  final: 'green',
};

/**
 * One claim in a list (home page: hot, latest, keyword search, URL lookup), laid out as a row of the prototype
 * `docs/prototype/Home.dc.html`: the title as a link to the claim page (guests included, spec 13.2 交互), then the
 * state badge and one line 「领域 · 证据 N 条 · 评论 N 条」. No vote numbers: before a credibility vote nobody sees
 * vote statistics (spec 13.2, FR-PL-2). The prototype's 「关联网页 N 个 · 今日新增 …」 is not in `ClaimSummary`
 * (CI-C-010). All text is plain text.
 */
export function ClaimCard({ claim, extra }: { claim: ClaimSummary; extra?: ReactNode }) {
  const { token } = theme.useToken();
  return (
    <article
      data-testid="claim-card"
      style={{
        padding: '12px 0',
        borderBottom: `1px solid ${token.colorBorderSecondary}`,
        display: 'flex',
        flexDirection: 'column',
        gap: 4,
      }}
    >
      <Link to={`/claims/${claim.id}`} style={{ color: token.colorText, fontSize: 18, fontWeight: 700 }}>
        {claim.title}
      </Link>
      <Space size={14} wrap>
        <Tag color={STATE_COLOR[claim.verdict_state]} style={{ fontWeight: 700, marginInlineEnd: 0 }}>
          {verdictText(claim)}
        </Tag>
        <Typography.Text type="secondary">
          {DOMAIN_LABEL[claim.domain] ?? claim.domain} · 证据 {claim.evidence_count} 条 · 评论{' '}
          {claim.comment_count} 条
        </Typography.Text>
        {extra}
      </Space>
    </article>
  );
}
