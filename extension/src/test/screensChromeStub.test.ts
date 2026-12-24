import { afterEach, describe, expect, it } from 'vitest';
// The `chrome.*` stub of the screenshot script (web/screens, `make screens`): it stands in for the extension APIs
// when the built side panel is opened as a plain page. Checked here against the panel's real storage and reader.
import { installChromeStub, type ChromeStubInit } from '../../../web/screens/chromeStub';
import { localStore, sessionStore } from '../lib/storage';
import { readActiveTab, SkippedPageError, UnsupportedPageError } from '../sidepanel/deps';

const PAGE = { url: 'https://www.example.com/news/1', title: '标题', snippet: '片段' };

function install(over: Partial<ChromeStubInit> = {}) {
  installChromeStub({ local: {}, tab: { id: 7, url: PAGE.url, title: PAGE.title }, page: PAGE, ...over });
}

afterEach(() => {
  delete (globalThis as { chrome?: unknown }).chrome;
});

describe('screens chrome stub', () => {
  it('localStore reads the seeded values, writes, lists keys and reports changes', async () => {
    install({ local: { 'yt.anon_id': 'fedcba00' } });
    const s = localStore();
    const seen: string[] = [];
    const off = s.onChange!((k) => seen.push(k));
    expect(await s.get('yt.anon_id')).toBe('fedcba00');
    await s.set('yt.settings', '{}');
    expect((await s.keys()).sort()).toEqual(['yt.anon_id', 'yt.settings']);
    await s.remove('yt.anon_id');
    expect(await s.get('yt.anon_id')).toBeNull();
    off();
    await s.set('later', '1');
    expect(seen).toEqual(['yt.settings', 'yt.anon_id']);
  });

  it('sessionStore is a separate area: a change there is not reported to local listeners', async () => {
    install();
    const seen: string[] = [];
    localStore().onChange!((k) => seen.push(k));
    await sessionStore().set('lookup', 'x');
    expect(await sessionStore().get('lookup')).toBe('x');
    expect(await localStore().get('lookup')).toBeNull();
    expect(seen).toEqual([]);
  });

  it('readActiveTab returns the fixed page and tab', async () => {
    install();
    expect(await readActiveTab()).toEqual({ page: PAGE, tabId: 7 });
  });

  it('a chrome:// tab gives the unsupported state, a skipped host the skipped state', async () => {
    install({ tab: { id: 7, url: 'chrome://newtab/', title: '' } });
    await expect(readActiveTab()).rejects.toBeInstanceOf(UnsupportedPageError);
    install();
    await expect(readActiveTab(() => true)).rejects.toBeInstanceOf(SkippedPageError);
  });
});
