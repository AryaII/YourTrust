import { Button, Typography } from 'antd';
import { useQueryClient } from '@tanstack/react-query';
import { useEffect, useRef, useState } from 'react';
import { api, session } from '../api/client';
import { errorText, networkError, toUiError } from '../api/errors';
import { useLoginPrompt, useSession } from '../auth/useSession';
import { FAVOURITES_KEY, FAV_NOTE, type FavouriteTarget } from '../lib/favourites';
import { useIntentKey } from '../lib/intentKey';

/** Shown after a 5xx or a network error: the save keeps its key, so pressing again cannot save twice. */
export const FAV_UNKNOWN = '结果未知，请再按一次';

type Local = { owner: string; id: string | null };

/**
 * 「收藏 / 已收藏」 (FR-CL-7) on the claim page and the bounty page, as the prototype draws it (`Claim.dc.html`,
 * `Detail.dc.html`): an outlined button that is filled when saved (`aria-pressed`), with 「已收藏，可在个人主页查看
 * 进展」 next to it after a save.
 *
 * - `savedId` is the server's word (`ClaimDetail.my_favourite_id`); `undefined` when the page cannot know (the bounty
 *   page: `BountyDetail` has no such field, CI-C-017 (1)). Then the button starts as 「收藏」; pressing it on a
 *   saved bounty is harmless, because `addFavourite` answers the existing row (CI-B-023 (2)), and the button turns
 *   into 「已收藏」 with the id that 取消收藏 needs.
 * - A guest gets the login prompt (FR-AC-8; trigger `other`: the schema has no favourite trigger, CI-C-017 (2)).
 * - One request at a time. A save sends an `Idempotency-Key` kept until a definitive answer, so a retry after a 5xx
 *   or a network error cannot save twice. A remove that answers 404 means the row is gone already (CI-B-023 (3)):
 *   shown as not saved.
 * - The answer of a request sent for another user (sign-out, account switch meanwhile) is dropped.
 */
export function FavouriteButton({
  target,
  targetId,
  savedId,
  onChanged,
}: {
  target: FavouriteTarget;
  targetId: string;
  savedId?: string | null;
  /** Called after a definitive answer, for the page to read its own data again. */
  onChanged?: () => void;
}) {
  const qc = useQueryClient();
  const keys = useIntentKey();
  const prompt = useLoginPrompt();
  const state = useSession();
  const owner = state.user?.id ?? null;
  const inFlight = useRef(false);
  const [busy, setBusy] = useState(false);
  const [local, setLocal] = useState<Local | null>(null);
  const [note, setNote] = useState<{ owner: string; text: string; error: boolean } | null>(null);

  // A new word from the server (the claim was read again) replaces what this button remembered.
  useEffect(() => setLocal(null), [savedId]);

  const mine = local && local.owner === owner ? local : null;
  const favId = owner === null ? null : mine ? mine.id : (savedId ?? null);
  const shownNote = note && note.owner === owner ? note : null;

  const settle = (by: string, id: string | null, text: string) => {
    setLocal({ owner: by, id });
    setNote(text ? { owner: by, text, error: false } : null);
    void qc.invalidateQueries({ queryKey: FAVOURITES_KEY });
    onChanged?.();
  };

  const toggle = async () => {
    // While the session is being restored the reader may be signed in: a press then does nothing (review nit 4).
    if (state.status === 'loading') return;
    if (state.status !== 'user') {
      prompt('other');
      return;
    }
    if (inFlight.current) return;
    const by = session.getState().user?.id ?? null;
    if (by === null) return;
    const same = () => (session.getState().user?.id ?? null) === by;
    inFlight.current = true;
    setBusy(true);
    try {
      if (favId === null) {
        const body = { target_type: target, target_id: targetId };
        const r = await api.POST('/api/v1/favourites', {
          params: { header: { 'Idempotency-Key': keys.keyFor({ by, ...body }) } },
          body,
        });
        if (!same()) return;
        if (r.data !== undefined) {
          keys.done();
          settle(by, r.data.id, FAV_NOTE[target]);
          return;
        }
        const e = toUiError(r.error, r.response);
        const status = e.status ?? r.response.status;
        const unknown = status >= 500 || e.code === 'REQUEST_IN_PROGRESS';
        if (!unknown) keys.done();
        setNote({ owner: by, text: unknown ? `${errorText(e)}。${FAV_UNKNOWN}` : errorText(e), error: true });
      } else {
        const r = await api.DELETE('/api/v1/favourites/{favourite_id}', {
          params: { path: { favourite_id: favId } },
        });
        if (!same()) return;
        if (r.data !== undefined || r.response.status === 404) {
          settle(by, null, '');
          return;
        }
        setNote({ owner: by, text: errorText(toUiError(r.error, r.response)), error: true });
      }
    } catch {
      if (same()) setNote({ owner: by, text: `${networkError().message}。${FAV_UNKNOWN}`, error: true });
    } finally {
      inFlight.current = false;
      setBusy(false);
    }
  };

  const saved = favId !== null;
  return (
    <span style={{ display: 'inline-flex', alignItems: 'center', gap: 12, flexWrap: 'wrap' }}>
      {shownNote && (
        <Typography.Text
          role={shownNote.error ? 'alert' : 'status'}
          type={shownNote.error ? 'danger' : 'success'}
          data-testid="favourite-note"
        >
          {shownNote.text}
        </Typography.Text>
      )}
      <Button
        size="large"
        type={saved ? 'primary' : 'default'}
        aria-pressed={saved}
        loading={busy}
        onClick={() => void toggle()}
        style={{ fontWeight: 700 }}
        data-testid="favourite-button"
        autoInsertSpace={false}
      >
        {saved ? '已收藏' : '收藏'}
      </Button>
    </span>
  );
}
