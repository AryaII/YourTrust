import { afterEach, describe, expect, it, vi } from 'vitest';
import { makeApi } from '../api/http';
import { memoryStore } from '../lib/storage';
import { domainHash } from '../shared/normalizeUrl';
import { BASE, err, json, lookup, mockFetch } from '../test/fakeApi';
import { SNIPPET_MAX } from '../content/readPage';
import {
  LOOKUP_SNIPPET_MAX,
  LOOKUP_TIMEOUT_MS,
  MSG_UNAVAILABLE,
  REUSE_MS,
  cachedLookup,
  forgetLookup,
  prepareLookup,
  runLookup,
  storeLookup,
} from './lookup';

afterEach(() => {
  vi.useRealTimers();
});

describe('FR-PL-1', () => {
  it('builds the request: raw URL, domain_hash of the host without www., trimmed title and snippet', async () => {
    const p = await prepareLookup({
      url: 'https://WWW.Example.com/a/?utm_source=x',
      title: ' 标题 ',
      snippet: ' 片段 ',
    });
    expect(p.ok).toBe(true);
    if (!p.ok) return;
    expect(p.request).toEqual({
      url: 'https://WWW.Example.com/a/?utm_source=x',
      domain_hash: await domainHash('example.com'),
      title: '标题',
      snippet: '片段',
    });
    expect(p.bindUrl).toBe('https://WWW.Example.com/a/?utm_source=x');
    expect(p.key).toBe('https://example.com/a');
  });

  it('the snippet limit equals what the content script reads', () => {
    expect(LOOKUP_SNIPPET_MAX).toBe(SNIPPET_MAX);
  });

  it('cuts the title at 200 and the snippet at 500 characters (by code point)', async () => {
    const p = await prepareLookup({
      url: 'https://example.com',
      title: '题'.repeat(250),
      snippet: '😀'.repeat(600),
    });
    if (!p.ok) throw new Error('expected ok');
    expect(Array.from(p.request.title!)).toHaveLength(200);
    expect(Array.from(p.request.snippet!)).toHaveLength(500);
  });

  it('E25 a page without title or text sends only url and domain_hash', async () => {
    const p = await prepareLookup({ url: 'https://example.com/img.png', title: '  ', snippet: '' });
    if (!p.ok) throw new Error('expected ok');
    expect(Object.keys(p.request).sort()).toEqual(['domain_hash', 'url']);
  });

  it('E24 a URL over 2048 characters: no url, domain_hash of its host, and no URL to bind', async () => {
    const long = `https://www.example.com/a?q=${'x'.repeat(2100)}`;
    const p = await prepareLookup({ url: long, title: 't', snippet: 's' });
    if (!p.ok) throw new Error('expected ok');
    expect(p.request.url).toBeUndefined();
    expect(p.request.domain_hash).toBe(await domainHash('example.com'));
    expect(p.bindUrl).toBeNull();
  });

  it('E23 not http(s) or unparsable: no request at all', async () => {
    for (const url of [
      'chrome://newtab/',
      'file:///a.html',
      'about:blank',
      'chrome-extension://abc/x.html',
      'nonsense',
    ]) {
      expect((await prepareLookup({ url, title: 't', snippet: 's' })).ok).toBe(false);
    }
  });

  it('E13 the client gives up after 3 seconds', async () => {
    vi.useFakeTimers();
    const api = makeApi(BASE, () => new Promise<Response>(() => undefined));
    const p = runLookup(api, { domain_hash: '0123456789abcdef' });
    await vi.advanceTimersByTimeAsync(LOOKUP_TIMEOUT_MS - 1);
    let settled = false;
    void p.then(() => (settled = true));
    await Promise.resolve();
    expect(settled).toBe(false);
    await vi.advanceTimersByTimeAsync(1);
    expect(await p).toEqual({ error: expect.objectContaining({ message: MSG_UNAVAILABLE }) });
  });

  it('E13 every server error is the same message for the user', async () => {
    for (const res of [
      err(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用'),
      err(500, 'INTERNAL'),
      err(429, 'RATE_LIMITED'),
    ]) {
      const m = mockFetch({ 'POST /api/v1/claims/lookup': () => res });
      const r = await runLookup(makeApi(BASE, m.fetchFn), { domain_hash: '0123456789abcdef' });
      expect('error' in r && r.error.message).toBe(MSG_UNAVAILABLE);
    }
  });

  it('measures latency for lookup_result', async () => {
    const m = mockFetch({ 'POST /api/v1/claims/lookup': () => json(200, lookup({})) });
    let t = 100;
    const r = await runLookup(makeApi(BASE, m.fetchFn), { domain_hash: '0123456789abcdef' }, () => (t += 40));
    expect('data' in r && r.latencyMs).toBe(40);
  });

  it('reuses a result for the same tab and URL for 5 seconds only', async () => {
    const s = memoryStore();
    const data = lookup({ result_type: 'none' });
    await storeLookup(s, 3, 'https://example.com/a', data, 1000);
    expect(await cachedLookup(s, 3, 'https://example.com/a', 1000 + REUSE_MS - 1)).toEqual(data);
    expect(await cachedLookup(s, 3, 'https://example.com/a', 1000 + REUSE_MS)).toBeNull();
    expect(await cachedLookup(s, 3, 'https://example.com/b', 1001)).toBeNull(); // another URL on the tab
    expect(await cachedLookup(s, 4, 'https://example.com/a', 1001)).toBeNull(); // another tab
    expect(await cachedLookup(s, undefined, 'https://example.com/a', 1001)).toBeNull();
    await forgetLookup(s, 3);
    expect(await cachedLookup(s, 3, 'https://example.com/a', 1001)).toBeNull();
  });
});
