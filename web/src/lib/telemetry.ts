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
  | 'bounty_detail'
  | 'bounty'
  | 'bounty_take'
  | 'profile'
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
  void (guest ? tokenless : api)
    .POST('/api/v1/events', {
      body: {
        events: [
          {
            event_id: newUuidV4(),
            event_name: eventName,
            event_time: new Date().toISOString(),
            session_id: sessionId(),
            client: 'web',
            ...(guest ? { anon_id: getAnonId() } : {}),
            // `props: {type: object}` in the contract generates `Record<string, never>`; the per-event shape is
            // checked by events/schemas/telemetry.v1.json on the server.
            props: props as Record<string, never>,
          },
        ],
      },
    })
    .catch(() => undefined);
}

export function trackLoginPrompted(trigger: LoginTrigger): void {
  track('login_prompted', { trigger });
}
