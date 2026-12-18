/** What the content script hands to the side panel. Never logged (docs/conventions.md §8: no page snippet in logs). */
export interface PageInfo {
  url: string;
  title: string;
  snippet: string;
}

export const SNIPPET_MAX = 500;

/** Reads the page; called only after an explicit user action in the side panel. Pure for tests. */
export function readPage(doc: Document, loc: Location): PageInfo {
  const text = (doc.body?.innerText ?? doc.body?.textContent ?? '').replace(/\s+/g, ' ').trim();
  return { url: loc.href, title: doc.title, snippet: Array.from(text).slice(0, SNIPPET_MAX).join('') };
}
