/**
 * The fetch mock of the screenshot script: answers the pages' API calls from fixed data, in the browser, through
 * Playwright's `page.route`. Kept free of Playwright imports so it can be unit-tested with Vitest.
 *
 * Routes are keyed `"METHOD /path"`; a `{name}` segment matches any one path segment
 * (`"GET /api/v1/claims/{id}/evidences"`). An exact key wins over a pattern.
 */
import { USER } from '../src/test/users';

export interface Reply {
  status?: number;
  body?: unknown;
  headers?: Record<string, string>;
}

export interface MockRequest {
  method: string;
  path: string;
  query: URLSearchParams;
  body: unknown;
}

export type Route = Reply | ((req: MockRequest) => Reply);
export type Routes = Record<string, Route>;

/** Answers the telemetry batch of every page, so no case has to list it. */
export const DEFAULT_ROUTES: Routes = {
  'POST /api/v1/events': { status: 202, body: { accepted: 1 } },
  // The header's red dot (FR-AC-5) reads getMe on every signed-in page: nothing unread by default.
  'GET /api/v1/me': { body: { ...USER, unread_notifications: 0 } },
  'GET /api/v1/notifications': { body: { items: [], page: 1, page_size: 20, total: 0, has_more: false } },
};

function patternOf(key: string): RegExp {
  const esc = key.replace(/[.*+?^$()|[\]\\]/g, '\\$&');
  return new RegExp(`^${esc.replace(/\{[^}]+\}/g, '[^/]+')}$`);
}

/** The route for a request, or undefined. Exact keys first, then the patterns in the order they were listed. */
export function findRoute(routes: Routes, method: string, path: string): Route | undefined {
  const key = `${method.toUpperCase()} ${path}`;
  if (Object.prototype.hasOwnProperty.call(routes, key)) return routes[key];
  return Object.entries(routes).find(([k]) => k.includes('{') && patternOf(k).test(key))?.[1];
}

/** The answer to one request: the route's reply, or 404 `NOT_FOUND` (the caller reports it as a missing fixture). */
export function answer(routes: Routes, req: MockRequest): { reply: Required<Reply>; matched: boolean } {
  const r = findRoute(routes, req.method, req.path);
  if (!r) {
    return {
      matched: false,
      reply: {
        status: 404,
        body: { code: 'NOT_FOUND', message: '内容不存在', request_id: 'req-screens' },
        headers: {},
      },
    };
  }
  const rep = typeof r === 'function' ? r(req) : r;
  return { matched: true, reply: { status: rep.status ?? 200, body: rep.body, headers: rep.headers ?? {} } };
}

/** Whether a request goes to the API (website: same origin; side panel: the gateway origin). */
export function isApiPath(path: string): boolean {
  return /^\/(admin\/)?api\//.test(path);
}
