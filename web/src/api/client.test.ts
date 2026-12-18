import { describe, expect, it, vi } from 'vitest';
import { isApiError, makeClient } from './client';

describe('api client', () => {
  it('calls the contract path and returns typed data', async () => {
    const fetchMock = vi.fn(async (req: Request) => {
      expect(new URL(req.url).pathname).toBe('/healthz');
      return new Response(JSON.stringify({ ok: true }), { headers: { 'Content-Type': 'application/json' } });
    });
    vi.stubGlobal('fetch', fetchMock);
    const { data, error } = await makeClient('http://test.local').GET('/healthz');
    expect(error).toBeUndefined();
    expect(data?.ok).toBe(true);
    vi.unstubAllGlobals();
  });

  it('recognises the standard error body', () => {
    expect(isApiError({ code: 'RATE_LIMITED', message: '请求过于频繁', request_id: 'x' })).toBe(true);
    expect(isApiError({ error: 'nope' })).toBe(false);
    expect(isApiError(null)).toBe(false);
  });
});
