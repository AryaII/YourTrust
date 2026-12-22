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

export type LoginTrigger = 'bind_confirm' | 'create_claim' | 'other';

export type PluginEvent =
  | { name: 'panel_opened'; props: { domain_hash: string } }
  | {
      name: 'lookup_result';
      props: { result_type: string; candidate_count: number; claim_id?: string; latency_ms: number };
    }
  | { name: 'lookup_bind_confirmed'; props: { claim_id: string; candidate_rank: number; via: 'manual' } }
  | { name: 'login_prompted'; props: { trigger: LoginTrigger } };

function uuidV4(): string {
  return crypto.randomUUID();
}

export async function getAnonId(store: KeyValueStore): Promise<string> {
  const v = await store.get(ANON_ID_KEY);
  if (v && /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/.test(v)) return v;
  const id = uuidV4();
  await store.set(ANON_ID_KEY, id);
  return id;
}

export interface Telemetry {
  track(e: PluginEvent): void;
}

export function makeTelemetry(deps: {
  session: ExtSession;
  /** Client with the session's token. */
  api: Api;
  /** Client without a token: guest events must never carry a token next to an `anon_id`. */
  tokenless: Api;
  store: KeyValueStore;
}): Telemetry {
  const sessionId = uuidV4(); // one panel = one session
  return {
    track(e) {
      void (async () => {
        const guest = deps.session.getState().status !== 'user';
        const anon = guest ? await getAnonId(deps.store) : null;
        await (guest ? deps.tokenless : deps.api).POST('/api/v1/events', {
          body: {
            events: [
              {
                event_id: uuidV4(),
                event_name: e.name,
                event_time: new Date().toISOString(),
                session_id: sessionId,
                client: 'plugin',
                app_version: APP_VERSION,
                ...(anon ? { anon_id: anon } : {}),
                // `props: {type: object}` generates `Record<string, never>` (CI-C-001 (2)); the per-event shape is
                // checked by telemetry.v1.json on the server and by `PluginEvent` here.
                props: e.props as unknown as Record<string, never>,
              },
            ],
          },
        });
      })().catch(() => undefined);
    },
  };
}
