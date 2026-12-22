import { describe, expect, it } from 'vitest';
import cases from '../../../testdata/url_normalize.json';
import { checkUrlInput, domainHash, safeHref, URL_REQUIRED_MESSAGE, URL_TOO_LONG_MESSAGE } from './urlInput';

interface Case {
  input: string;
  note: string;
  normalized?: string;
  domain_hash?: string;
  error?: string;
}

describe('FR-CL-2 URL query input', () => {
  // The same table the extension and the Go server run (docs/conventions.md §9): the website's domain_hash
  // must agree with theirs, and every input they refuse is refused here too.
  it.each((cases as { cases: Case[] }).cases.map((c) => [c.note, c] as const))('%s', async (_, c) => {
    const r = checkUrlInput(c.input);
    if (c.error) {
      expect(r.ok).toBe(false);
      if (!r.ok) expect(r.message).toBe(c.error === 'too_long' ? URL_TOO_LONG_MESSAGE : URL_REQUIRED_MESSAGE);
      return;
    }
    expect(r.ok).toBe(true);
    if (r.ok && c.domain_hash) expect(await domainHash(r.host)).toBe(c.domain_hash);
  });

  it('asks for a full URL when the scheme is missing', () => {
    expect(checkUrlInput('example.com/a')).toEqual({ ok: false, message: '请输入完整网址' });
    expect(checkUrlInput('   ')).toEqual({ ok: false, message: '请输入完整网址' });
  });

  it('refuses more than 2048 characters', () => {
    const url = `https://example.com/${'a'.repeat(2048)}`;
    expect(checkUrlInput(url)).toEqual({ ok: false, message: URL_TOO_LONG_MESSAGE });
  });

  it('sends the trimmed input; the server normalises it', () => {
    expect(checkUrlInput('  https://WWW.Example.com/a?utm_source=x  ')).toEqual({
      ok: true,
      url: 'https://WWW.Example.com/a?utm_source=x',
      host: 'example.com',
    });
  });
});

describe('FR-CL-3 outside links', () => {
  it('only http and https become links', () => {
    expect(safeHref('https://example.com/a')).toBe('https://example.com/a');
    expect(safeHref('http://example.com')).toBe('http://example.com/');
    expect(safeHref('javascript:alert(1)')).toBeNull();
    expect(safeHref('data:text/html,<b>x</b>')).toBeNull();
    expect(safeHref('JaVaScRiPt:alert(1)')).toBeNull();
    expect(safeHref('/relative')).toBeNull();
    expect(safeHref('')).toBeNull();
    expect(safeHref(null)).toBeNull();
  });
});
