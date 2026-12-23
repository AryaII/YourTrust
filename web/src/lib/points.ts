/**
 * Points (积分) rules shared by the wallet, top-up and publish pages. Points are integers only, and every amount
 * here is computed with integer arithmetic (docs/conventions.md §3): no fractions are ever shown.
 */

/** Spec 13.3 充值金额: whole CNY, 10 to 5000; 1 CNY = 10 points. */
export const TOPUP_MIN_CNY = 10;
export const TOPUP_MAX_CNY = 5000;
export const POINTS_PER_CNY = 10;
/** Spec 13.3: quick tiers 10, 50, 100, 500, default 100. */
export const TOPUP_TIERS = [10, 50, 100, 500] as const;
export const TOPUP_DEFAULT_CNY = 100;

export const TOPUP_RANGE_MESSAGE = `充值金额须为 ${TOPUP_MIN_CNY} 到 ${TOPUP_MAX_CNY} 元之间的整数`;

/** E42: a whole number of CNY in range, else the range message. */
export function topupAmountError(v: number | null | undefined): string | null {
  if (v === null || v === undefined || !Number.isInteger(v) || v < TOPUP_MIN_CNY || v > TOPUP_MAX_CNY)
    return TOPUP_RANGE_MESSAGE;
  return null;
}

/** Spec 13.4 赏金: integer points, 10 to 10000. */
export const REWARD_MIN = 10;
export const REWARD_MAX = 10000;
/**
 * What publishing costs: the server sends it as `Wallet.bounty_fees` (from `config_params`, CI-C-004 (4)). The
 * numbers below are used only while a server without that field answers: `bounty.publish_fee` 1 point, never
 * refunded (conventions §3), and the compensation hold of a `mode=human` bounty, floor(reward × 20 / 100) (CI-022).
 */
export interface BountyFees {
  publish_fee: number;
  compensation_percent: number;
}
export const DEFAULT_BOUNTY_FEES: BountyFees = { publish_fee: 1, compensation_percent: 20 };

export type BountyMode = 'human' | 'ai';

export interface PublishCost {
  reward: number;
  fee: number;
  hold: number;
  /** What must be available: reward + fee + hold. */
  total: number;
}

/** FR-BT-1 / E1: what publishing needs from `available`. Integer arithmetic, floor. */
export function publishCost(
  reward: number,
  mode: BountyMode,
  fees: BountyFees = DEFAULT_BOUNTY_FEES,
): PublishCost {
  const fee = fees.publish_fee;
  const hold = mode === 'human' ? Math.floor((reward * fees.compensation_percent) / 100) : 0;
  return { reward, fee, hold, total: reward + fee + hold };
}

export const REWARD_RANGE_MESSAGE = `赏金须为 ${REWARD_MIN} 到 ${REWARD_MAX} 之间的整数积分`;

/** E45: an integer in range. The balance is checked separately (E1), since it may change meanwhile. */
export function rewardError(v: number | null | undefined): string | null {
  if (v === null || v === undefined || !Number.isInteger(v) || v < REWARD_MIN || v > REWARD_MAX)
    return REWARD_RANGE_MESSAGE;
  return null;
}

/**
 * Spec 13.4 接单信誉门槛: when left empty, the server uses the tier of the reward: below 100 → 0,
 * 100 to 999 → 20, 1000 and above → 40. Shown as the placeholder only; an empty field is not sent.
 */
export function defaultMinReputation(reward: number): number {
  if (reward >= 1000) return 40;
  if (reward >= 100) return 20;
  return 0;
}

/** Spec 13.4 截止时间: 24 hours to 30 days after publishing; default 72 hours. */
export const HOUR_MS = 60 * 60 * 1000;
export const DEADLINE_MIN_MS = 24 * HOUR_MS;
export const DEADLINE_MAX_MS = 30 * 24 * HOUR_MS;
export const DEADLINE_DEFAULT_MS = 72 * HOUR_MS;
export const DEADLINE_RANGE_MESSAGE = '截止时间须在发布后 24 小时到 30 天之间';

/** E46: the deadline as an instant, compared with `now`. */
export function deadlineError(deadline: Date | null, now: number): string | null {
  if (!deadline || Number.isNaN(deadline.getTime())) return '请选择截止时间';
  const d = deadline.getTime() - now;
  if (d < DEADLINE_MIN_MS || d > DEADLINE_MAX_MS) return DEADLINE_RANGE_MESSAGE;
  return null;
}

/**
 * The deadline input is filled in Beijing time, like every time on the pages (CI-C-004 (3), conventions §2), whatever
 * the browser's time zone. China has no daylight saving time, so Beijing time is always UTC+8 and a fixed offset is
 * exact; only UTC getters and Date.UTC are used, so the machine's time zone never enters.
 */
const BEIJING_OFFSET_MS = 8 * HOUR_MS;
const INPUT_PATTERN = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})$/;

/** A Date as the value of `<input type="datetime-local">` in Beijing time, to the minute. */
export function toBeijingInput(d: Date): string {
  const b = new Date(d.getTime() + BEIJING_OFFSET_MS);
  const p = (n: number) => String(n).padStart(2, '0');
  return `${b.getUTCFullYear()}-${p(b.getUTCMonth() + 1)}-${p(b.getUTCDate())}T${p(b.getUTCHours())}:${p(b.getUTCMinutes())}`;
}

/** The value of `<input type="datetime-local">`, read as Beijing time, as a Date; null when it is not a real time. */
export function fromBeijingInput(v: string | undefined): Date | null {
  const m = v ? INPUT_PATTERN.exec(v) : null;
  if (!m) return null;
  const n = (i: number) => Number(m[i]);
  const at = new Date(Date.UTC(n(1), n(2) - 1, n(3), n(4), n(5)) - BEIJING_OFFSET_MS);
  // Date.UTC rolls over (02-30 becomes 03-02, 24:00 the next day): refuse a value that does not come back unchanged.
  return toBeijingInput(at) === v ? at : null;
}

/** Spec 13.4 验收标准: 10 to 500 characters after trimming. */
export const CRITERIA_MIN = 10;
export const CRITERIA_MAX = 500;
