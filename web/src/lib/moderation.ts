import type { components } from '../api/schema';
import { charLength } from './claimRules';

type ReportRequest = components['schemas']['ReportRequest'];
type TicketView = components['schemas']['TicketView'];

export type ReportTargetType = ReportRequest['target_type'];
export type ReportCategory = ReportRequest['category'];
export type TicketKind = TicketView['kind'];
export type TicketStage = TicketView['stage'];
export type TicketStatus = TicketView['status'];

/** What is reported (`ReportRequest.target_type`); the claim page calls a comment 「观点」. */
export const TARGET_LABEL: Record<ReportTargetType, string> = {
  claim: '说法',
  evidence: '证据',
  comment: '观点',
  bounty: '悬赏',
  user: '用户',
};

export function isReportTarget(v: string | null): v is ReportTargetType {
  return v !== null && Object.prototype.hasOwnProperty.call(TARGET_LABEL, v);
}

/**
 * 「违反了什么规章」 (`ReportRequest.category`), in the order and wording of `docs/prototype/Report.dc.html`;
 * 恶意举报 is the contract's seventh value, which the prototype does not draw (CI-C-021 (1)).
 */
export const CATEGORIES: readonly { value: ReportCategory; label: string }[] = [
  { value: 'fake_evidence', label: '虚假或伪造证据' },
  { value: 'violence_incitement', label: '暴力或煽动' },
  { value: 'privacy_leak', label: '泄露隐私或人肉搜索' },
  { value: 'ad_spam', label: '广告或灰产' },
  { value: 'vote_manipulation', label: '刷分或刷票' },
  { value: 'malicious_report', label: '恶意举报' },
  { value: 'other', label: '其他' },
];

export const KIND_LABEL: Record<TicketKind, string> = {
  report: '举报',
  appeal: '申诉',
  inquiry: '咨询',
  certification: '认证',
  arbitration_request: '仲裁申请',
};

export const STATUS_LABEL: Record<TicketStatus, { text: string; color: string }> = {
  pending: { text: '待处理', color: 'default' },
  processing: { text: '处理中', color: 'processing' },
  done: { text: '已处理', color: 'success' },
};

/** FR-MD-3: 已提交 → AI 初筛 → 人工审核 → 处理结果 → 结案, one step per `TicketView.stage`. */
export const STAGES: readonly { value: TicketStage; label: string }[] = [
  { value: 'submitted', label: '已提交' },
  { value: 'ai_screening', label: 'AI 初筛' },
  { value: 'human_review', label: '人工审核' },
  { value: 'resolved', label: '处理结果' },
  { value: 'closed', label: '结案' },
];

export function stageIndex(stage: TicketStage): number {
  return Math.max(
    0,
    STAGES.findIndex((s) => s.value === stage),
  );
}

/** `ReportRequest.detail`: optional, at most 1000 characters. */
export const REPORT_DETAIL_MAX = 1000;
/** `AppealRequest.reason`: 10 to 1000 characters. */
export const APPEAL_REASON_MIN = 10;
export const APPEAL_REASON_MAX = 1000;
/** `ContactRequest.subject`: 2 to 100; `body`: 10 to 1000. */
export const CONTACT_SUBJECT_MIN = 2;
export const CONTACT_SUBJECT_MAX = 100;
export const CONTACT_BODY_MIN = 10;
export const CONTACT_BODY_MAX = 1000;

/** A length check on the trimmed text; null when it fits. */
export function lengthError(raw: string | undefined, min: number, max: number, what: string): string | null {
  const n = charLength((raw ?? '').trim());
  if (n === 0) return `请填写${what}`;
  if (n < min) return `${what}至少 ${min} 个字`;
  if (n > max) return `${what}最长 ${max} 个字`;
  return null;
}

export const MSG_CATEGORY_REQUIRED = '请选择违反了什么规章';

/** The query key of `listMyTickets`, read again after a report, an appeal or a message to the moderators. */
export const MY_TICKETS_KEY = ['tickets', 'mine'] as const;

/** What the entry that opens the report page passes in the router state: the reported text, for the box. */
export interface ReportState {
  text?: string;
}

/** The report page for one target (FR-MD-1). */
export function reportHref(type: ReportTargetType, id: string): string {
  return `/reports/new?${new URLSearchParams({ type, id }).toString()}`;
}
