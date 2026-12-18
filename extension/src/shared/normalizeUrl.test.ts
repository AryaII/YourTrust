import { describe, expect, it } from 'vitest';
import fixtures from '../../../testdata/url_normalize.json';
import { domainHash, normalizeUrl, urlHash } from './normalizeUrl';

interface Case {
  input: string;
  note: string;
  normalized?: string;
  url_hash?: string;
  domain_hash?: string;
  error?: string;
}

const cases = fixtures.cases as Case[];

describe('URL normalisation (testdata/url_normalize.json)', () => {
  it('has cases', () => {
    expect(cases.length).toBeGreaterThan(30);
  });

  it.each(cases)('$note: $input', async (c) => {
    const r = normalizeUrl(c.input);
    if (c.error) {
      expect(r).toEqual({ ok: false, error: c.error });
      return;
    }
    expect(r.ok).toBe(true);
    if (!r.ok) return;
    expect(r.url).toBe(c.normalized);
    expect(await urlHash(r.url)).toBe(c.url_hash);
    expect(await domainHash(r.host)).toBe(c.domain_hash);
  });

  it('is idempotent', () => {
    for (const c of cases.filter((x) => x.normalized)) {
      const r = normalizeUrl(c.normalized!);
      expect(r.ok && r.url).toBe(c.normalized);
    }
  });

  it('honours a custom strip list', () => {
    const r = normalizeUrl('https://example.com/a?ref=x&id=1', ['ref']);
    expect(r.ok && r.url).toBe('https://example.com/a?id=1');
  });
});
