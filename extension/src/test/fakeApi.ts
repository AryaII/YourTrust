import { vi } from 'vitest';
import { makeApi } from '../api/http';
import type { ClaimSummary, Evidence, LookupResponse, TokenPair } from '../api/types';
import { ExtSession, REFRESH_TOKEN_KEY } from '../auth/session';
import type { PageInfo } from '../content/readPage';
import { memoryStore, type KeyValueStore } from '../lib/storage';
import { ANON_ID_KEY, makeTelemetry } from '../lib/telemetry';
import { PrivacySettingsStore } from '../settings/privacy';
import type { PanelDeps, ReadGuard, TabPage } from '../sidepanel/deps';

/** The API is mocked at the fetch boundary: every request the panel sends is recorded here. */
export const BASE = 'http://yt.test';

/**
 * The guest id every panel starts with. The header shows 「访客」 + its first 6 characters; a random one made
 * whole-panel assertions flaky (「'4321' nowhere in the panel」 failed whenever the random id contained it).
 * The shown part, 「fedcba」, has no digit, so it can never match a number in a test.
 */
export const TEST_ANON_ID = 'fedcba00-0000-4000-8000-000000000000';

export interface Call {
  method: string;
  path: string;
  query: string;
  auth: string | null;
  idempotencyKey: string | null;
  body: unknown;
}

export type Handler = (call: Call) => Response | Promise<Response>;

export function json(status: number, body: unknown, headers: Record<string, string> = {}): Response {
  return new Response(body === undefined ? null : JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json', ...headers },
  });
}

export function err(
  status: number,
  code: string,
  message = '',
  headers: Record<string, string> = {},
): Response {
  return json(status, { code, message, request_id: 'r1' }, headers);
}

export function mockFetch(routes: Record<string, Handler>) {
  const calls: Call[] = [];
  const fetchFn = vi.fn(async (req: Request) => {
    const u = new URL(req.url);
    const text = await req.text();
    const call: Call = {
      method: req.method,
      path: u.pathname,
      query: u.search,
      auth: req.headers.get('Authorization'),
      idempotencyKey: req.headers.get('Idempotency-Key'),
      body: text ? JSON.parse(text) : undefined,
    };
    calls.push(call);
    const key = `${req.method} ${u.pathname}`;
    const h =
      routes[key] ??
      (/^POST \/api\/v1\/events$/.test(key) ? () => json(202, { accepted: 1 }) : undefined) ??
      Object.entries(routes).find(([k]) =>
        new RegExp(`^${k.replace(/\{[^}]+\}/g, '[^/]+')}$`).test(key),
      )?.[1];
    if (!h) return err(404, 'NOT_FOUND', `no route ${key}`);
    return h(call);
  });
  return { fetchFn, calls };
}

export const USER = {
  id: '01HZZZZZZZZZZZZZZZZZZZZZZ1',
  nickname: '小明',
  email_masked: null,
  phone_masked: null,
  kind: 'human',
  is_reviewer: false,
  is_arbitrator: false,
  reputation: [],
  certifications: [],
} as unknown as TokenPair['user'];

export function tokenPair(n = 1): TokenPair {
  return { access_token: `at${n}`, refresh_token: `rt${n}`, expires_in: 900, user: USER };
}

let seq = 0;
export function claim(over: Partial<ClaimSummary> = {}): ClaimSummary {
  seq += 1;
  return {
    id: `01HCLAIM${String(seq).padStart(18, '0')}`,
    title: `说法 ${seq}`,
    domain: 'health',
    status: 'normal',
    verdict_state: 'no_verdict',
    verdict: null,
    vote_count: 987654,
    evidence_count: 3,
    comment_count: 2,
    created_at: '2026-12-20T00:00:00Z',
    ...over,
  };
}

export function evidence(claimId: string, n: number, over: Partial<Evidence> = {}): Evidence {
  return {
    id: `01HEVID${claimId.slice(-6)}${String(n).padStart(13, '0')}`,
    claim_id: claimId,
    author: { id: USER.id, nickname: `作者${n}` },
    stance: n % 2 ? 'support' : 'refute',
    body: `证据正文 ${n}`,
    source_url: `https://src.example/${n}`,
    materials: [],
    status: 'active',
    tips_total: 4321,
    created_at: '2026-12-20T00:00:00Z',
    ...over,
  };
}

export function evidencePage(items: Evidence[]) {
  return { items, page: 1, page_size: 3, total: items.length, has_more: false };
}

export function lookup(over: Partial<LookupResponse>): LookupResponse {
  return { result_type: 'none', exact: [], candidates: [], can_create: true, url_hash: null, ...over };
}

export const PAGE: PageInfo = {
  url: 'https://www.example.com/news/1?utm_source=x',
  title: '  某新闻标题  ',
  snippet: '正文片段',
};

export function setup(opts: {
  routes: Record<string, Handler>;
  page?: PageInfo;
  read?: (skip?: ReadGuard) => Promise<TabPage>;
  signedIn?: boolean;
  cache?: ReturnType<typeof memoryStore>;
  /** Extension-local storage; pass one `sharedStore()` to several setups to act as several windows. */
  local?: KeyValueStore;
}) {
  const routes: Record<string, Handler> = {
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
    ...opts.routes,
  };
  const m = mockFetch(routes);
  const local =
    opts.local ??
    memoryStore({ [ANON_ID_KEY]: TEST_ANON_ID, ...(opts.signedIn ? { [REFRESH_TOKEN_KEY]: 'rt1' } : {}) });
  const session = new ExtSession({ store: local, baseUrl: BASE, fetchFn: m.fetchFn, locks: null });
  const api = makeApi(BASE, session.fetch);
  const telemetry = makeTelemetry({ session, api, tokenless: makeApi(BASE, m.fetchFn), store: local });
  // The fake reader ignores the skip guard, so the panel's own check after reading is tested too (E11).
  const read = vi.fn<(skip?: ReadGuard) => Promise<TabPage>>(
    opts.read ?? (async () => ({ page: opts.page ?? PAGE, tabId: 7 })),
  );
  const settings = new PrivacySettingsStore({ store: local, session, api });
  const deps: PanelDeps = {
    read,
    session,
    api,
    telemetry,
    local,
    cache: opts.cache ?? memoryStore(),
    settings,
  };
  return { ...m, deps, local, read, settings };
}

/**
 * Like `chrome.storage.local` seen from several windows: one set of values, and every change is reported to every
 * listener (Chrome reports a change to the page that made it too).
 */
export function sharedStore(init: Record<string, string> = {}): { window: () => KeyValueStore } {
  const m = memoryStore(init);
  const listeners = new Set<(key: string) => void>();
  const tell = (k: string) => listeners.forEach((l) => l(k));
  // One object per window: per-store caches of a panel (anon_id) must not be shared, as in separate extension pages.
  const view = (): KeyValueStore => ({
    get: m.get,
    keys: m.keys,
    set: async (k, v) => {
      await m.set(k, v);
      tell(k);
    },
    remove: async (k) => {
      await m.remove(k);
      tell(k);
    },
    onChange(fn) {
      listeners.add(fn);
      return () => listeners.delete(fn);
    },
  });
  return { window: view };
}

export const events = (calls: Call[], name?: string) =>
  calls
    .filter((c) => c.path === '/api/v1/events')
    .flatMap((c) => (c.body as { events: { event_name: string; props: unknown; anon_id?: string }[] }).events)
    .filter((e) => !name || e.event_name === name);

export const lookups = (calls: Call[]) => calls.filter((c) => c.path === '/api/v1/claims/lookup');
