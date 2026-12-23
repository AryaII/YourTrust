import { afterEach, describe, expect, it, vi } from 'vitest';
import { SkippedPageError, UnsupportedPageError, readActiveTab } from './deps';

function stubChrome(tab: { id?: number; url?: string }, inject: () => Promise<unknown> = async () => []) {
  const executeScript = vi.fn(inject);
  const sendMessage = vi.fn(async () => ({ url: 'https://example.com/', title: 't', snippet: 's' }));
  vi.stubGlobal('chrome', {
    tabs: { query: vi.fn(async () => [tab]), sendMessage },
    scripting: { executeScript },
  });
  return { executeScript, sendMessage };
}

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('FR-PL-2', () => {
  it('E23 a tab whose URL is not http(s) is refused before anything is injected', async () => {
    const c = stubChrome({ id: 1, url: 'chrome://newtab/' });
    await expect(readActiveTab()).rejects.toBeInstanceOf(UnsupportedPageError);
    expect(c.executeScript).not.toHaveBeenCalled();
  });

  it('E23 Chrome refusing to inject into a browser page is the same case', async () => {
    stubChrome({ id: 1 }, () => Promise.reject(new Error('Cannot access a chrome:// URL')));
    await expect(readActiveTab()).rejects.toBeInstanceOf(UnsupportedPageError);
  });

  it('other injection failures stay ordinary errors', async () => {
    stubChrome({ id: 1 }, () => Promise.reject(new Error('Cannot access contents of the page')));
    await expect(readActiveTab()).rejects.not.toBeInstanceOf(UnsupportedPageError);
  });

  it('an http(s) tab is read through the content script', async () => {
    const c = stubChrome({ id: 5, url: 'https://example.com/' });
    expect(await readActiveTab()).toEqual({
      page: { url: 'https://example.com/', title: 't', snippet: 's' },
      tabId: 5,
    });
    expect(c.executeScript).toHaveBeenCalledWith({ target: { tabId: 5 }, files: ['content-script.js'] });
  });
});

describe('FR-PL-4', () => {
  it('E11 a tab on the skip list is refused before anything is injected, so the page is not read', async () => {
    const c = stubChrome({ id: 3, url: 'https://news.example.com/a' });
    const guard = vi.fn(() => true);
    await expect(readActiveTab(guard)).rejects.toBeInstanceOf(SkippedPageError);
    expect(guard).toHaveBeenCalledWith('https://news.example.com/a');
    expect(c.executeScript).not.toHaveBeenCalled();
    expect(c.sendMessage).not.toHaveBeenCalled();
  });

  it('a tab that is not on the list is read as before', async () => {
    const c = stubChrome({ id: 3, url: 'https://example.org/' });
    await readActiveTab(() => false);
    expect(c.executeScript).toHaveBeenCalled();
  });
});
