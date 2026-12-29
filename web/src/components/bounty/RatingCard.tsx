import { useState } from 'react';
import { Button, Input, Typography, theme } from 'antd';
import { Link } from 'react-router-dom';
import type { components } from '../../api/schema';
import { charLength } from '../../lib/claimRules';
import {
  AI_RATES_NOBODY,
  RATING_COMMENT_MAX,
  RATING_NEEDS_STAR,
  RATING_TITLE,
  THEIRS_HIDDEN,
  THEIRS_NONE,
  otherParty,
  ratedText,
  ratingLine,
  ratingState,
  windowOpen,
} from '../../lib/ratingRules';
import { formatTime } from '../../lib/time';
import { useBountyAction } from './useBountyAction';

type BountyDetail = components['schemas']['BountyDetail'];

const STARS = [1, 2, 3, 4, 5] as const;
/** The prototype's 44 px star buttons and 28 px glyph; the theme has no token for either. */
const STAR_PX = 44;
const STAR_FONT_PX = 28;

/**
 * 验收后评价回访 (FR-BT-8, CI-O-008), the card of `docs/prototype/Profile.dc.html` (我发起的), also shown on the
 * bounty page. Everything comes from `BountyDetail` (`ratingState`):
 * - the form (five stars, an optional comment up to 500 characters, 「提交评价」) while `rating_closes_at` is in
 *   the future and `my_rating` is null;
 * - after rating, 「已评价 N 星，谢谢反馈。」 and the own comment;
 * - the other party's rating when `their_rating` is sent; until then a line that it appears once both have rated
 *   or the window has closed; after the window without one, that none came. UTrust AI as taker rates nobody;
 * - after the window without a rating of one's own: a line and no form.
 * Not a party, or not completed (or a server without FR-BT-8): nothing.
 *
 * `rateBounty` runs through `useBountyAction` (one request at a time, an `Idempotency-Key` per intent). Any answer
 * reads the bounty again; a 409 (rated already, window closed) shows the server's message, and the reloaded detail
 * then shows the state that won. The prototype's tag chips and 「证据解决了你的问题吗」 are not in the contract
 * (CI-C-019 (1)).
 */
export function RatingCard({ d, withTitle = false }: { d: BountyDetail; withTitle?: boolean }) {
  const { token } = theme.useToken();
  const { run, busy } = useBountyAction(d.bounty.id);
  const [stars, setStars] = useState(0);
  const [comment, setComment] = useState('');
  const [error, setError] = useState('');
  const [justRated, setJustRated] = useState<number | null>(null);
  const state = ratingState(d);
  if (state === 'none') return null;

  const mine = d.my_rating?.stars ?? justRated;
  const tooLong = charLength(comment) > RATING_COMMENT_MAX;
  const submit = async () => {
    if (!stars) {
      setError(RATING_NEEDS_STAR);
      return;
    }
    if (tooLong) return;
    setError('');
    const text = comment.trim();
    const r = await run({ kind: 'rate', body: text ? { stars, comment: text } : { stars } });
    if (r.ok) setJustRated(stars);
    else if (r.failure.text) setError(r.failure.text);
  };

  let theirs: string;
  if (d.their_rating) theirs = `对方的评价：${ratingLine(d.their_rating)}`;
  else if (d.my_role === 'poster' && d.bounty.mode === 'ai') theirs = AI_RATES_NOBODY;
  else theirs = windowOpen(d) ? THEIRS_HIDDEN : THEIRS_NONE;

  return (
    <section
      data-testid="rating-card"
      data-state={mine !== null ? 'rated' : state}
      style={{
        border: `${token.lineWidth}px ${token.lineType} ${token.colorBorder}`,
        borderRadius: token.borderRadiusLG,
        padding: token.padding,
        display: 'flex',
        flexDirection: 'column',
        gap: token.marginSM,
      }}
    >
      {/* In the profile's list the section above carries the heading once. */}
      {!withTitle && (
        <Typography.Title level={2} style={{ margin: 0, fontSize: token.fontSizeLG }}>
          {RATING_TITLE}
        </Typography.Title>
      )}
      <div data-testid="rating-intro">
        {withTitle ? (
          <>
            悬赏「<Link to={`/bounties/${d.bounty.id}`}>{d.bounty.claim.title}</Link>」已完成，
          </>
        ) : (
          '悬赏已完成，'
        )}
        {otherParty(d)}。评价计入对方的服务评分，不影响核实信誉分。
      </div>

      {mine !== null ? (
        <div
          role="status"
          data-testid="rating-done"
          style={{
            background: token.colorSuccessBg,
            borderRadius: token.borderRadius,
            padding: token.paddingSM,
            fontWeight: token.fontWeightStrong,
          }}
        >
          {ratedText(mine)}
          {d.my_rating?.comment && (
            <div style={{ fontWeight: 'normal', whiteSpace: 'pre-wrap' }} data-testid="rating-my-comment">
              你的评价：{d.my_rating.comment}
            </div>
          )}
        </div>
      ) : state === 'open' ? (
        <div
          data-testid="rating-form"
          style={{ display: 'flex', flexDirection: 'column', gap: token.marginXS }}
        >
          <div role="group" aria-label="服务评分" style={{ display: 'flex', gap: 6, alignItems: 'center' }}>
            <span>服务评分</span>
            {STARS.map((n) => (
              <button
                key={n}
                type="button"
                aria-label={`${n} 星`}
                aria-pressed={stars === n}
                onClick={() => {
                  setStars(n);
                  setError('');
                }}
                style={{
                  width: STAR_PX,
                  height: STAR_PX,
                  border: 0,
                  background: 'none',
                  cursor: 'pointer',
                  fontSize: STAR_FONT_PX,
                  color: n <= stars ? token.colorWarning : token.colorTextQuaternary,
                }}
              >
                ★
              </button>
            ))}
          </div>
          <Input.TextArea
            aria-label="补充评价"
            placeholder="补充评价（选填）"
            autoSize={{ minRows: 2 }}
            count={{ max: RATING_COMMENT_MAX, strategy: charLength }}
            value={comment}
            status={tooLong ? 'error' : undefined}
            onChange={(e) => setComment(e.target.value)}
          />
          <div style={{ display: 'flex', gap: token.marginSM, alignItems: 'center', flexWrap: 'wrap' }}>
            <Button
              type="primary"
              size="large"
              loading={busy === 'rate'}
              disabled={tooLong}
              autoInsertSpace={false}
              onClick={() => void submit()}
              style={{ fontWeight: token.fontWeightStrong }}
            >
              提交评价
            </Button>
            <Typography.Text type="secondary" data-testid="rating-closes">
              {`评价截止 ${formatTime(d.rating_closes_at!)}`}
            </Typography.Text>
          </div>
        </div>
      ) : (
        <Typography.Text type="secondary" data-testid="rating-closed">
          {`评价期已于 ${formatTime(d.rating_closes_at!)} 结束，你没有评价。`}
        </Typography.Text>
      )}

      {error && (
        <Typography.Text strong type="danger" role="alert" data-testid="rating-error">
          {error}
        </Typography.Text>
      )}
      <div data-testid="rating-theirs" style={{ whiteSpace: 'pre-wrap' }}>
        {theirs}
      </div>
    </section>
  );
}
