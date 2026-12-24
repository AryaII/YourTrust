import { Alert, Button, Collapse, Space, Tag, Tooltip, Typography } from 'antd';
import { errorText, type Api, type UiError } from '../api/http';
import type { ClaimSummary, LookupCandidate } from '../api/types';
import { webUrl } from '../shared/config';
import type { SessionState } from '../auth/session';
import { CredibilityVote } from './CredibilityVote';
import { EvidenceList } from './EvidenceList';
import { BASIS_LABEL, DOMAIN_LABEL, cardTitle, verdictText } from './labels';

export type BindState =
  | { kind: 'idle' }
  | { kind: 'pending' }
  | { kind: 'done' }
  | { kind: 'error'; error: UiError };

interface Row {
  claim: ClaimSummary;
  candidate?: LookupCandidate;
}

/**
 * Claim cards (13.1 说法卡片): title (cut at 40 characters), domain and state. No statistics, no vote numbers and no
 * AI summary (FR-PL-2): the panel never shows `vote_count`, likes or percentages. Opening a card shows the
 * credibility vote (when `voting` is given; CI-O-003) and loads its evidence.
 */
export function ClaimList({
  api,
  rows,
  openFirst,
  binds,
  onBind,
  bindDisabledReason,
  voting,
}: {
  api: Api;
  rows: Row[];
  openFirst: boolean;
  binds?: Record<string, BindState>;
  onBind?: (c: LookupCandidate) => void;
  /** Set when the URL cannot be bound (E24: not sent). */
  bindDisabledReason?: string | null;
  /** The three-level credibility vote in an opened card (CI-O-003). */
  voting?: { auth: SessionState; onLoginPrompt: () => void };
}) {
  return (
    <Collapse
      defaultActiveKey={openFirst && rows[0] ? [rows[0].claim.id] : []}
      items={rows.map(({ claim, candidate }) => {
        const bind = binds?.[claim.id] ?? { kind: 'idle' };
        return {
          key: claim.id,
          label: (
            <div data-testid="claim-card">
              <Typography.Text strong title={claim.title}>
                {cardTitle(claim.title)}
              </Typography.Text>
              <div style={{ marginTop: 4 }}>
                <Tag>{DOMAIN_LABEL[claim.domain]}</Tag>
                <Tag color="blue">{verdictText(claim)}</Tag>
                {candidate && <Tag color="gold">{BASIS_LABEL[candidate.basis]}</Tag>}
              </div>
              {/* In the header, not the body: a closed card must still show why the binding failed. */}
              {bind.kind === 'error' && (
                <Alert style={{ marginTop: 4 }} type="error" showIcon message={errorText(bind.error)} />
              )}
            </div>
          ),
          extra:
            candidate && onBind ? (
              <span onClick={(e) => e.stopPropagation()}>
                <Tooltip title={bindDisabledReason ?? undefined}>
                  <Button
                    size="small"
                    type={bind.kind === 'done' ? 'default' : 'primary'}
                    loading={bind.kind === 'pending'}
                    disabled={bind.kind === 'pending' || bind.kind === 'done' || !!bindDisabledReason}
                    onClick={() => onBind(candidate)}
                  >
                    {bind.kind === 'done' ? '已确认' : '就是这条'}
                  </Button>
                </Tooltip>
              </span>
            ) : undefined,
          children: (
            <Space direction="vertical" style={{ width: '100%' }}>
              {voting && (
                <CredibilityVote
                  api={api}
                  claimId={claim.id}
                  auth={voting.auth}
                  onLoginPrompt={voting.onLoginPrompt}
                />
              )}
              <EvidenceList api={api} claimId={claim.id} />
              <Typography.Link href={webUrl.claim(claim.id)} target="_blank" rel="noreferrer">
                打开说法详情页
              </Typography.Link>
            </Space>
          ),
        };
      })}
    />
  );
}
