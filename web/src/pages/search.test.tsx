import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { rememberSession } from '../test/users';
import { claim, detail, page } from '../test/claims';
import { apiError, json, mockFetch, tokenPair, type Call, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);

const SEARCH = 'GET /api/v1/claims';
const LOOKUP = 'POST /api/v1/claims/lookup';
const EVENTS = 'POST /api/v1/events';
const accepted = () => json(202, { accepted: 1 });

function events(calls: Call[], name: string) {
  return calls
    .filter((c) => c.method === 'POST' && c.path === '/api/v1/events')
    .flatMap((c) => (c.body as { events: Record<string, unknown>[] }).events)
    .filter((e) => e.event_name === name);
}

/** A stored session that restores as USER (FR-AC-1). */
function signedIn(handlers: Record<string, Handler | Handler[]>) {
  rememberSession();
  return mockFetch({ 'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)), ...handlers });
}

function keywordBox() {
  return screen.findByRole('textbox', { name: '按说法关键词搜索' });
}
function urlBox() {
  return screen.findByRole('textbox', { name: '按网页地址查找' });
}

describe('FR-CL-2 search on the home page', () => {
  it('an old /search link opens the same search on the home page', async () => {
    const m = mockFetch({ [SEARCH]: () => json(200, page([claim(1)], 1, false, 1)), [EVENTS]: accepted });
    renderApp('/search?q=%E7%96%AB%E8%8B%97');
    expect(await screen.findByText('说法标题第 1 条')).toBeInTheDocument();
    expect(screen.getByTestId('location').textContent).toBe('/?q=%E7%96%AB%E8%8B%97');
    expect(await keywordBox()).toHaveValue('疫苗');
    expect(m.to('GET', '/api/v1/claims')).toHaveLength(1);
  });

  it('the result heading counts the matches; without a total (E36) it claims no number', async () => {
    mockFetch({
      [SEARCH]: (c) =>
        c.query.get('q') === 'abc'
          ? json(200, page([claim(1)], 1, false, null))
          : json(200, page([claim(1), claim(2)], 1, false, 2)),
      [EVENTS]: accepted,
    });
    renderApp('/?q=%E7%96%AB%E8%8B%97');
    await waitFor(() => expect(screen.getByTestId('result-title')).toHaveTextContent('匹配到 2 条说法'));
    fireEvent.change(await keywordBox(), { target: { value: 'abc' } });
    fireEvent.click(screen.getByRole('button', { name: /搜\s*索/ }));
    await waitFor(() => expect(screen.getByTestId('result-title')).toHaveTextContent('和“abc”相关的说法'));
    // A search hides the sort switch: the server orders search results by relevance.
    expect(screen.queryByRole('button', { name: /排序/ })).toBeNull();
  });

  it('URL results: the headings of exact, related and none', async () => {
    const answers = {
      exact: { result_type: 'exact', exact: [claim(1), claim(2)], candidates: [], can_create: true },
      related: {
        result_type: 'related',
        exact: [],
        candidates: [{ claim: claim(3), similarity: 0.7, rank: 1, basis: 'title' }],
        can_create: true,
      },
      none: { result_type: 'none', exact: [], candidates: [], can_create: true },
    } as const;
    mockFetch({
      [LOOKUP]: (c) => {
        const kind = new URL((c.body as { url: string }).url).pathname.slice(1) as keyof typeof answers;
        return json(200, { ...answers[kind], url_hash: null });
      },
    });
    renderApp(`/?url=${encodeURIComponent('https://example.com/exact')}`);
    expect(await screen.findByTestId('lookup-exact')).toBeInTheDocument();
    expect(screen.getByTestId('result-title')).toHaveTextContent('这个网页已关联 2 条说法');
    // A page with claims keeps the plain guide box.
    expect(screen.getByTestId('start-claim')).toHaveTextContent('想查的说法不在这里？');

    fireEvent.change(await urlBox(), { target: { value: 'https://example.com/related' } });
    fireEvent.click(screen.getByRole('button', { name: /查\s*找/ }));
    expect(await screen.findByTestId('lookup-related')).toBeInTheDocument();
    expect(screen.getByTestId('result-title')).toHaveTextContent('这个网页还没有关联说法，以下是可能相关的');
    expect(screen.getByTestId('start-claim')).toHaveAttribute('data-highlight', 'true');

    fireEvent.change(await urlBox(), { target: { value: 'https://example.com/none' } });
    fireEvent.click(screen.getByRole('button', { name: /查\s*找/ }));
    expect(await screen.findByTestId('lookup-none')).toHaveTextContent('可以在右侧把它提交为新的核实。');
    expect(screen.getByTestId('result-title')).toHaveTextContent(/^这个网页还没有关联说法$/);
    expect(screen.getByTestId('start-claim')).toHaveTextContent('没找到？发起一次核实');
    expect(screen.getByTestId('start-claim')).toHaveTextContent('为这个网页发起一次核实');
  });

  it('Back to an earlier search does not record search_submitted again (the user did not submit)', async () => {
    const m = mockFetch({
      [SEARCH]: () => json(200, page([claim(1)], 1, false, 1)),
      'GET /api/v1/claims/hot': () => json(200, page([claim(2)])),
      [EVENTS]: accepted,
    });
    renderApp('/');
    fireEvent.change(await keywordBox(), { target: { value: '疫苗' } });
    fireEvent.click(screen.getByRole('button', { name: /搜\s*索/ }));
    await waitFor(() => expect(events(m.calls, 'search_submitted')).toHaveLength(1));
    fireEvent.click(screen.getByRole('menuitem', { name: '热点' }));
    expect(await screen.findByText('说法标题第 2 条')).toBeInTheDocument();
    fireEvent.click(screen.getByTestId('history-back'));
    expect(await screen.findByText('说法标题第 1 条')).toBeInTheDocument();
    expect(screen.getByTestId('location').textContent).toBe('/?q=%E7%96%AB%E8%8B%97');
    // Give a second event the chance to be sent before checking it was not.
    await new Promise((r) => setTimeout(r, 50));
    expect(events(m.calls, 'search_submitted')).toHaveLength(1);
  });

  it('the side column stays mounted from loading to no result, so a click on 发起核实 is not lost', async () => {
    let release!: () => void;
    const held = new Promise<void>((r) => (release = r));
    mockFetch({
      [SEARCH]: async () => {
        await held;
        return json(200, page([], 1, false, 0));
      },
      [EVENTS]: accepted,
    });
    renderApp('/?q=abc');
    const guide = await screen.findByTestId('start-claim');
    release();
    await waitFor(() => expect(guide).toHaveAttribute('data-highlight', 'true'));
    expect(guide.isConnected).toBe(true);
  });

  it('a hand-edited ?q= over 100 characters sends nothing and keeps the side column', async () => {
    const m = mockFetch({});
    renderApp(`/?q=${encodeURIComponent('字'.repeat(101))}`);
    expect(await screen.findByText('关键词最多 100 个字')).toBeInTheDocument();
    expect(screen.getByTestId('start-claim')).toBeInTheDocument();
    expect(m.to('GET', '/api/v1/claims')).toHaveLength(0);
  });

  it('none with can_create false: no guide box and no hint to use it (E56)', async () => {
    mockFetch({
      [LOOKUP]: () =>
        json(200, { result_type: 'none', exact: [], candidates: [], can_create: false, url_hash: null }),
    });
    renderApp(`/?url=${encodeURIComponent('https://example.com/a')}`);
    expect(await screen.findByTestId('lookup-none')).toHaveTextContent(/^暂无说法。$/);
    expect(screen.queryByTestId('start-claim')).toBeNull();
    expect(screen.queryByRole('button', { name: '发起核实' })).toBeNull();
  });
});

describe('FR-CL-2 keyword search', () => {
  it('sends the trimmed keyword, lists the results and records search_submitted without the keyword', async () => {
    const m = mockFetch({
      [SEARCH]: () => json(200, page([claim(1), claim(2)], 1, false, 2)),
      [EVENTS]: accepted,
    });
    renderApp('/');
    fireEvent.change(await keywordBox(), { target: { value: '  疫苗 副作用  ' } });
    fireEvent.click(screen.getByRole('button', { name: /搜\s*索/ }));
    expect(await screen.findByText('说法标题第 1 条')).toBeInTheDocument();
    expect(screen.getByText('说法标题第 2 条')).toBeInTheDocument();
    const call = m.to('GET', '/api/v1/claims')[0]!;
    expect(call.query.get('q')).toBe('疫苗 副作用');
    expect(call.query.get('page')).toBe('1');
    expect(call.auth).toBeNull();
    expect(screen.getByTestId('location').textContent).toBe(`/?${new URLSearchParams({ q: '疫苗 副作用' })}`);
    await waitFor(() => expect(events(m.calls, 'search_submitted')).toHaveLength(1));
    const ev = events(m.calls, 'search_submitted')[0]!;
    expect(ev.props).toEqual({ keyword_length: 6, result_count: 2 });
    // Spec 12.4: the search text itself is never reported.
    expect(JSON.stringify(m.to('POST', '/api/v1/events'))).not.toContain('疫苗');
  });

  it('an empty keyword sends nothing', async () => {
    const m = mockFetch({});
    renderApp('/');
    fireEvent.change(await keywordBox(), { target: { value: '    ' } });
    fireEvent.click(screen.getByRole('button', { name: /搜\s*索/ }));
    expect(await screen.findByText('请输入关键词')).toBeInTheDocument();
    expect(m.to('GET', '/api/v1/claims')).toHaveLength(0);
  });

  it('opens with the search in the address and pages with has_more', async () => {
    const m = mockFetch({
      [SEARCH]: (c) => {
        const p = Number(c.query.get('page'));
        return json(200, page([claim(p)], p, p < 2));
      },
      [EVENTS]: accepted,
    });
    renderApp('/?q=%E7%96%AB%E8%8B%97');
    expect(await screen.findByText('说法标题第 1 条')).toBeInTheDocument();
    expect(await keywordBox()).toHaveValue('疫苗');
    fireEvent.click(screen.getByRole('button', { name: /下一页/ }));
    expect(await screen.findByText('说法标题第 2 条')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /下一页/ })).toBeDisabled();
    expect(m.to('GET', '/api/v1/claims').map((c) => c.query.get('page'))).toEqual(['1', '2']);
    // Opening a link and paging are not submits: no search_submitted.
    expect(events(m.calls, 'search_submitted')).toHaveLength(0);
  });

  it('every submit records one search_submitted, also the same keyword again', async () => {
    const m = mockFetch({ [SEARCH]: () => json(200, page([claim(1)], 1, false, 1)), [EVENTS]: accepted });
    renderApp('/');
    fireEvent.change(await keywordBox(), { target: { value: '疫苗' } });
    fireEvent.click(screen.getByRole('button', { name: /搜\s*索/ }));
    await waitFor(() => expect(events(m.calls, 'search_submitted')).toHaveLength(1));
    fireEvent.click(screen.getByRole('button', { name: /搜\s*索/ }));
    await waitFor(() => expect(events(m.calls, 'search_submitted')).toHaveLength(2));
  });

  it('refuses a keyword over 100 characters with a message instead of cutting it', async () => {
    const m = mockFetch({});
    renderApp('/');
    const box = await keywordBox();
    expect(box).not.toHaveAttribute('maxlength');
    fireEvent.change(box, { target: { value: '字'.repeat(101) } });
    fireEvent.click(screen.getByRole('button', { name: /搜\s*索/ }));
    expect(await screen.findByText('关键词最多 100 个字')).toBeInTheDocument();
    expect(m.to('GET', '/api/v1/claims')).toHaveLength(0);
  });

  it('the boxes follow the address on browser Back', async () => {
    mockFetch({
      [SEARCH]: (c) => json(200, page([claim(c.query.get('q') === 'A词' ? 1 : 2)])),
      [EVENTS]: accepted,
    });
    renderApp('/');
    fireEvent.change(await keywordBox(), { target: { value: 'A词' } });
    fireEvent.click(screen.getByRole('button', { name: /搜\s*索/ }));
    await screen.findByText('说法标题第 1 条');
    fireEvent.change(await keywordBox(), { target: { value: 'B词' } });
    fireEvent.click(screen.getByRole('button', { name: /搜\s*索/ }));
    await screen.findByText('说法标题第 2 条');
    fireEvent.click(screen.getByTestId('history-back'));
    expect(await screen.findByText('说法标题第 1 条')).toBeInTheDocument();
    expect(await keywordBox()).toHaveValue('A词');
  });

  it('no result: 没有找到和“…”相关的说法, and the outlined entry to start a verification; a guest gets the login prompt', async () => {
    const m = mockFetch({ [SEARCH]: () => json(200, page([], 1, false, 0)), [EVENTS]: accepted });
    renderApp('/');
    // Before a search the guide box is the plain one.
    expect(await screen.findByTestId('start-claim')).toHaveTextContent('想查的说法不在这里？');
    expect(screen.getByTestId('start-claim')).not.toHaveAttribute('data-highlight');
    fireEvent.change(await keywordBox(), { target: { value: '没有' } });
    fireEvent.click(screen.getByRole('button', { name: /搜\s*索/ }));
    expect(await screen.findByText('没有找到和“没有”相关的说法')).toBeInTheDocument();
    expect(screen.getByText('可以在右侧把它提交为新的核实。')).toBeInTheDocument();
    expect(screen.getByTestId('start-claim')).toHaveAttribute('data-highlight', 'true');
    expect(screen.getByTestId('start-claim')).toHaveTextContent('没找到？发起一次核实');
    expect(screen.getByTestId('start-claim')).toHaveTextContent('把“没有”提交为新说法');
    fireEvent.click(within(screen.getByTestId('start-claim')).getByRole('button', { name: '发起核实' }));
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    await waitFor(() => expect(events(m.calls, 'login_prompted')).toHaveLength(1));
    expect(events(m.calls, 'login_prompted')[0]).toMatchObject({ props: { trigger: 'create_claim' } });
    expect(events(m.calls, 'search_submitted')[0]).toMatchObject({ props: { result_count: 0 } });
  });

  it('a signed-in user goes from no result to the create page with the keyword as the draft title', async () => {
    signedIn({ [SEARCH]: () => json(200, page([])), [EVENTS]: accepted });
    renderApp('/?q=%E6%96%B0%E8%AF%B4%E6%B3%95%E6%A0%87%E9%A2%98');
    await screen.findByTestId('user-entry');
    fireEvent.click(await screen.findByRole('button', { name: '发起核实' }));
    await waitFor(() =>
      expect(screen.getByTestId('location').textContent).toBe(
        `/claims/new?title=${encodeURIComponent('新说法标题')}`,
      ),
    );
    expect(await screen.findByRole('textbox', { name: '说法标题' })).toHaveValue('新说法标题');
  });

  it('E36 a fallback answer (pg_trgm, total unknown) is shown the same way', async () => {
    mockFetch({ [SEARCH]: () => json(200, page([claim(1)], 1, true, null)), [EVENTS]: accepted });
    renderApp('/?q=abc');
    expect(await screen.findByText('说法标题第 1 条')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /下一页/ })).toBeEnabled();
  });

  it('a 429 shows the wait time', async () => {
    mockFetch({
      [SEARCH]: () => apiError(429, 'RATE_LIMITED', '请求过于频繁', {}, { 'Retry-After': '30' }),
      [EVENTS]: accepted,
    });
    renderApp('/?q=abc');
    expect(await screen.findByText('请求过于频繁（请 30 秒后再试）')).toBeInTheDocument();
  });

  it('a 503 of the full search fallback shows the server message (CI-B-035 (1))', async () => {
    // The fallback answers 503 SERVICE_UNAVAILABLE with Retry-After: 1 when its slots are full; 429 stays for rate
    // limits. Queries retry a 5xx once (App.tsx), so the search is sent twice before the box shows.
    const mock = mockFetch({
      [SEARCH]: () =>
        apiError(503, 'SERVICE_UNAVAILABLE', '搜索服务繁忙，请稍后再试', {}, { 'Retry-After': '1' }),
      [EVENTS]: accepted,
    });
    renderApp('/?q=abc');
    const box = await screen.findByTestId('query-error', {}, { timeout: 4000 });
    // The server's own message, without a wait suffix (that is for 429 only).
    expect(box).toHaveTextContent('搜索服务繁忙，请稍后再试');
    expect(box).not.toHaveTextContent('秒后再试）');
    expect(within(box).getByRole('button', { name: /重\s*试/ })).toBeInTheDocument();
    expect(mock.to('GET', '/api/v1/claims')).toHaveLength(2);
  });
});

describe('FR-CL-2 URL query', () => {
  it('asks for a full URL and sends nothing when it does not start with http or https', async () => {
    const m = mockFetch({});
    renderApp('/');
    fireEvent.change(await urlBox(), { target: { value: 'example.com/news/1' } });
    fireEvent.click(screen.getByRole('button', { name: /查\s*找/ }));
    expect(await screen.findByText('请输入完整网址')).toBeInTheDocument();
    expect(m.to('POST', '/api/v1/claims/lookup')).toHaveLength(0);
  });

  it('refuses a pasted URL over 2048 characters with a message instead of cutting it', async () => {
    const m = mockFetch({});
    renderApp('/');
    const box = await urlBox();
    // A native maxlength would cut the paste silently, and a cut URL is another URL.
    expect(box).not.toHaveAttribute('maxlength');
    fireEvent.change(box, { target: { value: `https://example.com/${'a'.repeat(2100)}` } });
    fireEvent.click(screen.getByRole('button', { name: /查\s*找/ }));
    expect(await screen.findByText('网址最长 2048 个字符')).toBeInTheDocument();
    expect(m.to('POST', '/api/v1/claims/lookup')).toHaveLength(0);
  });

  it('sends the URL with its domain_hash and shows the claims bound to it (exact)', async () => {
    const m = mockFetch({
      [LOOKUP]: () =>
        json(200, {
          result_type: 'exact',
          exact: [claim(1)],
          candidates: [],
          can_create: true,
          url_hash: 'x',
        }),
    });
    renderApp('/');
    fireEvent.change(await urlBox(), { target: { value: ' https://www.example.com/news/1?utm_source=a ' } });
    fireEvent.click(screen.getByRole('button', { name: /查\s*找/ }));
    expect(await screen.findByTestId('lookup-exact')).toHaveTextContent('说法标题第 1 条');
    const call = m.to('POST', '/api/v1/claims/lookup')[0]!;
    // domain_hash of example.com, from testdata/url_normalize.json.
    expect(call.body).toEqual({
      url: 'https://www.example.com/news/1?utm_source=a',
      domain_hash: 'a379a6f6eeafb9a5',
    });
    expect(call.auth).toBeNull();
  });

  it('related: lists the candidates by rank with their similarity, plus the entry to start one', async () => {
    mockFetch({
      [LOOKUP]: () =>
        json(200, {
          result_type: 'related',
          exact: [],
          candidates: [
            { claim: claim(2), similarity: 0.61, rank: 2, basis: 'title' },
            { claim: claim(1), similarity: 0.83, rank: 1, basis: 'snippet' },
          ],
          can_create: true,
          url_hash: 'x',
        }),
    });
    renderApp(`/?url=${encodeURIComponent('https://example.com/a')}`);
    const box = await screen.findByTestId('lookup-related');
    const cards = within(box).getAllByTestId('claim-card');
    expect(cards[0]).toHaveTextContent('说法标题第 1 条');
    expect(cards[0]).toHaveTextContent('相似度 83%');
    expect(cards[1]).toHaveTextContent('相似度 61%');
    expect(screen.getByTestId('start-claim')).toBeInTheDocument();
  });

  it('none: 暂无说法 and the entry carries the URL to the create page', async () => {
    signedIn({
      [LOOKUP]: () =>
        json(200, { result_type: 'none', exact: [], candidates: [], can_create: true, url_hash: null }),
    });
    renderApp(`/?url=${encodeURIComponent('https://example.com/a')}`);
    await screen.findByTestId('user-entry');
    expect(await screen.findByTestId('lookup-none')).toHaveTextContent('暂无说法');
    fireEvent.click(screen.getByRole('button', { name: '发起核实' }));
    await waitFor(() =>
      expect(screen.getByTestId('location').textContent).toBe(
        `/claims/new?source_url=${encodeURIComponent('https://example.com/a')}`,
      ),
    );
  });

  it('CI-B-036 related claims unavailable: says so with 重试, not 暂无说法; the entry is not outlined', async () => {
    let n = 0;
    const m = mockFetch({
      [LOOKUP]: () =>
        json(200, {
          result_type: 'none',
          exact: [],
          candidates: [],
          can_create: true,
          url_hash: null,
          ...(++n === 1 ? { similar_unavailable: true } : {}),
        }),
    });
    renderApp(`/?url=${encodeURIComponent('https://example.com/a')}`);
    const box = await screen.findByTestId('lookup-similar-unavailable');
    expect(box).toHaveTextContent('可能相关暂时不可用，请稍后重试');
    expect(screen.queryByTestId('lookup-none')).toBeNull();
    expect(screen.queryByText(/暂无说法/)).toBeNull();
    expect(screen.getByTestId('start-claim')).not.toHaveAttribute('data-highlight');
    fireEvent.click(within(box).getByRole('button', { name: /重\s*试/ }));
    expect(await screen.findByTestId('lookup-none')).toHaveTextContent('暂无说法');
    expect(m.to('POST', '/api/v1/claims/lookup')).toHaveLength(2);
  });

  it('CI-B-036 coming back to a URL whose related claims were unavailable asks the server again', async () => {
    let n = 0;
    const m = mockFetch({
      [LOOKUP]: () =>
        json(200, {
          result_type: 'none',
          exact: [],
          candidates: [],
          can_create: true,
          url_hash: null,
          ...(++n === 1 ? { similar_unavailable: true } : {}),
        }),
    });
    renderApp(`/?url=${encodeURIComponent('https://example.com/a')}`);
    await screen.findByTestId('lookup-similar-unavailable');
    fireEvent.change(await urlBox(), { target: { value: 'https://example.com/b' } });
    fireEvent.click(screen.getByRole('button', { name: /查\s*找/ }));
    expect(await screen.findByTestId('lookup-none')).toBeInTheDocument();
    fireEvent.click(screen.getByTestId('history-back'));
    // the unavailable answer for /a is not reused for 30 s: /a is asked again and now answers none
    await waitFor(() => expect(m.to('POST', '/api/v1/claims/lookup')).toHaveLength(3));
    expect((m.to('POST', '/api/v1/claims/lookup')[2]!.body as { url: string }).url).toBe(
      'https://example.com/a',
    );
    expect(await screen.findByTestId('lookup-none')).toBeInTheDocument();
  });

  it('unverifiable: 暂不核实 and no entry to start one', async () => {
    mockFetch({
      [LOOKUP]: () =>
        json(200, {
          result_type: 'unverifiable',
          exact: [],
          candidates: [],
          can_create: false,
          url_hash: null,
        }),
    });
    renderApp(`/?url=${encodeURIComponent('https://shop.example.com/item/1')}`);
    expect(await screen.findByTestId('lookup-unverifiable')).toHaveTextContent('暂不核实');
    expect(screen.queryByRole('button', { name: '发起核实' })).toBeNull();
  });

  it('a server error shows 暂时无法查询，请稍后重试', async () => {
    mockFetch({ [LOOKUP]: () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用') });
    renderApp(`/?url=${encodeURIComponent('https://example.com/a')}`);
    expect(await screen.findByText('暂时无法查询，请稍后重试', {}, { timeout: 3000 })).toBeInTheDocument();
  });

  it('a hand-edited ?url= that is not a full URL sends nothing', async () => {
    const m = mockFetch({});
    renderApp('/?url=javascript%3Aalert(1)');
    expect(await screen.findByText('请输入完整网址')).toBeInTheDocument();
    expect(m.to('POST', '/api/v1/claims/lookup')).toHaveLength(0);
  });
});

// Ant Design form submits with validation and a Select are slow in jsdom (several seconds under a parallel
// run); the tests are not waiting on anything, so they get a longer timeout.
describe('FR-CL-2 create a claim', { timeout: 20_000 }, () => {
  const CREATE = 'POST /api/v1/claims';
  const created = () => json(201, detail({ claim: claim(9, { title: '新的说法标题' }) }));

  async function fill(title: string, domain = '健康', url?: string) {
    fireEvent.change(await screen.findByRole('textbox', { name: '说法标题' }), { target: { value: title } });
    fireEvent.click(
      within(screen.getByRole('group', { name: '领域' })).getByRole('button', { name: domain }),
    );
    if (url !== undefined)
      fireEvent.change(screen.getByRole('textbox', { name: '网址（可选）' }), { target: { value: url } });
  }

  it('E14 a guest who opens the create page sees the login prompt (trigger create_claim)', async () => {
    const m = mockFetch({ [EVENTS]: accepted });
    renderApp('/claims/new');
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    await waitFor(() => expect(events(m.calls, 'login_prompted')).toHaveLength(1));
    expect(events(m.calls, 'login_prompted')[0]).toMatchObject({ props: { trigger: 'create_claim' } });
    expect(m.to('POST', '/api/v1/claims')).toHaveLength(0);
  });

  it('creates with an Idempotency-Key and via web, then opens the new claim', async () => {
    const m = signedIn({ [SEARCH]: () => json(200, page([])), [CREATE]: created });
    renderApp('/claims/new');
    await fill('  新的说法标题  ', '健康', 'https://example.com/a');
    fireEvent.click(screen.getByRole('button', { name: /发\s*起/ }));
    await waitFor(() => expect(screen.getByTestId('location').textContent).toBe(`/claims/${claim(9).id}`));
    const post = m.to('POST', '/api/v1/claims')[0]!;
    expect(post.body).toEqual({
      title: '新的说法标题',
      domain: 'health',
      source_url: 'https://example.com/a',
      via: 'web',
    });
    expect(post.headers.get('Idempotency-Key')).toMatch(/^[A-Za-z0-9_-]{8,64}$/);
    expect(post.auth).toBe('Bearer access-2');
    // The similar-claims check searched the trimmed title first.
    expect(m.to('GET', '/api/v1/claims')[0]!.query.get('q')).toBe('新的说法标题');
  });

  it('E30 while the title is typed, similar claims appear above the submit button; go there or create anyway', async () => {
    const m = signedIn({ [SEARCH]: () => json(200, page([claim(1), claim(2)])), [CREATE]: created });
    renderApp('/claims/new');
    await fill('说法标题第一条');
    // No click: the lookup runs after a pause in typing.
    const box = await screen.findByTestId('similar-claims');
    expect(box).toHaveTextContent('已有相似说法，先看看');
    expect(within(box).getByRole('link', { name: '说法标题第 1 条' })).toHaveAttribute(
      'href',
      `/claims/${claim(1).id}`,
    );
    // The list sits above the submit button.
    const button = screen.getByRole('button', { name: '仍然发起' });
    expect(box.compareDocumentPosition(button) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(m.to('POST', '/api/v1/claims')).toHaveLength(0);
    fireEvent.click(button);
    await waitFor(() => expect(m.to('POST', '/api/v1/claims')).toHaveLength(1));
    // The same title is not searched twice.
    expect(m.to('GET', '/api/v1/claims')).toHaveLength(1);
  });

  it('E30 a submit before the lookup answered waits for it and stops to show the list', async () => {
    let answer!: () => void;
    const held = new Promise<void>((r) => (answer = r));
    const m = signedIn({
      [SEARCH]: () => held.then(() => json(200, page([claim(1)]))),
      [CREATE]: created,
    });
    renderApp('/claims/new');
    await fill('说法标题第一条');
    fireEvent.click(screen.getByRole('button', { name: /^发\s*起$/ }));
    await waitFor(() => expect(m.to('GET', '/api/v1/claims')).toHaveLength(1));
    answer();
    expect(await screen.findByTestId('similar-claims')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: '仍然发起' })).toBeInTheDocument();
    expect(m.to('POST', '/api/v1/claims')).toHaveLength(0);
    expect(m.to('GET', '/api/v1/claims')).toHaveLength(1);
  });

  it('E30 a URL typed in the form is looked up: claims bound to it, then related ones', async () => {
    const m = signedIn({
      [SEARCH]: () => json(200, page([])),
      [LOOKUP]: () =>
        json(200, {
          result_type: 'exact',
          exact: [claim(3)],
          candidates: [{ claim: claim(4), similarity: 0.8, rank: 1, basis: 'title' }],
          can_create: true,
          url_hash: 'x',
        }),
      [CREATE]: created,
    });
    renderApp('/claims/new');
    await screen.findByRole('textbox', { name: '说法标题' });
    fireEvent.change(screen.getByRole('textbox', { name: '网址（可选）' }), {
      target: { value: 'https://www.example.com/a' },
    });
    const box = await screen.findByTestId('similar-claims');
    expect(
      within(box)
        .getAllByRole('link')
        .map((a) => a.textContent),
    ).toEqual(['说法标题第 3 条', '说法标题第 4 条']);
    const sent = m.to('POST', '/api/v1/claims/lookup')[0]!.body as { url: string; domain_hash: string };
    expect(sent.url).toBe('https://www.example.com/a');
    expect(sent.domain_hash).toMatch(/^[0-9a-f]{16}$/);
    expect(m.to('POST', '/api/v1/claims')).toHaveLength(0);
  });

  it('CI-B-036 the URL lookup without its related claims says so with 重试 and does not block creating', async () => {
    let n = 0;
    const m = signedIn({
      [SEARCH]: () => json(200, page([])),
      [LOOKUP]: () =>
        json(200, {
          result_type: 'exact',
          exact: [claim(3)],
          candidates: [],
          can_create: true,
          url_hash: 'x',
          ...(++n === 1 ? { similar_unavailable: true } : {}),
        }),
      [CREATE]: created,
    });
    renderApp('/claims/new');
    await screen.findByRole('textbox', { name: '说法标题' });
    fireEvent.change(screen.getByRole('textbox', { name: '网址（可选）' }), {
      target: { value: 'https://www.example.com/a' },
    });
    const note = await screen.findByTestId('similar-unavailable');
    expect(note).toHaveTextContent('可能相关暂时不可用，请稍后重试');
    // the exact match is complete and still listed
    expect(within(screen.getByTestId('similar-claims')).getByRole('link')).toHaveTextContent(
      '说法标题第 3 条',
    );
    fireEvent.click(within(note).getByRole('button', { name: /重\s*试/ }));
    await waitFor(() => expect(screen.queryByTestId('similar-unavailable')).toBeNull());
    expect(m.to('POST', '/api/v1/claims/lookup')).toHaveLength(2);
  });

  it('CI-B-036 an unavailable answer is not kept for 60 s: the same URL typed again is asked again', async () => {
    const m = signedIn({
      [SEARCH]: () => json(200, page([])),
      [LOOKUP]: (c) =>
        json(200, {
          result_type: 'none',
          exact: [],
          candidates: [],
          can_create: true,
          url_hash: null,
          ...((c.body as { url: string }).url.endsWith('/a') ? { similar_unavailable: true } : {}),
        }),
      [CREATE]: created,
    });
    renderApp('/claims/new');
    await screen.findByRole('textbox', { name: '说法标题' });
    const urlField = () => screen.getByRole('textbox', { name: '网址（可选）' });
    fireEvent.change(urlField(), { target: { value: 'https://www.example.com/a' } });
    await screen.findByTestId('similar-unavailable');
    fireEvent.change(urlField(), { target: { value: 'https://www.example.com/b' } });
    await waitFor(() => expect(m.to('POST', '/api/v1/claims/lookup')).toHaveLength(2));
    fireEvent.change(urlField(), { target: { value: 'https://www.example.com/a' } });
    await waitFor(() => expect(m.to('POST', '/api/v1/claims/lookup')).toHaveLength(3));
  });

  it('E30 a list from the URL alone does not skip the title lookup: a submit waits for it and stops', async () => {
    let answer!: () => void;
    const held = new Promise<void>((r) => (answer = r));
    const m = signedIn({
      [SEARCH]: () => held.then(() => json(200, page([claim(1)]))),
      [LOOKUP]: () =>
        json(200, {
          result_type: 'exact',
          exact: [claim(3)],
          candidates: [],
          can_create: true,
          url_hash: 'x',
        }),
      [CREATE]: created,
    });
    renderApp('/claims/new');
    await screen.findByRole('textbox', { name: '说法标题' });
    fireEvent.change(screen.getByRole('textbox', { name: '网址（可选）' }), {
      target: { value: 'https://example.com/a' },
    });
    await screen.findByTestId('similar-claims');
    await fill('说法标题第一条');
    // The URL list is on screen, so the button reads 「仍然发起」; the title lookup has not answered.
    fireEvent.click(screen.getByRole('button', { name: '仍然发起' }));
    await waitFor(() => expect(m.to('GET', '/api/v1/claims')).toHaveLength(1));
    answer();
    const box = await screen.findByTestId('similar-claims');
    await waitFor(() =>
      expect(within(box).getByRole('link', { name: '说法标题第 1 条' })).toBeInTheDocument(),
    );
    expect(m.to('POST', '/api/v1/claims')).toHaveLength(0);
  });

  it('E33 Enter twice while the first submit runs sends one create request', async () => {
    let answer!: () => void;
    const held = new Promise<void>((r) => (answer = r));
    const m = signedIn({ [SEARCH]: () => json(200, page([])), [CREATE]: () => held.then(created) });
    renderApp('/claims/new');
    await fill('新的说法标题');
    await waitFor(() => expect(m.to('GET', '/api/v1/claims')).toHaveLength(1));
    const form = screen.getByRole('button', { name: /^发\s*起$/ }).closest('form')!;
    fireEvent.submit(form);
    await waitFor(() => expect(m.to('POST', '/api/v1/claims')).toHaveLength(1));
    fireEvent.submit(form);
    fireEvent.submit(form);
    await new Promise((r) => setTimeout(r, 200));
    answer();
    await waitFor(() => expect(screen.getByTestId('location').textContent).toBe(`/claims/${claim(9).id}`));
    expect(m.to('POST', '/api/v1/claims')).toHaveLength(1);
  });

  it('E30 a failed lookup never blocks creating', async () => {
    const m = signedIn({
      [SEARCH]: () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用'),
      [CREATE]: created,
    });
    renderApp('/claims/new');
    await fill('新的说法标题');
    fireEvent.click(screen.getByRole('button', { name: /^发\s*起$/ }));
    await waitFor(() => expect(m.to('POST', '/api/v1/claims')).toHaveLength(1));
    expect(screen.queryByTestId('similar-claims')).toBeNull();
  });

  it('E30 a title of 101 to 120 characters is checked by its first 100 (the q limit)', async () => {
    const m = signedIn({ [SEARCH]: () => json(200, page([claim(1)])), [CREATE]: created });
    renderApp('/claims/new');
    const title = '长'.repeat(110);
    await fill(title);
    expect(await screen.findByTestId('similar-claims')).toBeInTheDocument();
    expect(m.to('GET', '/api/v1/claims')[0]!.query.get('q')).toBe('长'.repeat(100));
    expect(m.to('POST', '/api/v1/claims')).toHaveLength(0);
  });

  it('a carried-over URL over 2048 characters is not cut: the field refuses it', async () => {
    const m = signedIn({});
    const long = `https://example.com/${'a'.repeat(2100)}`;
    renderApp(`/claims/new?source_url=${encodeURIComponent(long)}`);
    const box = await screen.findByRole('textbox', { name: '网址（可选）' });
    expect(box).toHaveValue(long);
    expect(box).not.toHaveAttribute('maxlength');
    await fill('新的说法标题');
    fireEvent.click(screen.getByRole('button', { name: /发\s*起/ }));
    expect(await screen.findByText('网址最长 2048 个字符')).toBeInTheDocument();
    expect(m.to('POST', '/api/v1/claims')).toHaveLength(0);
  });

  it('E30 changing the title after the warning checks the new title again', async () => {
    const m = signedIn({
      [SEARCH]: [() => json(200, page([claim(1)])), () => json(200, page([]))],
      [CREATE]: created,
    });
    renderApp('/claims/new');
    await fill('说法标题第一条');
    await screen.findByTestId('similar-claims');
    fireEvent.change(screen.getByRole('textbox', { name: '说法标题' }), {
      target: { value: '另一个说法标题' },
    });
    // The old list goes at once; the new title is looked up after the pause.
    expect(screen.queryByTestId('similar-claims')).toBeNull();
    await waitFor(() => expect(m.to('GET', '/api/v1/claims')).toHaveLength(2));
    fireEvent.click(screen.getByRole('button', { name: /^发\s*起$/ }));
    await waitFor(() => expect(m.to('POST', '/api/v1/claims')).toHaveLength(1));
    expect(m.to('GET', '/api/v1/claims').map((c) => c.query.get('q'))).toEqual([
      '说法标题第一条',
      '另一个说法标题',
    ]);
  });

  it('checks the fields before sending: title 5 to 120, domain required, URL http or https', async () => {
    const m = signedIn({});
    renderApp('/claims/new');
    fireEvent.change(await screen.findByRole('textbox', { name: '说法标题' }), {
      target: { value: '  四个字啊  ' },
    });
    fireEvent.change(screen.getByRole('textbox', { name: '网址（可选）' }), {
      target: { value: 'ftp://x.com' },
    });
    fireEvent.click(screen.getByRole('button', { name: /发\s*起/ }));
    expect(await screen.findByText('标题需要 5 到 120 个字')).toBeInTheDocument();
    expect(screen.getByText('请选择领域')).toBeInTheDocument();
    expect(screen.getByText('请输入完整网址')).toBeInTheDocument();
    expect(m.to('GET', '/api/v1/claims')).toHaveLength(0);
    expect(m.to('POST', '/api/v1/claims')).toHaveLength(0);
  });

  it('a retry after a network error reuses the Idempotency-Key; changed content gets a new one', async () => {
    const m = signedIn({
      [SEARCH]: () => json(200, page([])),
      [CREATE]: [
        () => Promise.reject(new TypeError('Failed to fetch')),
        () =>
          apiError(400, 'VALIDATION_FAILED', '填写的内容不符合要求', {
            details: { fields: [{ field: 'title', message: '标题包含不允许的字符' }] },
          }),
        created,
      ],
    });
    renderApp('/claims/new');
    await fill('新的说法标题');
    fireEvent.click(screen.getByRole('button', { name: /发\s*起/ }));
    expect(await screen.findByTestId('form-alert')).toHaveTextContent('网络连接失败');
    fireEvent.click(screen.getByRole('button', { name: /发\s*起/ }));
    // VALIDATION_FAILED lands on its field.
    expect(await screen.findByText('标题包含不允许的字符')).toBeInTheDocument();
    fireEvent.change(screen.getByRole('textbox', { name: '说法标题' }), {
      target: { value: '改过的说法标题' },
    });
    fireEvent.click(screen.getByRole('button', { name: /发\s*起/ }));
    await waitFor(() => expect(m.to('POST', '/api/v1/claims')).toHaveLength(3));
    const keys = m.to('POST', '/api/v1/claims').map((c) => c.headers.get('Idempotency-Key'));
    expect(keys[0]).toBe(keys[1]);
    expect(keys[2]).not.toBe(keys[1]);
  });

  it('E41 a banned account sees the reason and nothing is created', async () => {
    const m = signedIn({
      [SEARCH]: () => json(200, page([])),
      [CREATE]: () => apiError(403, 'ACCOUNT_BANNED', '账号已被封禁'),
    });
    renderApp('/claims/new');
    await fill('新的说法标题');
    fireEvent.click(screen.getByRole('button', { name: /发\s*起/ }));
    expect(await screen.findByTestId('form-alert')).toHaveTextContent('账号已被封禁');
    expect(m.to('POST', '/api/v1/claims')).toHaveLength(1);
    expect(screen.getByTestId('location').textContent).toBe('/claims/new');
  });
});
