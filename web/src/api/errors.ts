import { isApiError, type ErrorCode } from './client';

/**
 * Turns a failed API call into what the page shows (conventions §4). The server `message` is Chinese and
 * user-presentable, so it is shown as is; the table below is only the fallback when the body is missing or not
 * the standard shape (proxy error page, network down). Pages branch on `code`, never on the text.
 */
export const FALLBACK_MESSAGE: Record<ErrorCode, string> = {
  VALIDATION_FAILED: '填写的内容不符合要求',
  IDEMPOTENCY_KEY_REQUIRED: '请求缺少幂等键，请刷新后重试',
  UNAUTHENTICATED: '登录已过期，请重新登录',
  LOGIN_REQUIRED: '完整功能请登录',
  INVALID_CREDENTIALS: '账号或密码错误',
  TWO_FACTOR_REQUIRED: '需要二次验证',
  FORBIDDEN: '没有权限',
  ACCOUNT_BANNED: '账号已被封禁',
  ACCOUNT_FROZEN: '账户积分正在核对，暂时不能使用积分，请联系客服',
  UNTRUSTED_DEVICE: '设备未被信任',
  REPUTATION_TOO_LOW: '信誉不足',
  CANNOT_TAKE_OWN_BOUNTY: '不能接自己发布的悬赏',
  AI_ONLY_BOUNTY: '该悬赏只能由 AI 执行',
  TAKER_EXCLUDED: '你不能再接这个悬赏',
  VOTE_REQUIRED_FOR_SUMMARY: '投票后才能查看 AI 摘要',
  SELF_APPROVAL_FORBIDDEN: '不能审批自己发起的操作',
  NOT_FOUND: '内容不存在',
  ILLEGAL_STATE_TRANSITION: '状态已变化，请刷新后重试',
  VERSION_CONFLICT: '内容已被修改，请刷新后重试',
  BOUNTY_ALREADY_TAKEN: '已被接走',
  TAKER_LIMIT_REACHED: '同时进行的接单已达上限',
  BOUNTY_DEADLINE_PASSED: '悬赏已过截止时间',
  ARBITRATION_ALREADY_REQUESTED: '已经申请过仲裁',
  CERTIFICATION_EXISTS: '你已有相同的认证申请或认证',
  DISSENT_WINDOW_CLOSED: '异议期已结束',
  CLAIM_FOLDED: '该说法已折叠',
  INSUFFICIENT_BALANCE: '积分不足',
  EMAIL_TAKEN: '该邮箱已注册',
  PHONE_TAKEN: '该手机号已注册',
  NICKNAME_TAKEN: '昵称已被使用，请换一个',
  APPEAL_NOT_ALLOWED: '当前不能申诉',
  REQUEST_IN_PROGRESS: '请求正在处理，请稍候',
  TARGET_STATE_CHANGED: '对象状态已变化，请刷新后重试',
  IDEMPOTENCY_KEY_REUSED: '重复的请求内容不一致，请刷新后重试',
  RATE_LIMITED: '请求过于频繁，请稍后再试',
  LOGIN_LOCKED: '登录失败次数过多，账号已锁定 15 分钟',
  BIND_RATE_LIMITED: '操作过于频繁，请稍后再试',
  DAILY_PUBLISH_LIMIT: '今日发布次数已达上限',
  INTERNAL: '服务器出错了，请稍后再试',
  AI_UNAVAILABLE: 'AI 暂时不可用',
  SERVICE_UNAVAILABLE: '服务暂时不可用，请稍后再试',
};

export const NETWORK_MESSAGE = '网络连接失败，请检查网络后重试';

/** Error codes that belong to one register form field (E37, E38). */
const FIELD_OF_CODE: Partial<Record<ErrorCode, string>> = {
  EMAIL_TAKEN: 'email',
  PHONE_TAKEN: 'phone',
  NICKNAME_TAKEN: 'nickname',
};

export interface FieldError {
  field: string;
  message: string;
}

export interface UiError {
  code: ErrorCode | 'NETWORK' | 'UNKNOWN';
  message: string;
  status?: number;
  requestId?: string;
  /** Seconds from `Retry-After` (429, and the 503 of `getAiSummary` while the summary is being made). */
  retryAfter?: number;
  /** Field-level errors: `VALIDATION_FAILED` `details.fields`, or a field-bound code such as `EMAIL_TAKEN`. */
  fields: FieldError[];
}

function fieldsOf(code: ErrorCode, message: string, details: unknown): FieldError[] {
  const own = FIELD_OF_CODE[code];
  if (own) return [{ field: own, message }];
  if (code !== 'VALIDATION_FAILED' || typeof details !== 'object' || details === null) return [];
  const list = (details as { fields?: unknown }).fields;
  if (!Array.isArray(list)) return [];
  return list.flatMap((f: unknown) => {
    if (typeof f !== 'object' || f === null) return [];
    const { field, message: m } = f as { field?: unknown; message?: unknown };
    return typeof field === 'string' && typeof m === 'string' ? [{ field, message: m }] : [];
  });
}

/** `error` and `response` as openapi-fetch returns them. */
export function toUiError(error: unknown, response?: Response): UiError {
  const status = response?.status;
  // Present means "retry later": `Retry-After: 0` is kept as 0; a missing or unreadable header is undefined.
  const raw = response?.headers.get('Retry-After')?.trim();
  const ra = raw ? Number(raw) : NaN;
  const retryAfter = Number.isFinite(ra) && ra >= 0 ? Math.ceil(ra) : undefined;
  if (isApiError(error)) {
    const known = error.code in FALLBACK_MESSAGE;
    const message = error.message || (known ? FALLBACK_MESSAGE[error.code] : FALLBACK_MESSAGE.INTERNAL);
    return {
      code: known ? error.code : 'UNKNOWN',
      message,
      status,
      requestId: error.request_id,
      retryAfter,
      fields: known ? fieldsOf(error.code, message, error.details) : [],
    };
  }
  if (!response) return { code: 'NETWORK', message: NETWORK_MESSAGE, fields: [] };
  const byStatus: ErrorCode =
    status === 429 ? 'RATE_LIMITED' : status === 503 ? 'SERVICE_UNAVAILABLE' : 'INTERNAL';
  return { code: 'UNKNOWN', message: FALLBACK_MESSAGE[byStatus], status, retryAfter, fields: [] };
}

/** A thrown value (fetch rejected) is a network error. */
export function networkError(): UiError {
  return { code: 'NETWORK', message: NETWORK_MESSAGE, fields: [] };
}

/** One line for a toast or an Alert: the message, plus the wait time on 429. */
export function errorText(e: UiError): string {
  if (!e.retryAfter || e.status !== 429) return e.message;
  const wait = e.retryAfter >= 60 ? `${Math.ceil(e.retryAfter / 60)} 分钟` : `${e.retryAfter} 秒`;
  return `${e.message}（请 ${wait}后再试）`;
}
