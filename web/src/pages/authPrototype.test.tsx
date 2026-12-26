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

/** The 登录 / 注册 switch: its button labels and the one marked as the current page. */
function switchState() {
  const group = screen.getByTestId('auth-switch');
  const buttons = within(group).getAllByRole('button');
  return {
    labels: buttons.map((b) => b.textContent?.replace(/\s/g, '')),
    current: buttons
      .filter((b) => b.getAttribute('aria-current') === 'page')
      .map((b) => b.textContent?.replace(/\s/g, '')),
  };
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
    expect(switchState()).toEqual({ labels: ['登录', '注册'], current: ['登录'] });
    expect(fieldLabels()).toEqual(['邮箱或手机号', '密码（至少 8 位）']);
    expect(follows(screen.getByLabelText('密码'), submitButton('登录'))).toBe(true);
    expectNotBuilt();
  });

  it('register: the switch with 注册 current; 昵称, 邮箱, 手机号, 密码 (two contact fields, as the contract), 注册', async () => {
    mockFetch({});
    renderApp('/register');
    await expectIntro();
    expect(switchState()).toEqual({ labels: ['登录', '注册'], current: ['注册'] });
    expect(fieldLabels()).toEqual(['昵称', '邮箱', '手机号', '密码（至少 8 位）']);
    expect(screen.getByText('8 到 64 个字符，须同时包含字母和数字')).toBeInTheDocument();
    expect(follows(screen.getByLabelText('密码'), submitButton('注册'))).toBe(true);
    expectNotBuilt();
  });

  it('the switch goes to 注册 and back to 登录 and keeps ?redirect=', async () => {
    mockFetch({});
    renderApp(`/login${Q}`);
    await screen.findByTestId('auth-switch');
    fireEvent.click(within(screen.getByTestId('auth-switch')).getByRole('button', { name: /注\s*册/ }));
    await waitFor(() => expect(location()).toBe(`/register${Q}`));
    expect(await screen.findByLabelText('昵称')).toBeInTheDocument();
    fireEvent.click(within(screen.getByTestId('auth-switch')).getByRole('button', { name: /登\s*录/ }));
    await waitFor(() => expect(location()).toBe(`/login${Q}`));
    expect(screen.queryByLabelText('昵称')).toBeNull();
  });

  it('the switch drops a redirect to another site, as the old 注册 link did', async () => {
    mockFetch({});
    renderApp(`/login?redirect=${encodeURIComponent('https://evil.example/')}`);
    await screen.findByTestId('auth-switch');
    fireEvent.click(within(screen.getByTestId('auth-switch')).getByRole('button', { name: /注\s*册/ }));
    await waitFor(() => expect(location()).toBe('/register'));
  });

  it('a click on the current tab keeps the page and what was typed', async () => {
    mockFetch({});
    renderApp(`/login${Q}`);
    await screen.findByLabelText('邮箱或手机号');
    type('邮箱或手机号', 'a@example.com');
    fireEvent.click(within(screen.getByTestId('auth-switch')).getByRole('button', { name: /登\s*录/ }));
    expect(location()).toBe(`/login${Q}`);
    expect(screen.getByLabelText('邮箱或手机号')).toHaveValue('a@example.com');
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
  });
});
