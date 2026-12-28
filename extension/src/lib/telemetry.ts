import type { Api } from '../api/http';
import type { ExtSession } from '../auth/session';
import { APP_VERSION } from '../shared/config';
import type { KeyValueStore } from './storage';

/**
 * Plugin telemetry (spec chapter 12, events/schemas/telemetry.v1.json, `client: 'plugin'`) through
 * `POST /api/v1/events`. Fire and forget: a failure never reaches the user.
 *
 * `anon_id` (FR-AC-8) is a random UUID v4 in extension storage and is sent only while the user is a guest; a
 * signed-in event carries the token and no `anon_id`, so the two are never linked (12.4). Props never contain the
 * URL, the title or the snippet: only `domain_hash` and ids.
 */
export const ANON_ID_KEY = 'yt.anon_id';

export type LoginTrigger =
  | 'bind_confirm'
  | 'create_claim'
  | 'vote'
  | 'evidence'
  | 'ai_judge'
  | 'profile'
  | 'other';

export type PluginEvent =
  | { name: 'panel_opened'; props: { domain_hash: string } }
  | {
      name: 'lookup_result';
      props: { result_type: string; candidate_count: number; claim_id?: string; latency_ms: number };
    }
  | {
      name: 'lookup_bind_confirmed';
      props: { claim_id: string; candidate_rank: number; via: 'manual' | 'ai' };
    }
  | {
      name: 'ai_judge_requested';
      props: { candidate_count: number; result: 'ok' | 'timeout' | 'unavailable' };
    }
  | { name: 'login_prompted'; props: { trigger: LoginTrigger } };

function uuidV4(): string {
  return crypto.randomUUID();
}

/** Single-flight per store: the header and the first guest event ask at the same time on first open (review 3). */
const anonIds = new WeakMap<KeyValueStore, Promise<string>>();

export function getAnonId(store: KeyValueStore): Promise<string> {
  let p = anonIds.get(store);
  if (!p) {
    p = (async () => {
      const v = await store.get(ANON_ID_KEY);
      if (v && /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/.test(v)) {
        known.set(store, v);
        return v;
      }
      const id = uuidV4();
      await store.set(ANON_ID_KEY, id);
      known.set(store, id);
      return id;
    })();
    anonIds.set(store, p);
    p.catch(() => anonIds.delete(store));
  }
  return p;
}

/** 「清除查询记录」 (FR-PL-4, 12.4): the stored anon_id is removed; the next guest event gets a new one. */
export async function resetAnonId(store: KeyValueStore): Promise<void> {
  anonIds.delete(store);
  known.delete(store);
  await store.remove(ANON_ID_KEY);
}

/** The anon_id this panel uses, once read or created. */
const known = new WeakMap<KeyValueStore, string>();
const watchers = new WeakMap<KeyValueStore, Set<() => void>>();

/**
 * Calls `fn` when another panel (another window) cleared or replaced the anon_id this panel uses, so this panel stops
 * sending the old one and starts a new session (review 2). This panel's own changes do not call it.
 */
export function onAnonIdReplaced(store: KeyValueStore, fn: () => void): () => void {
  let set = watchers.get(store);
  if (!set) {
    const fns = new Set<() => void>();
    set = fns;
    watchers.set(store, fns);
    store.onChange?.((key) => {
      if (key !== ANON_ID_KEY) return;
      void store.get(ANON_ID_KEY).then((v) => {
        const k = known.get(store);
        if (k === undefined || v === k) return;
        anonIds.delete(store);
        known.delete(store);
        fns.forEach((f) => f());
      });
    });
  }
  set.add(fn);
  return () => set.delete(fn);
}

export interface Telemetry {
  track(e: PluginEvent): void;
  /** Starts a new session_id, so events after 「清除查询记录」 are not linked to the ones before (12.4). */
  reset(): void;
}

export function makeTelemetry(deps: {
  session: ExtSession;
  /** Client with the session's token. */
  api: Api;
  /** Client without a token: guest events must never carry a token next to an `anon_id`. */
  tokenless: Api;
  store: KeyValueStore;
}): Telemetry {
  // One panel = one session, but never across a guest/user change: a shared session_id would link the anon_id to
  // the account (12.4, review 2).
  let current: { guest: boolean; id: string } | null = null;
  // another window's 「清除查询记录」: new anon_id, so a new session too
  onAnonIdReplaced(deps.store, () => {
    current = null;
  });
  const sessionIdFor = (guest: boolean) => {
    if (!current || current.guest !== guest) current = { guest, id: uuidV4() };
    return current.id;
  };
  return {
    reset() {
      current = null;
    },
    track(e) {
      void (async () => {
        // Who the user is is known only after the stored refresh token was tried; `loading` is not a guest.
        await deps.session.init();
        const guest = deps.session.getState().status !== 'user';
        const sessionId = sessionIdFor(guest);
        const anon = guest ? await getAnonId(deps.store) : null;
        const body = {
          events: [
            {
              event_id: uuidV4(),
              event_name: e.name,
              event_time: new Date().toISOString(),
              session_id: sessionId,
              client: 'plugin' as const,
              app_version: APP_VERSION,
              ...(anon ? { anon_id: anon } : {}),
              // `props: {type: object}` generates `Record<string, never>` (CI-C-001 (2)); the per-event shape is
              // checked by telemetry.v1.json on the server and by `PluginEvent` here.
              props: e.props as unknown as Record<string, never>,
            },
          ],
        };
        const r = await (guest ? deps.tokenless : deps.api).POST('/api/v1/events', { body });
        // A token the server refuses even after the session's refresh: the batch is sent once more without it
        // (CI-D-013 (7)). Same body: `event_id` and `event_time` stay (the server dedupes by them) and no
        // `anon_id` is added to an event that was signed in (12.4).
        if (!guest && r.error?.status === 401) await deps.tokenless.POST('/api/v1/events', { body });
      })().catch(() => undefined);
    },
  };
}
