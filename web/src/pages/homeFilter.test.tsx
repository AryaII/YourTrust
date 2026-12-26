import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { claim, page } from '../test/claims';
import { json, mockFetch, type Call } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);

/*
 * CI-C-010: the home page's state filter 「全部 / 尚无定论 / 暂定 / 定论」 (`verdict_filter` on `getHotClaims` and
 * `searchClaims`) and the row line 「领域 · 关联网页 N 个 · 今日新增 N 人参与、新证据 N 条」.
 */
const HOT = 'GET /api/v1/claims/hot';
const SEARCH = 'GET /api/v1/claims';
const LOOKUP = 'POST /api/v1/claims/lookup';
const EVENTS = 'POST /api/v1/events';
const accepted = () => json(202, { accepted: 1 });

/** Answers each list call by its `verdict_filter`: `byFilter[value or 'none']`, default an empty page. */
function byFilter(lists: Record<string, ReturnType<typeof claim>[]>) {
  return (c: Call) => json(200, page(lists[c.query.get('verdict_filter') ?? 'none'] ?? [], 1, false));
}

function filterGroup() {
  return screen.getByRole('group', { name: '按状态筛选' });
}
function filterButton(name: string) {
  // Ant Design spaces out a two-character label (「全 部」), as on every other button of the site.
  return within(filterGroup()).getByRole('button', { name: new RegExp(`^${[...name].join('\\s*')}$`) });
}
function location() {
  return screen.getByTestId('location').textContent;
}

describe('FR-CL-1 home page state filter (CI-C-010)', () => {
  it('shows 全部 / 尚无定论 / 暂定 / 定论, 全部 pressed, and sends no verdict_filter by default', async () => {
    const m = mockFetch({ [HOT]: byFilter({ none: [claim(1)] }) });
    renderApp('/');
    await screen.findByTestId('claim-card');
    const buttons = within(filterGroup()).getAllByRole('button');
    expect(buttons.map((b) => b.textContent?.replace(/\s/g, ''))).toEqual([
      '全部',
      '尚无定论',
      '暂定',
      '定论',
    ]);
    expect(filterButton('全部')).toHaveAttribute('aria-pressed', 'true');
    expect(filterButton('定论')).toHaveAttribute('aria-pressed', 'false');
    expect(m.to('GET', '/api/v1/claims/hot')[0]!.query.has('verdict_filter')).toBe(false);
  });

  it.each([
    ['尚无定论', 'open'],
    ['暂定', 'provisional'],
    ['定论', 'final'],
  ])('%s sends verdict_filter=%s on the hot list and returns to page 1', async (label, value) => {
    const m = mockFetch({
      [HOT]: byFilter({ none: [claim(1)], [value]: [claim(9, { title: `只有${label}` })] }),
    });
    renderApp('/?page=3');
    await screen.findByTestId('claim-card');
    fireEvent.click(filterButton(label));
    expect(await screen.findByText(`只有${label}`)).toBeInTheDocument();
    expect(location()).toBe(`/?filter=${value}`);
    const last = m.to('GET', '/api/v1/claims/hot').at(-1)!;
    expect(last.query.get('verdict_filter')).toBe(value);
    expect(last.query.get('page')).toBe('1');
    expect(filterButton(label)).toHaveAttribute('aria-pressed', 'true');
    expect(filterButton('全部')).toHaveAttribute('aria-pressed', 'false');
  });

  it('全部 removes the filter; the filter survives a reload from the address', async () => {
    const m = mockFetch({ [HOT]: byFilter({ none: [claim(1)], final: [claim(2)] }) });
    renderApp('/?filter=final');
    expect(await screen.findByText('说法标题第 2 条')).toBeInTheDocument();
    expect(m.to('GET', '/api/v1/claims/hot')[0]!.query.get('verdict_filter')).toBe('final');
    fireEvent.click(filterButton('全部'));
    expect(await screen.findByText('说法标题第 1 条')).toBeInTheDocument();
    expect(location()).toBe('/');
    expect(m.to('GET', '/api/v1/claims/hot').at(-1)!.query.has('verdict_filter')).toBe(false);
  });

  it('an unknown ?filter= value is 全部 and is not sent', async () => {
    const m = mockFetch({ [HOT]: byFilter({ none: [claim(1)] }) });
    renderApp('/?filter=refuted');
    await screen.findByTestId('claim-card');
    expect(filterButton('全部')).toHaveAttribute('aria-pressed', 'true');
    expect(m.to('GET', '/api/v1/claims/hot')[0]!.query.has('verdict_filter')).toBe(false);
  });

  it('an empty result under a filter reads 当前筛选下没有说法，换一个状态试试。', async () => {
    mockFetch({ [HOT]: byFilter({ none: [claim(1)] }) });
    renderApp('/?filter=provisional');
    expect(await screen.findByText('当前筛选下没有说法，换一个状态试试。')).toBeInTheDocument();
    expect(screen.queryByText('暂时没有热点')).not.toBeInTheDocument();
    // The sort switch and the guide box stay.
    expect(screen.getByRole('button', { name: /排序：热度/ })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: '发起核实' })).toBeInTheDocument();
  });

  it('an empty list without a filter still reads 暂时没有热点', async () => {
    mockFetch({ [HOT]: byFilter({}) });
    renderApp('/');
    expect(await screen.findByText('暂时没有热点')).toBeInTheDocument();
    expect(screen.queryByText('当前筛选下没有说法，换一个状态试试。')).not.toBeInTheDocument();
  });

  it('最新 sends the filter to searchClaims; switching the sort keeps the filter and returns to page 1', async () => {
    const m = mockFetch({
      [HOT]: byFilter({ open: [claim(1)] }),
      [SEARCH]: byFilter({ open: [claim(2)] }),
    });
    renderApp('/?filter=open&page=2');
    await screen.findByTestId('claim-card');
    fireEvent.click(screen.getByRole('button', { name: /排序：热度/ }));
    expect(await screen.findByText('说法标题第 2 条')).toBeInTheDocument();
    expect(location()).toBe('/?sort=new&filter=open');
    const call = m.to('GET', '/api/v1/claims')[0]!;
    expect(call.query.get('verdict_filter')).toBe('open');
    expect(call.query.get('page')).toBe('1');
    expect(call.query.has('q')).toBe(false);
    // and a filter change keeps the sort
    fireEvent.click(filterButton('定论'));
    await waitFor(() => expect(location()).toBe('/?sort=new&filter=final'));
    await waitFor(() =>
      expect(m.to('GET', '/api/v1/claims').at(-1)!.query.get('verdict_filter')).toBe('final'),
    );
  });

  it('paging keeps the filter', async () => {
    const m = mockFetch({
      [HOT]: (c) => json(200, page([claim(Number(c.query.get('page')))], Number(c.query.get('page')), true)),
    });
    renderApp('/?filter=open');
    await screen.findByText('说法标题第 1 条');
    fireEvent.click(screen.getByRole('button', { name: '下一页' }));
    expect(await screen.findByText('说法标题第 2 条')).toBeInTheDocument();
    expect(location()).toBe('/?filter=open&page=2');
    const last = m.to('GET', '/api/v1/claims/hot').at(-1)!;
    expect(last.query.get('verdict_filter')).toBe('open');
    expect(last.query.get('page')).toBe('2');
  });
});

describe('FR-CL-2 state filter on a search (CI-C-010)', () => {
  it('a keyword search sends the filter; a filter change keeps the keyword and returns to page 1', async () => {
    const m = mockFetch({ [SEARCH]: byFilter({ none: [claim(1)], final: [claim(3)] }), [EVENTS]: accepted });
    renderApp('/?q=%E5%92%96%E5%95%A1&page=2');
    await screen.findByTestId('claim-card');
    expect(screen.queryByRole('button', { name: /排序：/ })).not.toBeInTheDocument();
    fireEvent.click(filterButton('定论'));
    expect(await screen.findByText('说法标题第 3 条')).toBeInTheDocument();
    expect(location()).toBe('/?q=%E5%92%96%E5%95%A1&filter=final');
    const last = m.to('GET', '/api/v1/claims').at(-1)!;
    expect(last.query.get('q')).toBe('咖啡');
    expect(last.query.get('verdict_filter')).toBe('final');
    expect(last.query.get('page')).toBe('1');
  });

  it('a new keyword from the box keeps the chosen filter', async () => {
    const m = mockFetch({
      [SEARCH]: byFilter({ open: [claim(1)] }),
      [HOT]: byFilter({ open: [claim(2)] }),
      [EVENTS]: accepted,
    });
    renderApp('/?filter=open');
    await screen.findByText('说法标题第 2 条');
    const box = screen.getByRole('textbox', { name: '按说法关键词搜索' });
    fireEvent.change(box, { target: { value: '停水' } });
    fireEvent.click(screen.getByRole('button', { name: /搜\s*索/ }));
    expect(await screen.findByText('说法标题第 1 条')).toBeInTheDocument();
    expect(location()).toBe('/?q=%E5%81%9C%E6%B0%B4&filter=open');
    expect(m.to('GET', '/api/v1/claims').at(-1)!.query.get('verdict_filter')).toBe('open');
  });

  it('an empty keyword result under a filter reads the filter sentence, not 没有找到', async () => {
    mockFetch({ [SEARCH]: () => json(200, page([], 1, false, 0)), [EVENTS]: accepted });
    renderApp('/?q=%E5%92%96%E5%95%A1&filter=provisional');
    expect(await screen.findByText('当前筛选下没有说法，换一个状态试试。')).toBeInTheDocument();
    expect(screen.getByTestId('result-title')).toHaveTextContent('匹配到 0 条说法');
    expect(screen.queryByText(/没有找到和/)).not.toBeInTheDocument();
    expect(screen.queryByText('没找到？发起一次核实')).not.toBeInTheDocument();
  });

  it('an empty keyword result without a filter is still 没有找到', async () => {
    mockFetch({ [SEARCH]: () => json(200, page([], 1, false, 0)), [EVENTS]: accepted });
    renderApp('/?q=%E5%92%96%E5%95%A1');
    expect(await screen.findByText('没有找到和“咖啡”相关的说法')).toBeInTheDocument();
    expect(screen.queryByText('当前筛选下没有说法，换一个状态试试。')).not.toBeInTheDocument();
  });

  it('a URL query has no filter row (lookupClaims has no verdict_filter); a URL submit drops the filter', async () => {
    const m = mockFetch({
      [HOT]: byFilter({ final: [claim(1)] }),
      [LOOKUP]: () =>
        json(200, { result_type: 'none', exact: [], candidates: [], can_create: true, url_hash: null }),
    });
    renderApp('/?filter=final');
    await screen.findByTestId('claim-card');
    fireEvent.change(screen.getByRole('textbox', { name: '按网页地址查找' }), {
      target: { value: 'https://news.example.com/a' },
    });
    fireEvent.click(screen.getByRole('button', { name: /查\s*找/ }));
    expect(await screen.findByTestId('lookup-none')).toBeInTheDocument();
    expect(location()).toBe(`/?url=${encodeURIComponent('https://news.example.com/a')}`);
    expect(screen.queryByRole('group', { name: '按状态筛选' })).not.toBeInTheDocument();
    expect(Object.keys(m.to('POST', '/api/v1/claims/lookup')[0]!.body as object).sort()).toEqual([
      'domain_hash',
      'url',
    ]);
  });

  it('a keyword wins over ?url=: the filter row stays visible and can be cleared', async () => {
    const m = mockFetch({ [SEARCH]: byFilter({ none: [claim(1)], final: [claim(2)] }), [EVENTS]: accepted });
    renderApp(`/?q=%E5%92%96%E5%95%A1&url=${encodeURIComponent('https://news.example.com/a')}&filter=final`);
    expect(await screen.findByText('说法标题第 2 条')).toBeInTheDocument();
    expect(filterButton('定论')).toHaveAttribute('aria-pressed', 'true');
    fireEvent.click(filterButton('全部'));
    expect(await screen.findByText('说法标题第 1 条')).toBeInTheDocument();
    expect(location()).toBe('/?q=%E5%92%96%E5%95%A1');
    expect(m.to('GET', '/api/v1/claims').at(-1)!.query.has('verdict_filter')).toBe(false);
  });
});

describe('FR-CL-1 row line with the CI-C-010 counts', () => {
  it('shows 领域 · 关联网页 N 个 · 今日新增 N 人参与、新证据 N 条 when the three fields are present', async () => {
    mockFetch({
      [HOT]: () =>
        json(
          200,
          page([
            claim(1, { sources_count: 14, recent_participants: 37, recent_evidence: 0, vote_count: 987 }),
          ]),
        ),
    });
    renderApp('/');
    const card = await screen.findByTestId('claim-card');
    expect(card).toHaveTextContent('健康 · 关联网页 14 个 · 今日新增 37 人参与、新证据 0 条');
    expect(card.textContent).not.toContain('证据 1 条 · 评论');
    expect(card.textContent).not.toContain('987');
  });

  it('shows 领域 · 证据 N 条 · 评论 N 条 when any of the three is absent (older server)', async () => {
    mockFetch({
      [HOT]: () =>
        json(
          200,
          page([
            claim(1),
            claim(2, { sources_count: 3, recent_participants: 5 }),
            claim(3, { recent_evidence: 2 }),
          ]),
        ),
    });
    renderApp('/');
    const cards = await screen.findAllByTestId('claim-card');
    expect(cards[0]).toHaveTextContent('健康 · 证据 1 条 · 评论 2 条');
    expect(cards[1]).toHaveTextContent('健康 · 证据 2 条 · 评论 4 条');
    expect(cards[2]).toHaveTextContent('健康 · 证据 3 条 · 评论 6 条');
    for (const c of cards) expect(c.textContent).not.toContain('关联网页');
  });

  it('the same line on keyword search rows', async () => {
    mockFetch({
      [SEARCH]: () =>
        json(
          200,
          page([claim(4, { sources_count: 1, recent_participants: 0, recent_evidence: 2 })], 1, false, 1),
        ),
      [EVENTS]: accepted,
    });
    renderApp('/?q=%E5%92%96%E5%95%A1');
    const card = await screen.findByTestId('claim-card');
    expect(card).toHaveTextContent('健康 · 关联网页 1 个 · 今日新增 0 人参与、新证据 2 条');
  });
});
