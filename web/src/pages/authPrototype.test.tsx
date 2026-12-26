import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { apiError, mockFetch } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);

const REDIRECT = '/claims/01HZ8K3M5Q7R9T1V3X5Z7B9D2F';
const Q = `?redirect=${encodeURIComponent(REDIRECT)}`;

const location = () => screen.getByTestId('location').textContent;

function type(label: string, value: string) {
  fireEvent.change(screen.getByLabelText(label), { target: { value } });
}

/** The 登录 / 注册 switch: its link labels and targets, and the one marked as the current page. */
function switchState() {
  const group = screen.getByRole('navigation', { name: '登录或注册' });
  const links = within(group).getAllByRole('link');
  return {
    labels: links.map((b) => b.textContent?.replace(/\s/g, '')),
    hrefs: links.map((b) => b.getAttribute('href')),
    current: links
      .filter((b) => b.getAttribute('aria-current') === 'page')
      .map((b) => b.textContent?.replace(/\s/g, '')),
  };
}

/** A plain left click on one link of the switch. */
function switchTo(name: '登录' | '注册') {
  const link = within(screen.getByTestId('auth-switch')).getByRole('link', {
    name: new RegExp(name.split('').join('\\s*')),
  });
  fireEvent.click(link, { button: 0 });
}

/** Form labels in document order. */
function fieldLabels() {
  return Array.from(document.querySelectorAll('.ant-form-item-label label')).map((l) => l.textContent);
}

/** The submit button of the form (the last button whose name is the given word). */
function submitButton(name: '登录' | '注册') {
  return screen.getAllByRole('button', { name: new RegExp(`^${name.split('').join('\\s*')}$`) }).at(-1)!;
}

function follows(a: Element, b: Element) {
  return Boolean(a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING);
}

async function expectIntro() {
  const intro = await screen.findByTestId('auth-intro');
  expect(within(intro).getByRole('heading', { level: 1 })).toHaveTextContent('先看证据，再下判断');
  expect(intro).toHaveTextContent(
    '有据是众包事实核查社区：每个说法都有来源、证据和评审，不靠转发数量定对错。',
  );
  expect(screen.getByTestId('auth-guest-note')).toHaveTextContent(
    '不登录也能浏览说法。投票、提交证据、发起悬赏、举报需要登录。',
  );
  expect(intro).toHaveTextContent('实名认证和领域认证在登录后的「认证申请」页办理，不是注册的必填项。');
  // The intro comes before the switch, as the prototype's left column.
  expect(follows(intro, screen.getByTestId('auth-switch'))).toBe(true);
}

/** Things the prototype shows and the contract lacks (CI-D-008): none of them is on the page. */
function expectNotBuilt() {
  expect(screen.queryByLabelText('验证码')).toBeNull();
  expect(screen.queryByRole('button', { name: /获取验证码/ })).toBeNull();
  expect(screen.queryByRole('checkbox')).toBeNull();
  expect(screen.queryByText(/用户协议/)).toBeNull();
  expect(screen.queryByText(/忘记密码/)).toBeNull();
  expect(screen.queryByText(/管理后台入口/)).toBeNull();
}

describe('FR-AC-1 login and register as the prototype (Login.dc.html)', () => {
  it('login: the intro on the left, the switch with 登录 current, the two fields, 登录', async () => {
    mockFetch({});
    renderApp('/login');
    await expectIntro();
    expect(switchState()).toEqual({
      labels: ['登录', '注册'],
      hrefs: ['/login', '/register'],
      current: ['登录'],
    });
    // The form column is a region named by a heading screen readers can reach (the prototype draws none).
    expect(screen.getByRole('region', { name: '登录' })).toContainElement(screen.getByLabelText('密码'));
    expect(screen.getByRole('heading', { level: 2, name: '登录' })).toBeInTheDocument();
    expect(fieldLabels()).toEqual(['邮箱或手机号', '密码']);
    // The prototype's 「（至少 8 位）」 is the help text, linked to the box, so the accessible name equals the label.
    expect(screen.getByText('至少 8 位')).toBeInTheDocument();
    expect(follows(screen.getByLabelText('密码'), submitButton('登录'))).toBe(true);
    expectNotBuilt();
  });

  it('register: the switch with 注册 current; 昵称, 邮箱, 手机号, 密码 (two contact fields, as the contract), 注册', async () => {
    mockFetch({});
    renderApp('/register');
    await expectIntro();
    expect(switchState()).toEqual({
      labels: ['登录', '注册'],
      hrefs: ['/login', '/register'],
      current: ['注册'],
    });
    expect(screen.getByRole('region', { name: '注册' })).toContainElement(screen.getByLabelText('昵称'));
    expect(fieldLabels()).toEqual(['昵称', '邮箱', '手机号', '密码']);
    expect(screen.getByText('8 到 64 个字符，须同时包含字母和数字')).toBeInTheDocument();
    expect(follows(screen.getByLabelText('密码'), submitButton('注册'))).toBe(true);
    expectNotBuilt();
  });

  it('the switch goes to 注册 and back to 登录 and keeps ?redirect=', async () => {
    mockFetch({});
    renderApp(`/login${Q}`);
    await screen.findByTestId('auth-switch');
    expect(switchState().hrefs).toEqual([`/login${Q}`, `/register${Q}`]);
    switchTo('注册');
    await waitFor(() => expect(location()).toBe(`/register${Q}`));
    expect(await screen.findByLabelText('昵称')).toBeInTheDocument();
    switchTo('登录');
    await waitFor(() => expect(location()).toBe(`/login${Q}`));
    expect(screen.queryByLabelText('昵称')).toBeNull();
  });

  it('the switch drops a redirect to another site, as the old 注册 link did', async () => {
    mockFetch({});
    renderApp(`/login?redirect=${encodeURIComponent('https://evil.example/')}`);
    await screen.findByTestId('auth-switch');
    expect(switchState().hrefs).toEqual(['/login', '/register']);
    switchTo('注册');
    await waitFor(() => expect(location()).toBe('/register'));
  });

  it('a click on the current tab adds no history entry and keeps what was typed', async () => {
    mockFetch({});
    renderApp(`/register${Q}`);
    switchTo('登录');
    await waitFor(() => expect(location()).toBe(`/login${Q}`));
    type('邮箱或手机号', 'a@example.com');
    switchTo('登录');
    expect(location()).toBe(`/login${Q}`);
    expect(screen.getByLabelText('邮箱或手机号')).toHaveValue('a@example.com');
    // One step back is the register page: the click on the current tab pushed nothing.
    fireEvent.click(screen.getByTestId('history-back'));
    await waitFor(() => expect(location()).toBe(`/register${Q}`));
  });

  it('a ctrl-click on the switch is left to the browser (new tab), the page stays', async () => {
    mockFetch({});
    renderApp(`/login${Q}`);
    await screen.findByTestId('auth-switch');
    const link = within(screen.getByTestId('auth-switch')).getByRole('link', { name: /注\s*册/ });
    // Record whether the page cancelled the click, then cancel it here (jsdom cannot open a tab).
    let cancelledByPage: boolean | undefined;
    const spy = (e: Event) => {
      cancelledByPage = e.defaultPrevented;
      e.preventDefault();
    };
    window.addEventListener('click', spy);
    fireEvent.click(link, { button: 0, ctrlKey: true });
    window.removeEventListener('click', spy);
    expect(cancelledByPage).toBe(false);
    expect(location()).toBe(`/login${Q}`);
  });

  it('login: the error is shown under the 登录 button, as the prototype', async () => {
    mockFetch({ 'POST /api/v1/auth/login': () => apiError(401, 'INVALID_CREDENTIALS', '账号或密码错误') });
    renderApp('/login');
    await screen.findByLabelText('邮箱或手机号');
    type('邮箱或手机号', 'a@example.com');
    type('密码', 'wrong-pass1'); // gitleaks:allow
    fireEvent.click(submitButton('登录'));
    const alert = await screen.findByTestId('form-alert');
    expect(alert).toHaveTextContent('账号或密码错误');
    expect(follows(submitButton('登录'), alert)).toBe(true);
  });

  it('register: a server error that has no field is shown under the 注册 button', async () => {
    mockFetch({
      'POST /api/v1/auth/register': () => apiError(429, 'RATE_LIMITED', '操作太频繁，请稍后再试'),
    });
    renderApp('/register');
    await screen.findByLabelText('昵称');
    type('昵称', '小明');
    type('邮箱', 'a@example.com');
    type('密码', 'abcd1234'); // gitleaks:allow
    fireEvent.click(submitButton('注册'));
    const alert = await screen.findByTestId('form-alert');
    expect(alert).toHaveTextContent('操作太频繁');
    expect(follows(submitButton('注册'), alert)).toBe(true);
    // The rule line stays below the button area, after the error too.
    expect(follows(alert, screen.getByTestId('register-points-rule'))).toBe(true);
  });

  it('register shows the plain line 积分不可提现，信誉分不能购买。 under 注册, no box (CI-D-008 (3)); login does not', async () => {
    mockFetch({});
    renderApp('/register');
    await screen.findByLabelText('昵称');
    const line = screen.getByTestId('register-points-rule');
    expect(line).toHaveTextContent(/^积分不可提现，信誉分不能购买。$/);
    expect(follows(submitButton('注册'), line)).toBe(true);
    expect(line.closest('.ant-alert')).toBeNull();
    switchTo('登录');
    await screen.findByLabelText('邮箱或手机号');
    expect(screen.queryByText('积分不可提现，信誉分不能购买。')).toBeNull();
  });
});
