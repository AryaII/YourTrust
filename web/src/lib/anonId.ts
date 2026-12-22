/**
 * Guest-mode id (访客 anon_id, docs/conventions.md §1): a UUID v4 kept in localStorage.
 * Falls back to memory when storage is blocked (spec 13.3). Only telemetry carries it; it is never sent with a login, never used for auth or rate limits,
 * and never merged with an account (FR-AC-8).
 */
import { localStore, type KeyValueStore } from './storage';

export const ANON_ID_KEY = 'yt.anon_id';

const UUID_V4 = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

export function isUuidV4(s: string | null | undefined): s is string {
  return typeof s === 'string' && UUID_V4.test(s);
}

export function newUuidV4(): string {
  if (typeof crypto.randomUUID === 'function') return crypto.randomUUID();
  const b = crypto.getRandomValues(new Uint8Array(16));
  b[6] = (b[6]! & 0x0f) | 0x40;
  b[8] = (b[8]! & 0x3f) | 0x80;
  const h = Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('');
  return `${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20)}`;
}

/** Returns the stored anon id, creating (or repairing) it when missing or malformed. */
export function getAnonId(storage: KeyValueStore = localStore()): string {
  const cur = storage.getItem(ANON_ID_KEY);
  if (isUuidV4(cur)) return cur;
  const id = newUuidV4();
  storage.setItem(ANON_ID_KEY, id);
  return id;
}

/** Forgets the current anon id and returns a fresh one (user action "reset guest id"). */
export function resetAnonId(storage: KeyValueStore = localStore()): string {
  storage.removeItem(ANON_ID_KEY);
  return getAnonId(storage);
}

/** The guest's temporary id shown in the personal entry: the first 6 hex characters (「访客 3fa91c」, FR-AC-8). */
export function guestShortId(anonId: string = getAnonId()): string {
  return anonId.slice(0, 6);
}
