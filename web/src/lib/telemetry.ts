import { api, makeClient, session } from '../api/client';
import { getAnonId, newUuidV4 } from './anonId';
import { sessionStore } from './storage';

/**
 * Client telemetry (spec chapter 12, events/schemas/telemetry.v1.json) through `POST /api/v1/events`.
 * Fire and forget: a failure never reaches the user (12.1 "埋点失败不影响主流程").
 *
 * `anon_id` is sent only while the visitor is a guest. A signed-in event carries the token (the server takes
 * `user_id` from it) and no `anon_id`, so the two are never linked (FR-AC-8, 12.4).
 */
export type LoginTrigger =
  | 'bind_confirm'
  | 'create_claim'
  | 'vote'
  | 'comment'
  | 'evidence'
  | 'ai_judge'
  | 'bounty_detail'
  | 'bounty'
  | 'bounty_take'
  | 'profile'
  | 'favourite'
  | 'other';

const SESSION_ID_KEY = 'yt.session_id';

function sessionId(): string {
  const s = sessionStore();
  let id = s.getItem(SESSION_ID_KEY);
  if (!id) {
    id = newUuidV4();
    s.setItem(SESSION_ID_KEY, id);
  }
  return id;
}

/** Guest events go through a client without the session, so no token is ever sent next to an `anon_id`. */
const tokenless = makeClient();

export function track(eventName: string, props: Record<string, unknown>): void {
  // A stored refresh token while `loading` (or after a failed restore) would make `api` attach a token, so
  // anything that is not a confirmed user is sent tokenless with `anon_id` (review finding 2).
  const guest = session.getState().status !== 'user';
  const body = {
    events: [
      {
        event_id: newUuidV4(),
        event_name: eventName,
        event_time: new Date().toISOString(),
        session_id: sessionId(),
        client: 'web' as const,
        ...(guest ? { anon_id: getAnonId() } : {}),
        // `props: {type: object}` in the contract generates `Record<string, never>`; the per-event shape is
        // checked by events/schemas/telemetry.v1.json on the server.
        props: props as Record<string, never>,
      },
    ],
  };
  void (guest ? tokenless : api)
    .POST('/api/v1/events', { body })
    .then(async (r) => {
      // A token the server refuses even after the session's refresh: the batch is sent once more without it
      // (CI-D-013 (7)). Same body: `event_id` and `event_time` stay (the server dedupes by them) and no `anon_id`
      // is added to an event that was signed in (12.4).
      if (!guest && r.response.status === 401) await tokenless.POST('/api/v1/events', { body });
    })
    .catch(() => undefined);
}

export function trackLoginPrompted(trigger: LoginTrigger): void {
  track('login_prompted', { trigger });
}
