import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { REFRESH_TOKEN_KEY } from '../auth/session';
import { claim, detail, page } from '../test/claims';
import { apiError, json, mockFetch, tokenPair, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);

const SEARCH = 'GET /api/v1/claims';
const CREATE = 'POST /api/v1/claims';

function createPage(handlers: Record<string, Handler | Handler[]> = {}) {
  localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
  return mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    [SEARCH]: () => json(200, page([])),
    ...handlers,
  });
}

const titleBox = () => screen.findByRole('textbox', { name: '说法标题' });
const domains = () => screen.getByRole('group', { name: '领域' });
const domainButton = (name: string) => within(domains()).getByRole('button', { name });

/** `a` comes before `b` in the document. */
function before(a: HTMLElement, b: HTMLElement) {
  return Boolean(a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING);
}

// Ant Design form submits are slow in jsdom under a parallel run; nothing here waits on a timer.
describe('FR-CL-2 发起核实 as the prototype Create.dc.html', { timeout: 20_000 }, () => {
  it('heading, the line under it, the fields in the prototype order, the rule line under the button', async () => {
    createPage();
    renderApp('/claims/new');
    const title = await titleBox();
    expect(screen.getByRole('heading', { level: 1, name: '发起核实' })).toBeInTheDocument();
    expect(
      screen.getByText('把一条可以查证的说法提交出来，大家一起投票、找证据。发起不花积分。'),
    ).toBeInTheDocument();
    const url = screen.getByRole('textbox', { name: '网址（可选）' });
    expect(url).toHaveAttribute('placeholder', '出现这条说法的网页地址，填了会自动关联到新说法');
    expect(title).toHaveAttribute('placeholder', '用一句话写清要核实的说法');
    const button = screen.getByRole('button', { name: '发起' });
    const rule = screen.getByTestId('create-rule');
    expect(rule).toHaveTextContent('发起即表示遵守社区规则：不涉及人肉搜索或他人隐私。');
    // 说法标题 → 领域 → 网址 → 发起 → rule line.
    expect(before(title, domains())).toBe(true);
    expect(before(domains(), url)).toBe(true);
    expect(before(url, button)).toBe(true);
    expect(before(button, rule)).toBe(true);
    // The prototype's demo button and the old select are gone.
    expect(screen.queryByRole('button', { name: /演示用/ })).toBeNull();
    expect(screen.queryByRole('combobox')).toBeNull();
  });

  it('the right column: 发起之后 in four steps (login users write), then 怎样写标题', async () => {
    createPage();
    renderApp('/claims/new');
    await titleBox();
    const aside = screen.getByTestId('after-create');
    const lines = Array.from(aside.children).map((e) => e.textContent);
    expect(lines).toEqual([
      '发起之后',
      '1. 生成说法页，登录用户都可以投可信度票、提交证据、评论。',
      '2. 填了网址的话，这个网页会关联到说法；之后别人打开同一网页，插件会显示它。',
      '3. 想更快查清，可以在说法页发悬赏，请人或 UTrust AI 核实。',
      '4. 证据足够后进入评审，先给出暂定结论，观察期后成为定论。',
      '怎样写标题',
      '写成一句可以判断真假的陈述，例如「本市本周末全城停水 48 小时」。不要写成问题，也不要带评价。',
    ]);
    // The form column comes first, so a phone shows the form above the help.
    expect(before(await titleBox(), aside)).toBe(true);
  });

  it('the line under the title counts characters as the server does (a surrogate pair is one)', async () => {
    createPage();
    renderApp('/claims/new');
    const count = () => screen.getByTestId('title-count');
    await titleBox();
    expect(count()).toHaveTextContent('0 / 120，至少 5 个字');
    fireEvent.change(await titleBox(), { target: { value: '喝咖啡会伤骨' } });
    expect(count()).toHaveTextContent('6 / 120，至少 5 个字');
    fireEvent.change(await titleBox(), { target: { value: '喝咖啡😀' } });
    expect(count()).toHaveTextContent('4 / 120，至少 5 个字');
    // Spaces around the title do not count (the check and the server trim them).
    fireEvent.change(await titleBox(), { target: { value: '   喝咖啡伤骨  ' } });
    expect(count()).toHaveTextContent('5 / 120，至少 5 个字');
  });

  it('typing stops at 120 characters, counted in code points: 125 emoji keep 120, not 60', async () => {
    createPage();
    renderApp('/claims/new');
    const box = await titleBox();
    fireEvent.change(box, { target: { value: '😀'.repeat(125) } });
    expect(box).toHaveValue('😀'.repeat(120));
    expect(screen.getByTestId('title-count')).toHaveTextContent('120 / 120，至少 5 个字');
  });

  it('four emoji are refused on the page (under 5 characters), as the server would', async () => {
    const m = createPage();
    renderApp('/claims/new');
    fireEvent.change(await titleBox(), { target: { value: '😀😀😀😀' } });
    fireEvent.click(domainButton('健康'));
    fireEvent.click(screen.getByRole('button', { name: '发起' }));
    expect(await screen.findByText('标题需要 5 到 120 个字')).toBeInTheDocument();
    expect(m.to('POST', '/api/v1/claims')).toHaveLength(0);
  });

  it('a title carried over from the search is counted from the start', async () => {
    createPage();
    renderApp(`/claims/new?title=${encodeURIComponent('新的说法标题')}`);
    expect(await titleBox()).toHaveValue('新的说法标题');
    expect(screen.getByTestId('title-count')).toHaveTextContent('6 / 120，至少 5 个字');
  });

  it('领域 is nine buttons in the spec order, none pressed; a click presses one and releases the other', async () => {
    createPage();
    renderApp('/claims/new');
    await titleBox();
    const buttons = within(domains()).getAllByRole('button');
    // No space inside a two-character label (Ant Design inserts one by default).
    expect(buttons.map((b) => b.textContent)).toEqual([
      '民生',
      '健康',
      '科技',
      '财经',
      '教育',
      '文体',
      '政治',
      '法治',
      '其他',
    ]);
    buttons.forEach((b) => expect(b).toHaveAttribute('aria-pressed', 'false'));
    fireEvent.click(domainButton('科技'));
    expect(domainButton('科技')).toHaveAttribute('aria-pressed', 'true');
    fireEvent.click(domainButton('文体'));
    expect(domainButton('文体')).toHaveAttribute('aria-pressed', 'true');
    expect(domainButton('科技')).toHaveAttribute('aria-pressed', 'false');
  });

  it('the pressed domain is the one sent', async () => {
    const m = createPage({ [CREATE]: () => json(201, detail({ claim: claim(9) })) });
    renderApp('/claims/new');
    fireEvent.change(await titleBox(), { target: { value: '新的说法标题' } });
    fireEvent.click(domainButton('健康'));
    fireEvent.click(domainButton('文体'));
    await waitFor(() => expect(m.to('GET', '/api/v1/claims')).toHaveLength(1));
    fireEvent.click(screen.getByRole('button', { name: '发起' }));
    await waitFor(() => expect(m.to('POST', '/api/v1/claims')).toHaveLength(1));
    expect(m.to('POST', '/api/v1/claims')[0]!.body).toMatchObject({ domain: 'culture_sports' });
  });

  it('without a domain the group shows 请选择领域 and nothing is sent', async () => {
    const m = createPage();
    renderApp('/claims/new');
    fireEvent.change(await titleBox(), { target: { value: '新的说法标题' } });
    fireEvent.click(screen.getByRole('button', { name: '发起' }));
    const error = await screen.findByText('请选择领域');
    expect(m.to('POST', '/api/v1/claims')).toHaveLength(0);
    // The group is marked invalid and points at its error, as the old select did.
    expect(domains()).toHaveAttribute('aria-invalid', 'true');
    const described = (domains().getAttribute('aria-describedby') ?? '').split(' ');
    expect(described.map((id) => document.getElementById(id)?.textContent ?? '').join(' ')).toContain(
      error.textContent!,
    );
    // Choosing a domain clears it.
    fireEvent.click(domainButton('健康'));
    await waitFor(() => expect(domains()).not.toHaveAttribute('aria-invalid', 'true'));
  });

  it('E30 each similar claim shows its domain and state on the right, as 「健康 · 暂定：属实」', async () => {
    createPage({
      [SEARCH]: () =>
        json(
          200,
          page([
            claim(1, { domain: 'livelihood', verdict_state: 'provisional', verdict: 'supported' }),
            claim(2),
          ]),
        ),
    });
    renderApp('/claims/new');
    fireEvent.change(await titleBox(), { target: { value: '说法标题第一条' } });
    const box = await screen.findByTestId('similar-claims');
    expect(box).toHaveTextContent('已有相似说法，先看看');
    const rows = within(box)
      .getAllByRole('link')
      .map((a) => a.parentElement!.textContent);
    expect(rows).toEqual(['说法标题第 1 条民生 · 暂定：属实', '说法标题第 2 条健康 · 尚无定论']);
    expect(box).toHaveTextContent('都不是你要的？可以继续发起。');
    expect(screen.getByRole('button', { name: '仍然发起' })).toBeInTheDocument();
  });

  it('a refusal is shown under the button, above the rule line', async () => {
    createPage({ [CREATE]: () => apiError(403, 'ACCOUNT_BANNED', '账号已被封禁') });
    renderApp('/claims/new');
    fireEvent.change(await titleBox(), { target: { value: '新的说法标题' } });
    fireEvent.click(domainButton('健康'));
    fireEvent.click(screen.getByRole('button', { name: '发起' }));
    const alert = await screen.findByTestId('form-alert');
    expect(alert).toHaveTextContent('账号已被封禁');
    expect(before(screen.getByRole('button', { name: '发起' }), alert)).toBe(true);
    expect(before(alert, screen.getByTestId('create-rule'))).toBe(true);
  });
});
