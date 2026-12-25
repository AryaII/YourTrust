import { Alert, Button, Collapse, Tag, Tooltip, Typography } from 'antd';
import { errorText, type Api, type UiError } from '../api/http';
import type { ClaimSummary, LookupCandidate } from '../api/types';
import { webUrl } from '../shared/config';
import type { SessionState } from '../auth/session';
import { BASIS_LABEL, DOMAIN_LABEL, cardTitle, verdictText } from './labels';
import { MatchedClaim, type CardLoginTrigger } from './MatchedClaim';

export type BindState =
  | { kind: 'idle' }
  | { kind: 'pending' }
  | { kind: 'done' }
  | { kind: 'error'; error: UiError };

/**
 * The claims bound to this page (13.1 说法卡片, prototype 已匹配): title (cut at 40 characters), domain and state,
 * at most 3, the first one open. An opened card is `MatchedClaim`: votes, the AI summary after the vote, 3 evidence
 * items. No statistics and no vote numbers (FR-PL-2).
 */
export function MatchedList({
  api,
  claims,
  auth,
  onLoginPrompt,
}: {
  api: Api;
  claims: ClaimSummary[];
  auth: SessionState;
  onLoginPrompt: (trigger: CardLoginTrigger) => void;
}) {
  return (
    <Collapse
      defaultActiveKey={claims[0] ? [claims[0].id] : []}
      items={claims.map((claim) => ({
        key: claim.id,
        label: (
          <div data-testid="claim-card">
            <Typography.Text strong style={{ fontSize: 16 }} title={claim.title}>
              {cardTitle(claim.title)}
            </Typography.Text>
            <div style={{ marginTop: 4 }}>
              <Tag>{DOMAIN_LABEL[claim.domain]}</Tag>
              <Tag color="gold">{verdictText(claim)}</Tag>
            </div>
          </div>
        ),
        children: <MatchedClaim api={api} claimId={claim.id} auth={auth} onLoginPrompt={onLoginPrompt} />,
      }))}
    />
  );
}

/**
 * 「可能相关的说法」 (FR-PL-1, FR-PL-5; prototype 未匹配): one row per candidate in rank order, with title, domain,
 * state and the basis of the match (13.1), and 「就是这条」. The title opens the claim page. Candidates are only a
 * recommendation: nothing is bound until the user confirms; afterwards the row says what happened.
 */
export function CandidateList({
  candidates,
  binds,
  onBind,
  bindDisabledReason,
}: {
  candidates: LookupCandidate[];
  binds: Record<string, BindState>;
  onBind: (c: LookupCandidate) => void;
  /** Set when the URL cannot be bound (E11, E12, E24). */
  bindDisabledReason: string | null;
}) {
  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
      {candidates.map((c) => {
        const { claim } = c;
        const bind = binds[claim.id] ?? { kind: 'idle' };
        return (
          <div key={claim.id} data-testid="claim-card">
            <div style={{ display: 'flex', gap: 8, alignItems: 'center', justifyContent: 'space-between' }}>
              <div style={{ minWidth: 0 }}>
                <Typography.Link
                  href={webUrl.claim(claim.id)}
                  target="_blank"
                  rel="noreferrer"
                  title={claim.title}
                >
                  {cardTitle(claim.title)}
                </Typography.Link>
                <div>
                  <Typography.Text type="secondary">{DOMAIN_LABEL[claim.domain]}</Typography.Text>
                  <Typography.Text type="secondary"> · </Typography.Text>
                  <Typography.Text type="secondary">{verdictText(claim)}</Typography.Text>
                  <Typography.Text type="secondary"> · </Typography.Text>
                  <Typography.Text type="secondary">{BASIS_LABEL[c.basis]}</Typography.Text>
                </div>
              </div>
              <Tooltip title={bindDisabledReason ?? undefined}>
                <Button
                  style={{ flex: 'none' }}
                  type={bind.kind === 'done' ? 'default' : 'primary'}
                  loading={bind.kind === 'pending'}
                  disabled={bind.kind === 'pending' || bind.kind === 'done' || !!bindDisabledReason}
                  onClick={() => onBind(c)}
                >
                  {bind.kind === 'done' ? '已确认' : '就是这条'}
                </Button>
              </Tooltip>
            </div>
            {bind.kind === 'error' && (
              <Alert style={{ marginTop: 4 }} type="error" showIcon message={errorText(bind.error)} />
            )}
            {bind.kind === 'done' && (
              <Typography.Text role="status" type="success">
                已把这个网页关联到「{cardTitle(claim.title)}」，之后别人打开它会看到这条说法
              </Typography.Text>
            )}
          </div>
        );
      })}
    </div>
  );
}
