import { describe, expect, it } from 'vitest';
import { SNIPPET_MAX, readPage } from './readPage';

describe('readPage', () => {
  it('returns url, title and a whitespace-collapsed snippet of at most 500 characters', () => {
    document.title = '测试页面';
    document.body.innerHTML = `<p>第一段\n\n  文字</p><p>${'字'.repeat(600)}</p>`;
    const r = readPage(document, window.location);
    expect(r.url).toBe(window.location.href);
    expect(r.title).toBe('测试页面');
    expect(r.snippet.startsWith('第一段 文字')).toBe(true);
    expect(Array.from(r.snippet)).toHaveLength(SNIPPET_MAX);
  });

  it('works on an empty page', () => {
    document.body.innerHTML = '';
    expect(readPage(document, window.location).snippet).toBe('');
  });
});
