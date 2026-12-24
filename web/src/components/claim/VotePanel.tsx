import { Alert, Button, Card, Col, Progress, Row, Space, Typography } from 'antd';
import { useQueryClient } from '@tanstack/react-query';
import { useRef, useState } from 'react';
import { api } from '../../api/client';
import { errorText, networkError, toUiError } from '../../api/errors';
import type { components } from '../../api/schema';
import { useRequireLogin, useSession } from '../../auth/useSession';
import { credibilityPercent, likePercent } from '../../lib/claimRules';
import { useIntentKey } from '../../lib/intentKey';

type ClaimDetail = components['schemas']['ClaimDetail'];
type ClaimStats = components['schemas']['ClaimStats'];
type MyVotes = components['schemas']['MyVotes'];
type Intent = 'credible' | 'not_credible' | 'like' | 'unlike';

/** Credibility, split between 可信 and 不可信 (FR-CL-3). Reads only the credibility counts. */
function CredibilityBar({ stats }: { stats: ClaimStats }) {
  const c = credibilityPercent(stats);
  return (
    <div data-testid="credibility-bar">
      {c.total === 0 ? (
        <Typography.Paragraph type="secondary">还没有可信度投票</Typography.Paragraph>
      ) : (
        <>
          <Progress
            percent={c.credible}
            showInfo={false}
            strokeColor="#52c41a"
            trailColor="#ff7875"
            aria-label={`可信 ${c.credible}%`}
          />
          <Space size="large" wrap>
            <Typography.Text>
              可信 {c.credible}%（{stats.credible_count} 票）
            </Typography.Text>
            <Typography.Text>
              不可信 {c.notCredible}%（{stats.not_credible_count} 票）
            </Typography.Text>
          </Space>
        </>
      )}
    </div>
  );
}

/**
 * Likes as a share of the people who voted on the claim at all (`participant_count`, CI-C-002 (1)). Reads only
 * the like counts, so a credibility vote never moves it.
 */
function LikeBar({ stats }: { stats: ClaimStats }) {
  const like = likePercent(stats);
  return (
    <div data-testid="like-bar">
      {like === null ? (
        <Typography.Paragraph type="secondary">还没有人投票</Typography.Paragraph>
      ) : (
        <>
          <Progress percent={like} showInfo={false} strokeColor="#eb2f96" aria-label={`喜爱度 ${like}%`} />
          <Typography.Text>
            喜爱度 {like}%（{stats.like_count} 人喜欢）
          </Typography.Text>
        </>
      )}
    </div>
  );
}

/**
 * The two kinds of vote as two columns, 喜爱度 and 可信度, each with its own buttons and its own bar (FR-CL-3,
 * FR-CL-4). The bars appear only when the server sends `stats` (after a credibility vote, or for the creator:
 * CI-B-004 (7)). There is no 「不喜欢」: the contract has no such value (owner, 2026-12-24).
 *
 * Like and credibility votes (FR-CL-4, spec 13.2): one vote of each kind, completely separate. A credibility vote
 * can be changed to the other value; a like can be withdrawn (`removeLike`). Every button is disabled from the
 * click until the response (spec 13.2), and a second click while a request is in flight sends nothing, so a
 * double click is one request (E33). Clicking the value already chosen sends nothing either.
 *
 * After a vote the claim is read again at once, so the bars appear or move well within the 5 s of FR-CL-4.
 * The creator cannot cast a credibility vote on their own claim (CI-B-003 (1), 403), only like it.
 * A guest gets the login prompt (trigger `vote`, FR-AC-8) and nothing is sent.
 */
export function VotePanel({ claimId, detail }: { claimId: string; detail: ClaimDetail }) {
  const { status, user } = useSession();
  const guard = useRequireLogin();
  const qc = useQueryClient();
  const keys = useIntentKey();
  const inFlight = useRef(false);
  const [busy, setBusy] = useState<Intent | null>(null);
  const [error, setError] = useState<string | null>(null);

  const guest = status === 'guest';
  // While the session is being restored nobody is known yet: buttons are disabled, no login prompt.
  const restoring = status === 'loading';
  const mine: MyVotes = detail.my_votes ?? { like: false, credibility: null };
  const allowed = (detail.allowed_actions ?? []).includes('vote');
  // A like on a folded claim can still be withdrawn (CI-B-003 (4)); only its author sees the claim.
  const unlikeOnly = !guest && !restoring && !allowed && detail.claim.status === 'folded' && mine.like;
  const canVote = guest || restoring || allowed || unlikeOnly;
  const stats = detail.stats;
  if (!canVote && !stats) return null;
  const creator = !guest && user?.id === detail.creator.id;
  const detailKey = ['claims', claimId, 'detail'];
  const path = { claim_id: claimId };

  const send = async (intent: Intent) => {
    if (inFlight.current) return;
    if (intent === mine.credibility) return;
    inFlight.current = true;
    setBusy(intent);
    setError(null);
    try {
      const r =
        intent === 'unlike'
          ? await api.DELETE('/api/v1/claims/{claim_id}/votes/like', { params: { path } })
          : await (() => {
              const body =
                intent === 'like'
                  ? ({ kind: 'like', value: 'like' } as const)
                  : ({ kind: 'credibility', value: intent } as const);
              return api.POST('/api/v1/claims/{claim_id}/votes', {
                params: { path, header: { 'Idempotency-Key': keys.keyFor(body) } },
                body,
              });
            })();
      if (r.data) {
        keys.done();
        const votes = r.data;
        qc.setQueryData<ClaimDetail>(detailKey, (old) => (old ? { ...old, my_votes: votes } : old));
        // A summary request refused before the vote must not stay cached (FR-PL-3).
        if (intent === 'credible' || intent === 'not_credible')
          void qc.invalidateQueries({ queryKey: ['claims', claimId, 'ai-summary'] });
        await qc.invalidateQueries({ queryKey: detailKey });
        return;
      }
      const e = toUiError(r.error, r.response);
      setError(errorText(e));
      // E34: the claim was folded meanwhile; read it again so the page shows its current state.
      if (e.code === 'CLAIM_FOLDED' || e.code === 'NOT_FOUND')
        void qc.invalidateQueries({ queryKey: detailKey });
    } catch {
      setError(networkError().message);
    } finally {
      inFlight.current = false;
      setBusy(null);
    }
  };

  const click = (intent: Intent) => guard('vote', () => void send(intent));
  const disabled = busy !== null || restoring;

  const credibilityButtons = canVote && !creator && !unlikeOnly;

  return (
    <Space direction="vertical" style={{ width: '100%' }}>
      <Row gutter={[16, 16]} data-testid="vote-columns">
        <Col xs={24} md={12}>
          <Card size="small" title="喜爱度" data-testid="like-column" style={{ height: '100%' }}>
            <Space direction="vertical" style={{ width: '100%' }}>
              {stats && <LikeBar stats={stats} />}
              {canVote && (
                <Button
                  type={mine.like ? 'primary' : 'default'}
                  aria-pressed={mine.like}
                  loading={busy === 'like' || busy === 'unlike'}
                  disabled={disabled && busy !== 'like' && busy !== 'unlike'}
                  onClick={() => click(mine.like ? 'unlike' : 'like')}
                >
                  {mine.like ? '已喜欢' : '喜欢'}
                </Button>
              )}
            </Space>
          </Card>
        </Col>
        <Col xs={24} md={12}>
          <Card size="small" title="可信度" data-testid="credibility-column" style={{ height: '100%' }}>
            <Space direction="vertical" style={{ width: '100%' }}>
              {stats && <CredibilityBar stats={stats} />}
              {credibilityButtons && !mine.credibility && (
                <Typography.Text type="secondary">投了可信度票后才能看到统计和 AI 总结</Typography.Text>
              )}
              {credibilityButtons && (
                <Space wrap>
                  <Button
                    type={mine.credibility === 'credible' ? 'primary' : 'default'}
                    aria-pressed={mine.credibility === 'credible'}
                    loading={busy === 'credible'}
                    disabled={disabled && busy !== 'credible'}
                    onClick={() => click('credible')}
                  >
                    可信
                  </Button>
                  <Button
                    type={mine.credibility === 'not_credible' ? 'primary' : 'default'}
                    danger={mine.credibility === 'not_credible'}
                    aria-pressed={mine.credibility === 'not_credible'}
                    loading={busy === 'not_credible'}
                    disabled={disabled && busy !== 'not_credible'}
                    onClick={() => click('not_credible')}
                  >
                    不可信
                  </Button>
                </Space>
              )}
              {canVote && creator && !unlikeOnly && (
                <Typography.Text type="secondary">发起人不能给自己的说法投可信度票</Typography.Text>
              )}
              {unlikeOnly && !stats && (
                <Typography.Text type="secondary">说法已折叠，不能再投可信度票</Typography.Text>
              )}
            </Space>
          </Card>
        </Col>
      </Row>
      {error && <Alert type="error" showIcon message={error} data-testid="vote-error" />}
    </Space>
  );
}
