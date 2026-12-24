import { Alert, Button, Progress, Space, Typography, theme as antTheme } from 'antd';
import { useQueryClient } from '@tanstack/react-query';
import { useRef, useState, type ReactNode } from 'react';
import { api } from '../../api/client';
import { errorText, networkError, toUiError } from '../../api/errors';
import type { components } from '../../api/schema';
import { useRequireLogin, useSession } from '../../auth/useSession';
import { credibilityPercent, likePercent, likeShare } from '../../lib/claimRules';
import { CREDIBILITY_LEVELS, type Credibility } from '../../lib/claimLabels';
import { useIntentKey } from '../../lib/intentKey';

type ClaimDetail = components['schemas']['ClaimDetail'];
type ClaimStats = components['schemas']['ClaimStats'];
type MyVotes = components['schemas']['MyVotes'];

type Intent = Credibility | 'like' | 'dislike' | 'unlike';
const isCredibility = (i: Intent): i is Credibility => CREDIBILITY_LEVELS.some((l) => l.value === i);

interface BarPart {
  key: string;
  label: string;
  pct: number;
  /** The text in brackets after the percentage, e.g. 「31 票」. */
  count: string;
  color: string;
}

/** One stacked bar and its legend, as in the prototype's 投票统计 (colour swatch, label, percentage). */
function StackedBar({
  parts,
  label,
  testIdPrefix,
}: {
  parts: BarPart[];
  label: string;
  testIdPrefix: string;
}) {
  const { token } = antTheme.useToken();
  return (
    <>
      <div
        role="img"
        aria-label={label}
        style={{
          display: 'flex',
          height: 14,
          borderRadius: 7,
          overflow: 'hidden',
          background: token.colorFillSecondary,
          margin: '4px 0 8px',
        }}
      >
        {parts.map((p) =>
          p.pct > 0 ? (
            <div
              key={p.key}
              data-testid={`${testIdPrefix}-part-${p.key}`}
              style={{ width: `${p.pct}%`, background: p.color }}
            />
          ) : null,
        )}
      </div>
      <Space size="middle" wrap>
        {parts.map((p) => (
          <Typography.Text key={p.key}>
            <span
              aria-hidden
              style={{ display: 'inline-block', width: 10, height: 10, marginRight: 4, background: p.color }}
            />
            {p.label} {p.pct}%（{p.count}）
          </Typography.Text>
        ))}
      </Space>
    </>
  );
}

/**
 * Credibility in three parts, 可信, 部分可信 and 不可信 (FR-CL-3, CI-O-003): each count ÷ the sum of the three,
 * 0 % each when the sum is 0. A missing `partly_credible_count` (an older server) counts as 0. Reads only the
 * credibility counts. Colours are the theme's success, warning and error, as the prototype's green, amber, red.
 * The heading gives the number of credibility votes, 「可信度 · N 人」, as the prototype does.
 */
function CredibilityBar({ stats }: { stats: ClaimStats }) {
  const { token } = antTheme.useToken();
  const c = credibilityPercent(stats);
  const parts: BarPart[] = [
    {
      key: 'credible',
      label: '可信',
      pct: c.credible,
      count: `${stats.credible_count} 票`,
      color: token.colorSuccess,
    },
    {
      key: 'partly',
      label: '部分可信',
      pct: c.partly,
      count: `${stats.partly_credible_count ?? 0} 票`,
      color: token.colorWarning,
    },
    {
      key: 'not',
      label: '不可信',
      pct: c.notCredible,
      count: `${stats.not_credible_count} 票`,
      color: token.colorError,
    },
  ];
  return (
    <div data-testid="credibility-bar">
      <Typography.Text>可信度 · {c.total} 人</Typography.Text>
      {c.total === 0 && <Typography.Paragraph type="secondary">还没有可信度投票</Typography.Paragraph>}
      <StackedBar
        parts={parts}
        label={parts.map((p) => `${p.label} ${p.pct}%`).join('，')}
        testIdPrefix="credibility"
      />
    </div>
  );
}

/**
 * The like bar. With `dislike_count` (CI-O-002): likes ÷ (likes + dislikes), 0 % when both are 0, drawn as the
 * prototype's two-part bar 喜欢 / 不喜欢 under 「喜爱度 · N 人 · 喜欢 ÷（喜欢 + 不喜欢）」. Without it (an older
 * server): likes as a share of `participant_count` (CI-C-002 (1)), as before. Reads only the like counts, so a
 * credibility vote never moves it.
 */
function LikeBar({ stats }: { stats: ClaimStats }) {
  const { token } = antTheme.useToken();
  const share = likeShare(stats);
  if (share) {
    const total = share.likes + share.dislikes;
    const parts: BarPart[] = [
      { key: 'like', label: '喜欢', pct: share.like, count: `${share.likes} 人`, color: token.colorPrimary },
      {
        key: 'dislike',
        label: '不喜欢',
        pct: total === 0 ? 0 : 100 - share.like,
        count: `${share.dislikes} 人`,
        color: token.colorTextQuaternary,
      },
    ];
    return (
      <div data-testid="like-bar">
        <Typography.Text>喜爱度 · {total} 人 · 喜欢 ÷（喜欢 + 不喜欢）</Typography.Text>
        <StackedBar parts={parts} label={`喜爱度 ${share.like}%`} testIdPrefix="like" />
      </div>
    );
  }
  const like = likePercent(stats);
  return (
    <div data-testid="like-bar">
      {like === null ? (
        <Typography.Paragraph type="secondary">还没有人投票</Typography.Paragraph>
      ) : (
        <>
          <Progress
            percent={like}
            showInfo={false}
            strokeColor={token.colorPrimary}
            aria-label={`喜爱度 ${like}%`}
          />
          <Typography.Text>
            喜爱度 {like}%（{stats.like_count} 人喜欢）
          </Typography.Text>
        </>
      )}
    </div>
  );
}

/** A block of the side column, as the prototype's sections: a bold heading, the content below. */
function Section({ title, testId, children }: { title: string; testId: string; children: ReactNode }) {
  return (
    <section data-testid={testId} style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
      <Typography.Text strong>{title}</Typography.Text>
      {children}
    </section>
  );
}

/**
 * The side column of the claim page as in the prototype (`docs/prototype/Claim.dc.html`): 「你觉得它是真的吗？」
 * with the three credibility buttons, 「你喜欢这条说法吗？」 with 喜欢 and 不喜欢, then 「投票统计」 with both bars
 * (FR-CL-3, FR-CL-4). The statistics appear only when the server sends `stats` (after a credibility vote, or for
 * the creator: CI-B-004 (7)). Unlike the prototype, the credibility buttons stay after a vote: the contract lets
 * the vote be changed (a second vote of the same kind replaces the first).
 *
 * Like and credibility votes (FR-CL-4, spec 13.2): one vote of each kind, completely separate. A credibility vote
 * can be changed to another of its three values (可信, 部分可信, 不可信; CI-O-003). The like kind has 「喜欢」 and
 * 「不喜欢」 (CI-O-002): pressing the one that is active removes the vote (`removeLike`), pressing the other
 * replaces it. Every button is disabled from the click until the response (spec 13.2), and a second click while a
 * request is in flight sends nothing, so a double click is one request (E33). Clicking the value already chosen
 * sends nothing either.
 *
 * After a vote the claim is read again at once, so the bars appear or move well within the 5 s of FR-CL-4.
 * The creator cannot cast a credibility vote on their own claim (CI-B-003 (1), 403), only like or dislike it.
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
  const liked = mine.like;
  // An older server sends no `dislike`; the contract says the two are never both true.
  const disliked = !liked && mine.dislike === true;
  // A like or dislike on a folded claim can still be withdrawn (CI-B-003 (4)); only its author sees the claim.
  const unlikeOnly =
    !guest && !restoring && !allowed && detail.claim.status === 'folded' && (liked || disliked);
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
                intent === 'like' || intent === 'dislike'
                  ? ({ kind: 'like', value: intent } as const)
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
        if (isCredibility(intent)) void qc.invalidateQueries({ queryKey: ['claims', claimId, 'ai-summary'] });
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

  const row = { display: 'flex', gap: 8 } as const;
  const showCredibility = credibilityButtons || (canVote && creator && !unlikeOnly) || (unlikeOnly && !stats);

  return (
    <div data-testid="vote-panel" style={{ display: 'flex', flexDirection: 'column', gap: 22 }}>
      {showCredibility && (
        <Section title="你觉得它是真的吗？" testId="credibility-column">
          {credibilityButtons && (
            <div style={row}>
              {CREDIBILITY_LEVELS.map(({ value, label }) => (
                <Button
                  key={value}
                  size="large"
                  style={{ flex: 1 }}
                  type={mine.credibility === value ? 'primary' : 'default'}
                  danger={value === 'not_credible' && mine.credibility === value}
                  aria-pressed={mine.credibility === value}
                  loading={busy === value}
                  disabled={disabled && busy !== value}
                  onClick={() => click(value)}
                >
                  {label}
                </Button>
              ))}
            </div>
          )}
          {credibilityButtons && mine.credibility && (
            <Typography.Text type="secondary">可以改投另一项</Typography.Text>
          )}
          {creator && !unlikeOnly && (
            <Typography.Text type="secondary">发起人不能给自己的说法投可信度票</Typography.Text>
          )}
          {unlikeOnly && !stats && (
            <Typography.Text type="secondary">说法已折叠，不能再投可信度票</Typography.Text>
          )}
        </Section>
      )}
      {canVote && (
        <Section title="你喜欢这条说法吗？" testId="like-column">
          <div style={row}>
            {/* On a folded claim only the active one is left, to withdraw it. */}
            {(!unlikeOnly || liked) && (
              <Button
                size="large"
                style={{ flex: 1 }}
                type={liked ? 'primary' : 'default'}
                aria-pressed={liked}
                loading={busy === 'like' || (busy === 'unlike' && liked)}
                disabled={disabled && busy !== 'like' && !(busy === 'unlike' && liked)}
                onClick={() => click(liked ? 'unlike' : 'like')}
              >
                喜欢
              </Button>
            )}
            {(!unlikeOnly || disliked) && (
              <Button
                size="large"
                style={{ flex: 1 }}
                type={disliked ? 'primary' : 'default'}
                aria-pressed={disliked}
                loading={busy === 'dislike' || (busy === 'unlike' && disliked)}
                disabled={disabled && busy !== 'dislike' && !(busy === 'unlike' && disliked)}
                onClick={() => click(disliked ? 'unlike' : 'dislike')}
              >
                不喜欢
              </Button>
            )}
          </div>
          <Typography.Text type="secondary">
            {liked || disliked ? '喜爱度和可信度互不影响；再点一次取消' : '喜爱度和可信度互不影响'}
          </Typography.Text>
        </Section>
      )}
      {stats && (
        <Section title="投票统计" testId="vote-stats">
          <CredibilityBar stats={stats} />
          <LikeBar stats={stats} />
        </Section>
      )}
      {error && <Alert type="error" showIcon message={error} data-testid="vote-error" />}
    </div>
  );
}
