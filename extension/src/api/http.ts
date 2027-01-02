import type { ApiErrorBody, ErrorCode, paths } from './types';

/**
 * A thin typed client over `fetch`, typed by the generated `paths` of api/openapi.yaml.
 *
 * The website uses `openapi-fetch` for this; the extension's lock file does not have it (no `npm install` in the
 * sandbox), so this helper does the same job with the same generated types: path, path parameters, query, body and
 * the 200 body are all checked against the contract. Swap it for `openapi-fetch` when the owner adds the package
 * (CI-C-006).
 */
export type FetchFn = (req: Request) => Promise<Response>;
type Method = 'get' | 'post' | 'put' | 'delete';

type Op<P extends keyof paths, M extends Method> = NonNullable<paths[P][M]>;
type Json<T> = T extends { content: { 'application/json': infer R } } ? R : never;
type Ok<O> = O extends { responses: { 200: infer R } }
  ? Json<R>
  : O extends { responses: { 201: infer R } }
    ? Json<R>
    : undefined;
type Body<O> = O extends { requestBody?: infer B } ? Json<NonNullable<B>> : never;
type Params<O, K extends 'path' | 'query'> = O extends { parameters: { [k in K]?: infer X } } ? X : never;

/** Paths of the contract that have method M. */
export type PathWith<M extends Method> = {
  [P in keyof paths]: paths[P][M] extends undefined | never ? never : P;
}[keyof paths];

export interface CallOptions<O> {
  path?: Params<O, 'path'>;
  query?: Params<O, 'query'>;
  body?: Body<O>;
  headers?: Record<string, string>;
}

export interface UiError {
  code: ErrorCode | 'NETWORK' | 'UNKNOWN';
  message: string;
  status?: number;
  /** Seconds from `Retry-After` (429, and the 503 of `getAiSummary` while the summary is being made). */
  retryAfter?: number;
}

export type Result<T> = { data: T; error?: undefined } | { data?: undefined; error: UiError };

/**
 * Fallback texts by code (conventions §4), used only when the body is missing or not the standard error shape. The
 * server `message` is Chinese and user-presentable and is shown as is. `Record<ErrorCode, …>` keeps this list
 * complete when the contract adds a code (same table as web/src/api/errors.ts).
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

export function isApiError(x: unknown): x is ApiErrorBody {
  return (
    typeof x === 'object' &&
    x !== null &&
    typeof (x as ApiErrorBody).code === 'string' &&
    typeof (x as ApiErrorBody).message === 'string'
  );
}

export function toUiError(body: unknown, res?: Response): UiError {
  const status = res?.status;
  // Present means "retry later": `Retry-After: 0` is kept as 0; a missing or unreadable header is undefined (the
  // same rule as web/src/api/errors.ts).
  const raw = res?.headers.get('Retry-After')?.trim();
  const ra = raw ? Number(raw) : NaN;
  const retryAfter = Number.isFinite(ra) && ra >= 0 ? Math.ceil(ra) : undefined;
  if (isApiError(body)) {
    const known = body.code in FALLBACK_MESSAGE;
    return {
      code: known ? body.code : 'UNKNOWN',
      message: body.message || (known ? FALLBACK_MESSAGE[body.code] : FALLBACK_MESSAGE.INTERNAL),
      status,
      retryAfter,
    };
  }
  if (!res) return { code: 'NETWORK', message: NETWORK_MESSAGE };
  const byStatus: ErrorCode =
    status === 429 ? 'RATE_LIMITED' : status === 503 ? 'SERVICE_UNAVAILABLE' : 'INTERNAL';
  return { code: 'UNKNOWN', message: FALLBACK_MESSAGE[byStatus], status, retryAfter };
}

/** One line for an Alert or a toast: the message, plus the wait time on 429. */
export function errorText(e: UiError): string {
  if (!e.retryAfter || e.status !== 429) return e.message;
  const wait = e.retryAfter >= 60 ? `${Math.ceil(e.retryAfter / 60)} 分钟` : `${e.retryAfter} 秒`;
  return `${e.message}（请 ${wait}后再试）`;
}

/** Fills `{name}` in a contract path. */
function fillPath(path: string, params: Record<string, unknown> | undefined): string {
  return path.replace(/\{(\w+)\}/g, (_, k: string) => encodeURIComponent(String(params?.[k] ?? '')));
}

export function makeApi(baseUrl: string, fetchFn: FetchFn = (r) => globalThis.fetch(r)) {
  async function call<M extends Method, P extends PathWith<M>>(
    method: M,
    path: P,
    opts: CallOptions<Op<P, M>> = {},
  ): Promise<Result<Ok<Op<P, M>>>> {
    const qs = new URLSearchParams();
    for (const [k, v] of Object.entries((opts.query ?? {}) as Record<string, unknown>)) {
      if (v !== undefined && v !== null) qs.set(k, String(v));
    }
    const q = qs.toString();
    const url = `${baseUrl}${fillPath(path, opts.path as Record<string, unknown> | undefined)}${q ? `?${q}` : ''}`;
    const hasBody = opts.body !== undefined;
    const req = new Request(url, {
      method: method.toUpperCase(),
      headers: {
        Accept: 'application/json',
        ...(hasBody ? { 'Content-Type': 'application/json' } : {}),
        ...opts.headers,
      },
      body: hasBody ? JSON.stringify(opts.body) : undefined,
    });
    let res: Response;
    try {
      res = await fetchFn(req);
    } catch {
      return { error: toUiError(undefined) };
    }
    let json: unknown;
    try {
      json = res.status === 204 ? undefined : await res.json();
    } catch {
      json = undefined;
    }
    if (res.ok) return { data: json as Ok<Op<P, M>> };
    return { error: toUiError(json, res) };
  }

  return {
    GET: <P extends PathWith<'get'>>(path: P, opts?: CallOptions<Op<P, 'get'>>) => call('get', path, opts),
    POST: <P extends PathWith<'post'>>(path: P, opts?: CallOptions<Op<P, 'post'>>) =>
      call('post', path, opts),
    PUT: <P extends PathWith<'put'>>(path: P, opts?: CallOptions<Op<P, 'put'>>) => call('put', path, opts),
    DELETE: <P extends PathWith<'delete'>>(path: P, opts?: CallOptions<Op<P, 'delete'>>) =>
      call('delete', path, opts),
  };
}

export type Api = ReturnType<typeof makeApi>;
