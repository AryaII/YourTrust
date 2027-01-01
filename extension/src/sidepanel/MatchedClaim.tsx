import { useCallback, useEffect, useMemo, useState } from 'react';
import { Typography } from 'antd';
import type { Api } from '../api/http';
import type { SessionState } from '../auth/session';
import { webUrl } from '../shared/config';
import { AiSummaryBox } from './AiSummaryBox';
import { EvidenceForm } from './EvidenceForm';
import { EvidenceList, useEvidence } from './EvidenceList';
import { evidenceAnchor, numbersByEvidence } from './summaryRefs';
import { useAiSummary } from './useAiSummary';
import { useClaimDetail, type MyVotes } from './useClaimDetail';
import { VoteRows } from './VoteRows';

/** What an opened card asks a guest to sign in for (telemetry `login_prompted.trigger`). */
export type CardLoginTrigger = 'vote' | 'evidence';

/** How long an evidence item stays marked after a click on its marker in the AI summary. */
export const MARK_MS = 2000;

/**
 * The body of an opened claim card bound to this page (prototype `Main.dc.html`, 已匹配), top to bottom: the vote
 * rows, the AI summary after the credibility vote (before it: 「投票后显示 AI 总结」), 「事实证据」 (3 items),
 * 「提交证据」, then 「打开说法页」 and 「发起悬赏核实」. No vote numbers anywhere (FR-PL-2).
 *
 * A signed-in user's `getClaim` is read once here and serves the votes, the summary and the links. 「提交证据」 is a
 * small form in the card (CI-C-009 (4) option (b), `EvidenceForm`); after it succeeds the evidence is read again.
 * 「发起悬赏核实」 opens the website. Both are offered to a guest (who gets the login prompt) and to a user whose
 * `allowed_actions` has `add_evidence` or `create_bounty` (CI-A-012 (2)).
 */
export function MatchedClaim({
  api,
  claimId,
  auth,
  onLoginPrompt,
}: {
  api: Api;
  claimId: string;
  auth: SessionState;
  onLoginPrompt: (trigger: CardLoginTrigger) => void;
}) {
  const userId = auth.status === 'user' ? auth.user.id : null;
  const [detail, setVotes] = useClaimDetail(api, claimId, userId);
  const [evidenceGeneration, setEvidenceGeneration] = useState(0);
  const evidence = useEvidence(api, claimId, evidenceGeneration);
  const [generation, setGeneration] = useState(0);
  const [marked, setMarked] = useState<string | null>(null);
  const d = detail.kind === 'ok' ? detail.detail : null;
  // The creator may read the summary without a vote (CI-C-003 (3)): the server says so in ai_summary_available.
  const voted = d !== null && (Boolean(d.my_votes?.credibility) || d.ai_summary_available);
  const summary = useAiSummary(api, claimId, voted, generation);

  useEffect(() => {
    if (marked === null) return;
    const t = setTimeout(() => setMarked(null), MARK_MS);
    return () => clearTimeout(t);
  }, [marked]);

  const numbers = useMemo(() => numbersByEvidence(summary.data?.references), [summary.data]);
  const shown = useMemo(
    () => new Set(evidence.kind === 'ok' ? evidence.items.map((e) => e.id) : []),
    [evidence],
  );

  const onVotes = useCallback(
    (votes: MyVotes, credibility: boolean) => {
      setVotes(votes);
      // A new credibility vote: the summary is asked again (a 403 from before the vote must not stay).
      if (credibility) setGeneration((g) => g + 1);
    },
    [setVotes],
  );

  function onReference(evidenceId: string) {
    setMarked(evidenceId);
    const el = document.getElementById(evidenceAnchor(evidenceId));
    el?.scrollIntoView?.({ block: 'nearest', behavior: 'smooth' });
    el?.focus({ preventScroll: true });
  }

  const guest = auth.status === 'guest';
  const allowed = (action: string) => guest || (d !== null && (d.allowed_actions ?? []).includes(action));
  const canVote = guest || (d !== null && allowed('vote') && d.creator.id !== userId);
  // The evidence form is hidden only once the claim says no (or cannot be read). While a signed-in user's claim is
  // read it stays mounted, unable to send: a guest who signs in from the prompt keeps what they typed.
  const evidenceDenied =
    auth.status === 'user' && (detail.kind === 'missing' || (d !== null && !allowed('add_evidence')));
  const evidenceWaiting = auth.status === 'loading' || (auth.status === 'user' && d === null);

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
      <VoteRows
        api={api}
        claimId={claimId}
        auth={auth}
        detail={detail}
        onVotes={onVotes}
        onLoginPrompt={() => onLoginPrompt('vote')}
      />
      {voted ? (
        <AiSummaryBox summary={summary} shown={shown} onReference={onReference} />
      ) : (
        canVote && <Typography.Text type="secondary">投票后显示 AI 总结</Typography.Text>
      )}
      <Typography.Text strong>事实证据</Typography.Text>
      <EvidenceList
        claimId={claimId}
        state={evidence}
        numbers={numbers}
        marked={marked}
        onRetry={() => setEvidenceGeneration((g) => g + 1)}
      />
      {!evidenceDenied && (
        <EvidenceForm
          api={api}
          claimId={claimId}
          userId={userId}
          waiting={evidenceWaiting}
          onLoginPrompt={() => onLoginPrompt('evidence')}
          onSubmitted={() => setEvidenceGeneration((g) => g + 1)}
        />
      )}
      <div style={{ display: 'flex', justifyContent: 'space-between' }}>
        <Typography.Link href={webUrl.claim(claimId)} target="_blank" rel="noreferrer">
          打开说法页
        </Typography.Link>
        {allowed('create_bounty') && (
          <Typography.Link href={webUrl.createBounty(claimId)} target="_blank" rel="noreferrer">
            发起悬赏核实
          </Typography.Link>
        )}
      </div>
    </div>
  );
}
