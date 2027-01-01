import { useEffect, useRef, useState } from 'react';
import { Alert, Button, Empty, Spin, Tag, Typography, theme } from 'antd';
import { NETWORK_MESSAGE, errorText, type Api, type UiError } from '../api/http';
import type { Evidence } from '../api/types';
import { webUrl } from '../shared/config';
import { STANCE_LABEL, isHttpUrl } from './labels';
import { evidenceAnchor } from './summaryRefs';

/** 13.1 事实证据: 3 items per claim, newest first; fewer shows what there is; none shows 「暂无证据」 and an entry. */
export const EVIDENCE_SHOWN = 3;

export type EvidenceState =
  | { kind: 'loading' }
  | { kind: 'error'; error: UiError }
  /** `refetchError`: the last re-read failed; the items are the ones of the read before (CI-C-020). */
  | { kind: 'ok'; items: Evidence[]; refetchError?: UiError; retrying?: boolean };

/**
 * The 3 newest active evidence items of a claim (FR-PL-2). A new `generation` reads them again (after the panel's
 * evidence form sent one) and keeps the items on screen until the answer arrives; a new claim starts from loading.
 */
export function useEvidence(api: Api, claimId: string, generation = 0): EvidenceState {
  const [state, setState] = useState<EvidenceState>({ kind: 'loading' });
  const shownFor = useRef<string | null>(null);
  useEffect(() => {
    let live = true;
    const again = shownFor.current === claimId;
    if (!again) setState({ kind: 'loading' });
    // A re-read while the bar is up (its 重试): the button spins until the answer.
    else setState((s) => (s.kind === 'ok' && s.refetchError ? { ...s, retrying: true } : s));
    shownFor.current = claimId;
    // A failed re-read keeps the items on screen (they were right a moment ago) and carries the error for the bar
    // above them (CI-C-020); a failed first read, or a 404 (the claim is gone), says why instead of the items.
    const failed = (error: UiError) =>
      setState((s) =>
        again && s.kind === 'ok' && error.status !== 404
          ? { kind: 'ok', items: s.items, refetchError: error }
          : { kind: 'error', error },
      );
    void api
      .GET('/api/v1/claims/{claim_id}/evidences', {
        path: { claim_id: claimId },
        query: { page: 1, page_size: EVIDENCE_SHOWN },
      })
      .catch(() => null)
      .then((r) => {
        if (!live) return;
        if (!r) failed({ code: 'NETWORK', message: NETWORK_MESSAGE });
        else if (r.error) failed(r.error);
        else
          setState({
            kind: 'ok',
            items: r.data.items.filter((e) => e.status === 'active').slice(0, EVIDENCE_SHOWN),
          });
      });
    return () => {
      live = false;
    };
  }, [api, claimId, generation]);
  return state;
}

/**
 * 「事实证据」 of one claim (FR-PL-2, prototype `Main.dc.html`): author, stance, the text and 「查看原文」. Only
 * evidence: no vote count, no percentage. An item the AI summary cites carries the same numbers as its markers
 * (`numbers`, CI-C-008 (9)); `marked` is the item a marker was just clicked for. Text from users is plain text.
 */
export function EvidenceList({
  claimId,
  state,
  numbers,
  marked,
  onRetry,
}: {
  claimId: string;
  state: EvidenceState;
  numbers: Map<string, number[]>;
  marked: string | null;
  /** Reads the evidence again (重试 on the bar of a failed re-read). */
  onRetry?: () => void;
}) {
  const { token } = theme.useToken();
  if (state.kind === 'loading') return <Spin size="small" />;
  if (state.kind === 'error') return <Alert type="warning" showIcon message={errorText(state.error)} />;
  // CI-C-020 (`docs/conventions.md` §4): a failed re-read keeps the items and says so above them, with 重试.
  const bar = state.refetchError && (
    <Alert
      type="error"
      showIcon
      data-testid="refetch-error"
      message={errorText(state.refetchError)}
      action={
        onRetry && (
          <Button size="small" loading={state.retrying} onClick={onRetry}>
            重试
          </Button>
        )
      }
    />
  );
  if (state.items.length === 0) {
    return (
      <>
        {bar}
        <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="暂无证据">
          <Typography.Link href={webUrl.claim(claimId)} target="_blank" rel="noreferrer">
            补充证据
          </Typography.Link>
        </Empty>
      </>
    );
  }
  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
      {bar}
      {state.items.map((e) => {
        const ns = numbers.get(e.id) ?? [];
        return (
          <div
            key={e.id}
            id={evidenceAnchor(e.id)}
            tabIndex={-1}
            data-testid="evidence-item"
            data-marked={marked === e.id ? 'true' : undefined}
            style={{
              borderRadius: 6,
              padding: marked === e.id ? 4 : 0,
              outline: 'none',
              background: marked === e.id ? token.colorPrimaryBg : undefined,
              transition: 'background 0.3s',
            }}
          >
            <div>
              {ns.length > 0 && (
                <Typography.Text strong data-testid="evidence-number">
                  {ns.map((n) => `[${n}]`).join('')}{' '}
                </Typography.Text>
              )}
              <Typography.Text strong>{e.author.nickname}</Typography.Text>
              <Tag style={{ marginLeft: 8 }} color={e.stance === 'support' ? 'green' : 'red'}>
                {STANCE_LABEL[e.stance]}
              </Tag>
            </div>
            <Typography.Paragraph style={{ margin: '2px 0 0' }} ellipsis={{ rows: 3 }}>
              {e.body}
            </Typography.Paragraph>
            {isHttpUrl(e.source_url) && (
              <Typography.Link
                href={e.source_url}
                target="_blank"
                rel="noreferrer nofollow"
                title={e.source_url}
              >
                查看原文
              </Typography.Link>
            )}
          </div>
        );
      })}
    </div>
  );
}
