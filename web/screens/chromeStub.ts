/**
 * What the side panel needs from `chrome.*` outside the extension: `storage.local` / `storage.session` in memory,
 * `tabs.query` that returns one fixed tab, `scripting.executeScript` that does nothing, and `tabs.sendMessage` that
 * returns the page the content script would read. Installed with `page.addInitScript(installChromeStub, init)`, so
 * the function is serialised: it must not use anything from outside its own body.
 */
export interface ChromeStubInit {
  /** `chrome.storage.local` at start (anon id, refresh token, settings), string values as the panel stores them. */
  local: Record<string, string>;
  /** The active tab. A non-http URL (`chrome://newtab/`) gives the 「不支持的页面」 state. */
  tab: { id: number; url: string; title: string };
  /** What the content script returns for the tab. */
  page: { url: string; title: string; snippet: string };
}

type Changes = Record<string, { oldValue?: unknown; newValue?: unknown }>;
type Listener = (changes: Changes, area: string) => void;

export function installChromeStub(init: ChromeStubInit): void {
  const listeners = new Set<Listener>();
  const area = (name: 'local' | 'session', start: Record<string, unknown>) => {
    const m = new Map<string, unknown>(Object.entries(start));
    const keysOf = (k: unknown): string[] =>
      Array.isArray(k) ? k.map(String) : typeof k === 'string' ? [k] : k ? Object.keys(k) : [...m.keys()];
    return {
      async get(k?: unknown) {
        const out: Record<string, unknown> = {};
        for (const key of keysOf(k)) if (m.has(key)) out[key] = m.get(key);
        return out;
      },
      async set(items: Record<string, unknown>) {
        const changes: Changes = {};
        for (const [k, v] of Object.entries(items)) {
          changes[k] = { oldValue: m.get(k), newValue: v };
          m.set(k, v);
        }
        listeners.forEach((l) => l(changes, name));
      },
      async remove(k: unknown) {
        const changes: Changes = {};
        for (const key of keysOf(k)) {
          if (!m.has(key)) continue;
          changes[key] = { oldValue: m.get(key) };
          m.delete(key);
        }
        if (Object.keys(changes).length) listeners.forEach((l) => l(changes, name));
      },
    };
  };
  const stub = {
    storage: {
      local: area('local', init.local),
      session: area('session', {}),
      onChanged: {
        addListener: (l: Listener) => void listeners.add(l),
        removeListener: (l: Listener) => void listeners.delete(l),
      },
    },
    tabs: {
      query: async () => [init.tab],
      sendMessage: async () => init.page,
    },
    scripting: { executeScript: async () => [] },
    runtime: { id: 'yt-screens', onMessage: { addListener: () => undefined } },
  };
  (globalThis as unknown as { chrome: unknown }).chrome = stub;
}
