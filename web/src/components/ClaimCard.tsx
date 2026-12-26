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
 * state badge and one line: 「领域 · 关联网页 N 个 · 今日新增 N 人参与、新证据 N 条」 when the server sends
 * `sources_count`, `recent_participants` and `recent_evidence` (CI-C-010 (2)(3), optional fields; "今日" is the
 * last 24 hours), else 「领域 · 证据 N 条 · 评论 N 条」. No vote numbers: before a credibility vote nobody sees vote
 * statistics (spec 13.2, FR-PL-2). All text is plain text.
 */
/** The grey line under the title; the three CI-C-010 counts only when all three are present. */
function metaLine(c: ClaimSummary): string {
  const domain = DOMAIN_LABEL[c.domain] ?? c.domain;
  const { sources_count: pages, recent_participants: people, recent_evidence: fresh } = c;
  if (pages !== undefined && people !== undefined && fresh !== undefined) {
    return `${domain} · 关联网页 ${pages} 个 · 今日新增 ${people} 人参与、新证据 ${fresh} 条`;
  }
  return `${domain} · 证据 ${c.evidence_count} 条 · 评论 ${c.comment_count} 条`;
}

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
        <Typography.Text type="secondary">{metaLine(claim)}</Typography.Text>
        {extra}
      </Space>
    </article>
  );
}
