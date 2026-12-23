/**
 * Async key-value storage. In the extension: `chrome.storage.local` (survives restarts; per extension, not readable
 * by web pages) or `chrome.storage.session` (memory only, cleared when the browser closes). Tests use `memoryStore`.
 */
export interface KeyValueStore {
  get(key: string): Promise<string | null>;
  set(key: string, value: string): Promise<void>;
  remove(key: string): Promise<void>;
  /** Every key in the area (「清除查询记录」 removes the reused results of all tabs). */
  keys(): Promise<string[]>;
  /** Called when another extension page (another window's side panel) changes a key. */
  onChange?(fn: (key: string) => void): () => void;
}

function chromeArea(area: 'local' | 'session'): KeyValueStore | null {
  const s = typeof chrome !== 'undefined' ? chrome.storage?.[area] : undefined;
  if (!s) return null;
  return {
    async get(key) {
      const v = (await s.get(key))[key];
      return typeof v === 'string' ? v : null;
    },
    set: (key, value) => s.set({ [key]: value }),
    remove: (key) => s.remove(key),
    keys: async () => Object.keys(await s.get(null)),
    onChange(fn) {
      const l = (changes: Record<string, unknown>, name: string) => {
        if (name === area) Object.keys(changes).forEach(fn);
      };
      chrome.storage.onChanged.addListener(l);
      return () => chrome.storage.onChanged.removeListener(l);
    },
  };
}

export function memoryStore(init: Record<string, string> = {}): KeyValueStore {
  const m = new Map(Object.entries(init));
  return {
    get: async (k) => m.get(k) ?? null,
    set: async (k, v) => void m.set(k, v),
    remove: async (k) => void m.delete(k),
    keys: async () => [...m.keys()],
  };
}

/** chrome.storage.local, or memory outside the extension (dev server, tests). */
export function localStore(): KeyValueStore {
  return chromeArea('local') ?? memoryStore();
}

export function sessionStore(): KeyValueStore {
  return chromeArea('session') ?? memoryStore();
}
