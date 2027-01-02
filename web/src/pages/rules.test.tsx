import { readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { RULES_INTRO, RULE_CHAPTERS, rulesCountText } from '../lib/rules';
import { mockFetch } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);
afterEach(() => {
  // scrollIntoView is stubbed per test (jsdom has none)
  delete (Element.prototype as { scrollIntoView?: unknown }).scrollIntoView;
});

const location = () => screen.getByTestId('location').textContent;

describe('社区规则 /rules (Rules.dc.html)', () => {
  it('a guest reads the whole page: title, intro, 「共 13 章 52 条」, 13 chapters, items 1 to 52, the table; nothing is requested', async () => {
    const m = mockFetch({});
    renderApp('/rules');
    const page = await screen.findByTestId('rules');
    expect(within(page).getByRole('heading', { level: 1, name: '社区规则' })).toBeInTheDocument();
    expect(page).toHaveTextContent(RULES_INTRO);
    expect(screen.getByTestId('rules-count')).toHaveTextContent('共 13 章 52 条');
    expect(screen.getAllByTestId('rules-chapter')).toHaveLength(13);
    const items = screen.getAllByTestId('rules-item');
    expect(items).toHaveLength(52);
    expect(items.map((li) => Number(li.getAttribute('value')))).toEqual(
      Array.from({ length: 52 }, (_, i) => i + 1),
    );
    expect(items[32]).toHaveTextContent(/^验收后双方可以互评，评价计入服务评分。$/);
    const table = within(page).getByRole('table');
    expect(within(table).getAllByRole('row')).toHaveLength(8);
    expect(
      within(table).getByRole('row', { name: '虚假或伪造证据 证据撤回；该领域信誉 −10' }),
    ).toBeInTheDocument();
    expect(screen.queryByText('完整功能请登录')).toBeNull();
    expect(screen.queryByText('这个页面需要登录后才能查看。')).toBeNull();
    expect(m.calls.filter((c) => c.path !== '/api/v1/events')).toEqual([]);
  });

  it('the table of contents has one link per chapter, in order, each to its anchor', async () => {
    mockFetch({});
    renderApp('/rules');
    const toc = await screen.findByRole('navigation', { name: '目录' });
    const links = within(toc).getAllByRole('link');
    expect(links.map((a) => a.textContent)).toEqual(RULE_CHAPTERS.map((c) => c.title));
    expect(links.map((a) => a.getAttribute('href'))).toEqual(
      Array.from({ length: 13 }, (_, i) => `#ch${i + 1}`),
    );
    // exact text: toHaveTextContent folds the ideographic space of 「第1章\u3000…」
    for (const c of RULE_CHAPTERS)
      expect(within(document.getElementById(c.id)!).getByRole('heading', { level: 2 }).textContent).toBe(
        c.title,
      );
  });

  it('a click on a chapter scrolls to it and puts the anchor in the address', async () => {
    const scroll = vi.fn();
    Element.prototype.scrollIntoView = scroll;
    mockFetch({});
    renderApp('/rules');
    const toc = await screen.findByRole('navigation', { name: '目录' });
    fireEvent.click(within(toc).getByRole('link', { name: '第8章　悬赏' }));
    await waitFor(() => expect(location()).toBe('/rules'));
    expect(scroll).toHaveBeenCalled();
    expect(scroll.mock.contexts.at(-1)).toBe(document.getElementById('ch8'));
  });

  it('an address with a chapter (/rules#ch9) opens at it', async () => {
    const scroll = vi.fn();
    Element.prototype.scrollIntoView = scroll;
    mockFetch({});
    renderApp('/rules#ch9');
    await screen.findByTestId('rules');
    await waitFor(() => expect(scroll.mock.contexts).toContain(document.getElementById('ch9')));
  });

  it('the header has 社区规则 right after 热点, and a guest goes there without a prompt', async () => {
    mockFetch({});
    renderApp('/');
    const items = await screen.findAllByRole('menuitem');
    const labels = items.map((i) => i.textContent);
    expect(labels.indexOf('社区规则')).toBe(labels.indexOf('热点') + 1);
    fireEvent.click(screen.getByRole('menuitem', { name: '社区规则' }));
    await waitFor(() => expect(location()).toBe('/rules'));
    expect(await screen.findByTestId('rules')).toBeInTheDocument();
    expect(screen.queryByText('完整功能请登录')).toBeNull();
  });

  it('the text is word for word the prototype docs/prototype/Rules.dc.html (titles, items with their numbers, the table, the intro)', () => {
    const html = readFileSync(
      resolve(dirname(fileURLToPath(import.meta.url)), '../../../docs/prototype/Rules.dc.html'),
      'utf8',
    );
    const all = (re: RegExp) => [...html.matchAll(re)].map((m) => m.slice(1));
    // the 13 links of the table of contents and the 13 headings carry the same titles
    expect(all(/<h2[^>]*>([^<]*)<\/h2>/g).map(([t]) => t)).toEqual(RULE_CHAPTERS.map((c) => c.title));
    expect(all(/<a href="#ch\d+"[^>]*>([^<]*)<\/a>/g).map(([t]) => t)).toEqual(
      RULE_CHAPTERS.map((c) => c.title),
    );
    // Items 31 and 34 of the prototype (v1.14) add the review of an AI bounty's result (FR-BT-12), which is not
    // built: the page keeps today's text (owner brief 2027-01-02 (4) item 4), and the prototype's item must start
    // with it. Every other item is word for word. The text before a nested list (34 (a) to (e)) is the item's own.
    const NOT_BUILT = new Set(['31', '34']);
    const proto = all(/<li value="(\d+)"[^>]*>([^<]*)/g);
    const page = RULE_CHAPTERS.flatMap((c) => c.items.map((text, i) => [String(c.start + i), text]));
    expect(proto.map(([n]) => n)).toEqual(page.map(([n]) => n));
    for (const [i, [n, text]] of page.entries()) {
      if (NOT_BUILT.has(n!)) expect(proto[i]![1]!.startsWith(text!), `item ${n}`).toBe(true);
      else expect(proto[i]![1], `item ${n}`).toBe(text);
    }
    const table = RULE_CHAPTERS.find((c) => c.table)!.table!;
    expect(all(/<th[^>]*>([^<]*)<\/th>/g).map(([t]) => t)).toEqual([...table.head]);
    expect(all(/<td[^>]*>([^<]*)<\/td>/g).map(([t]) => t)).toEqual(table.rows.flat());
    expect(html).toContain(`>${RULES_INTRO}<`);
    expect(html).toContain(`>${rulesCountText()}<`);
  });

  it('the data: chapters numbered on without a gap, the count line matches the prototype', () => {
    let next = 1;
    for (const c of RULE_CHAPTERS) {
      expect(c.start).toBe(next);
      next += c.items.length;
    }
    expect(next - 1).toBe(52);
    expect(rulesCountText()).toBe('共 13 章 52 条');
  });
});
