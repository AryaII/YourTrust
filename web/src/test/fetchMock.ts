import { vi } from 'vitest';

/**
 * Mocks the API at the fetch boundary. Handlers are keyed `"METHOD /path"`; an unmatched call answers 404 and
 * is still recorded, so a test can assert that a request was NOT sent.
 */
export interface Call {
  method: string;
  path: string;
  auth: string | null;
  /** Query string parameters of the request. */
  query: URLSearchParams;
  headers: Headers;
  body: unknown;
}

export type Handler = (call: Call) => Response | Promise<Response>;

export function json(status: number, body: unknown, headers: Record<string, string> = {}): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json', ...headers },
  });
}

export function apiError(
  status: number,
  code: string,
  message: string,
  extra: Record<string, unknown> = {},
  headers: Record<string, string> = {},
) {
  return json(status, { code, message, request_id: 'req-test', ...extra }, headers);
}

export function mockFetch(handlers: Record<string, Handler | Handler[]>) {
  const calls: Call[] = [];
  const queues = new Map<string, Handler[]>();
  for (const [k, v] of Object.entries(handlers)) queues.set(k, Array.isArray(v) ? [...v] : [v]);
  const fn = vi.fn(async (req: Request) => {
    const url = new URL(req.url);
    const text = req.method === 'GET' ? '' : await req.text();
    const call: Call = {
      method: req.method,
      path: url.pathname,
      auth: req.headers.get('Authorization'),
      query: url.searchParams,
      headers: req.headers,
      // JSON bodies are parsed; anything else (a file PUT to the object store) is kept as text.
      body: !text ? undefined : req.headers.get('Content-Type')?.includes('json') ? JSON.parse(text) : text,
    };
    calls.push(call);
    const q = queues.get(`${req.method} ${url.pathname}`);
    if (!q || q.length === 0) return apiError(404, 'NOT_FOUND', '内容不存在');
    // The last handler of a list repeats; earlier ones are used once each.
    const h = q.length > 1 ? q.shift()! : q[0]!;
    return h(call);
  });
  vi.stubGlobal('fetch', fn);
  return {
    calls,
    to: (method: string, path: string) => calls.filter((c) => c.method === method && c.path === path),
  };
}

export const USER = {
  id: '01HZ8K3M5Q7R9T1V3X5Z7B9D2F',
  nickname: '小明',
  email_masked: 'x***@example.com',
  phone_masked: null,
  kind: 'human' as const,
  is_reviewer: false,
  is_arbitrator: false,
  reputation: [],
  certifications: [],
  created_at: '2026-12-17T09:30:00Z',
};

export function tokenPair(n: number, user = USER) {
  return {
    access_token: `access-${n}`, // gitleaks:allow
    refresh_token: `refresh-${n}`, // gitleaks:allow
    expires_in: 900,
    user,
  };
}
