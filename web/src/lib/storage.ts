/**
 * localStorage / sessionStorage with an in-memory fallback. In private mode (or when the browser blocks
 * storage) reads and writes throw; spec 13.3 says the guest id then lives in memory only and changes when the
 * page is closed. The same fallback keeps the session code from crashing.
 */
export interface KeyValueStore {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
  removeItem(key: string): void;
}

export function memoryStore(): KeyValueStore {
  const m = new Map<string, string>();
  return {
    getItem: (k) => m.get(k) ?? null,
    setItem: (k, v) => void m.set(k, v),
    removeItem: (k) => void m.delete(k),
  };
}

function usable(s: Storage | undefined): s is Storage {
  if (!s) return false;
  try {
    const probe = '__yt_probe__';
    s.setItem(probe, '1');
    s.removeItem(probe);
    return true;
  } catch {
    return false;
  }
}

function pick(get: () => Storage | undefined): KeyValueStore {
  let s: Storage | undefined;
  try {
    s = get();
  } catch {
    s = undefined;
  }
  return usable(s) ? s : memoryStore();
}

let local: KeyValueStore | undefined;
let session: KeyValueStore | undefined;

export function localStore(): KeyValueStore {
  return (local ??= pick(() => globalThis.localStorage));
}

export function sessionStore(): KeyValueStore {
  return (session ??= pick(() => globalThis.sessionStorage));
}
