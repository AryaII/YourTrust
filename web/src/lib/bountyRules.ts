import type { components } from '../api/schema';
import { charLength } from './claimRules';

type BountyDetail = components['schemas']['BountyDetail'];
type Submission = components['schemas']['Submission'];
type HoldState = BountyDetail['hold_state'];
type TimelineItem = components['schemas']['BountyTimelineItem'];

/** Spec 13.4 提交证据: 1 to 10 items per submission, an optional note of at most 1000 characters. */
export const SUBMIT_MAX_ITEMS = 10;
export const SUBMIT_NOTE_MAX = 1000;
/** FR-BT-5: at most 3 submissions (the precheck sends one back at most twice). */
export const MAX_SUBMISSIONS = 3;
/** FR-BT-6, spec 13.4 不通过原因: 10 to 500 characters. */
export const REJECT_REASON_MIN = 10;
export const REJECT_REASON_MAX = 500;

/** The reject reason after trimming, counted in characters (code points), as the server counts it. */
export function rejectReasonLength(raw: string | undefined): number {
  return charLength((raw ?? '').trim());
}

export function rejectReasonError(raw: string | undefined): string | null {
  const n = rejectReasonLength(raw);
  if (n < REJECT_REASON_MIN) return `不通过原因至少 ${REJECT_REASON_MIN} 个字`;
  if (n > REJECT_REASON_MAX) return `不通过原因最长 ${REJECT_REASON_MAX} 个字`;
  return null;
}

/** Spec 13.4 交互与限制: 「还可提交 n 次」. */
export function submissionsLeft(d: Pick<BountyDetail, 'submission_count' | 'submissions'>): number {
  const used = d.submission_count ?? d.submissions.length;
  return Math.max(0, MAX_SUBMISSIONS - used);
}

/** The newest submission that the precheck sent back, when it is the newest submission at all. */
export function lastFailedSubmission(subs: readonly Submission[]): Submission | null {
  const last = [...subs].sort((a, b) => b.seq - a.seq)[0];
  return last?.precheck_status === 'fail' ? last : null;
}

/**
 * A server field path (`details.fields[].field`, JSON paths such as `evidence[2].source_url`) as an Ant Design
 * name path (`['evidence', 2, 'source_url']`); null when it is not of that shape.
 */
export function fieldPath(field: string): (string | number)[] | null {
  if (!/^[a-z_]+(\[\d+\])?(\.[a-z_]+)?$/.test(field)) return null;
  const out: (string | number)[] = [];
  for (const part of field.split('.')) {
    const m = /^([a-z_]+)(?:\[(\d+)\])?$/.exec(part)!;
    out.push(m[1]!);
    if (m[2] !== undefined) out.push(Number(m[2]));
  }
  return out;
}

/** E50: the 403 `REPUTATION_TOO_LOW` carries `details {required, current, missing}`. */
export function reputationShortfall(details: unknown): string | null {
  const d = details as { required?: unknown; current?: unknown; missing?: unknown } | undefined;
  if (typeof d?.missing !== 'number' || typeof d.required !== 'number') return null;
  const current = typeof d.current === 'number' ? `，当前 ${d.current} 分` : '';
  return `信誉不足：还差 ${d.missing} 分（门槛 ${d.required} 分${current}）`;
}

export const HOLD_STATE_LABEL: Record<HoldState, string> = {
  none: '无补偿金',
  held: '冻结中',
  released: '已退回',
  consumed: '已赔付给接单人',
};

export const PRECHECK_LABEL: Record<Submission['precheck_status'], string> = {
  pending: 'AI 初审中',
  pass: '初审通过',
  fail: '初审退回',
  skipped: 'AI 初审未完成',
};

/** `bounty_status_changed.reason` codes (docs/state-machines.md §1) in words; an unknown code is shown as is. */
export const TIMELINE_REASON_LABEL: Record<string, string> = {
  published: '发布',
  taken: '接单',
  no_taker: '到截止无人接单，退款',
  deadline_missed: '到截止未提交证据，退款',
  cancelled: '发起人取消',
  submitted: '提交证据',
  precheck_failed: 'AI 初审退回',
  reopened: '三次初审未通过，重新开放',
  precheck_passed: 'AI 初审通过',
  precheck_skipped: 'AI 初审未完成，转人工验收',
  accepted: '验收通过',
  auto_accepted: '48 小时未验收，视为通过',
  rejected: '验收不通过',
  result_accepted: '接单人接受结果，退款',
  auto_result_accepted: '48 小时未回应，视为接受结果',
  arbitration_requested: '申请仲裁',
  arbitrated: '仲裁结案',
  mediated: '调解结案',
  forced: '后台强制结束',
};

export function timelineReason(item: Pick<TimelineItem, 'reason'>): string {
  return Object.prototype.hasOwnProperty.call(TIMELINE_REASON_LABEL, item.reason)
    ? TIMELINE_REASON_LABEL[item.reason]!
    : item.reason;
}
