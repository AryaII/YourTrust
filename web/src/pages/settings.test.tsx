import { act, fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { session } from '../api/client';
import type { components } from '../api/schema';
import { REFRESH_TOKEN_KEY, SESSION_USER_KEY } from '../auth/session';
import { MSG_SKIP_DUPLICATE, MSG_SKIP_INVALID } from '../lib/skipDomain';
import { USER, apiError, json, mockFetch, tokenPair, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';
import { conditionText } from '../lib/roleEligibility';
import { MSG_AUTO_HINT_NOTE, RULES_TEXT } from './SettingsPage';

beforeEach(resetAll);

type Settings = components['schemas']['Settings'];

const GET = 'GET /api/v1/settings';
const PUT = 'PUT /api/v1/settings';
const REVIEWER = 'POST /api/v1/settings/reviewer';
const ARBITRATOR = 'POST /api/v1/settings/arbitrator';

function settings(over: Partial<Settings> = {}): Settings {
  return {
    full_url_lookup: true,
    auto_hint: false,
    skip_domains: ['mail.example.com'],
    is_reviewer: false,
    is_arbitrator: false,
    ...over,
  };
}

const ME = {
  ...USER,
  reputation: [
    { domain: 'livelihood' as const, score: 82 },
    { domain: 'health' as const, score: 56 },
  ],
};

function signedIn(handlers: Record<string, Handler | Handler[]>) {
  localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
  return mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2, ME)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    ...handlers,
  });
}

const card = (role: 'reviewer' | 'arbitrator') => screen.findByTestId(`role-${role}`);

describe('FR-AC-6', () => {
  it('a guest gets the login prompt instead of the page', async () => {
    const m = mockFetch({ 'POST /api/v1/events': () => json(202, { accepted: 1 }) });
    renderApp('/settings');
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    expect(m.to('GET', '/api/v1/settings')).toHaveLength(0);
  });

  it('shows both roles as the prototype does: state, conditions with the best score, the shared rules', async () => {
    signedIn({ [GET]: () => json(200, settings()) });
    renderApp('/settings');
    const rv = await card('reviewer');
    expect(within(rv).getByText('未开通')).toBeInTheDocument();
    expect(within(rv).getByText('至少一个领域信誉 ≥ 60（你目前最高：民生 82）')).toBeInTheDocument();
    expect(within(rv).getByRole('button', { name: '申请开通' })).toBeEnabled();
    const ar = await card('arbitrator');
    expect(within(ar).getByText('已开通评审员（请先开通）')).toBeInTheDocument();
    expect(within(ar).getByText('已完成 5 次以上评审')).toBeInTheDocument();
    expect(screen.getByText(RULES_TEXT)).toBeInTheDocument();
  });

  it('switching the reviewer on sends enabled true and shows the new state from the answer', async () => {
    const m = signedIn({
      [GET]: () => json(200, settings()),
      [REVIEWER]: () => json(200, settings({ is_reviewer: true })),
    });
    renderApp('/settings');
    fireEvent.click(within(await card('reviewer')).getByRole('button', { name: '申请开通' }));
    expect(await screen.findByText('已开通评审员')).toBeInTheDocument();
    expect(m.to('POST', '/api/v1/settings/reviewer')[0]!.body).toEqual({ enabled: true });
    expect(within(await card('reviewer')).getByText('已开通')).toBeInTheDocument();
    expect(within(await card('arbitrator')).getByText('已开通评审员')).toBeInTheDocument();
  });

  it('not eligible: the server message naming every gap is shown, and nothing changes', async () => {
    const msg =
      '暂不满足仲裁员资格：需要至少一个领域信誉达到 80，目前最高 70，还差 10；需要完成 5 次评审，目前 2 次，还差 3 次';
    signedIn({
      [GET]: () => json(200, settings({ is_reviewer: true })),
      [ARBITRATOR]: () => apiError(403, 'FORBIDDEN', msg),
    });
    renderApp('/settings');
    fireEvent.click(within(await card('arbitrator')).getByRole('button', { name: '申请开通' }));
    expect(await screen.findByTestId('role-arbitrator-error')).toHaveTextContent(msg);
    expect(within(await card('arbitrator')).getByText('未开通')).toBeInTheDocument();
    expect(within(await card('arbitrator')).getByRole('button', { name: '申请开通' })).toBeEnabled();
  });

  it('leaving as reviewer while arbitrator asks first, then shows both off (仲裁员一并退出)', async () => {
    const m = signedIn({
      [GET]: () => json(200, settings({ is_reviewer: true, is_arbitrator: true })),
      [REVIEWER]: () => json(200, settings()),
    });
    renderApp('/settings');
    fireEvent.click(within(await card('reviewer')).getByRole('button', { name: '退出' }));
    expect(await screen.findByText('退出评审员时，仲裁员身份一并退出。确定退出吗？')).toBeInTheDocument();
    expect(m.to('POST', '/api/v1/settings/reviewer')).toHaveLength(0);
    fireEvent.click(screen.getAllByRole('button', { name: '退出' }).at(-1)!);
    expect(await screen.findByText('已退出评审员（仲裁员身份一并退出）')).toBeInTheDocument();
    expect(m.to('POST', '/api/v1/settings/reviewer')[0]!.body).toEqual({ enabled: false });
    expect(within(await card('arbitrator')).getByText('未开通')).toBeInTheDocument();
  });

  it('leaving as arbitrator needs no confirmation', async () => {
    const m = signedIn({
      [GET]: () => json(200, settings({ is_reviewer: true, is_arbitrator: true })),
      [ARBITRATOR]: () => json(200, settings({ is_reviewer: true })),
    });
    renderApp('/settings');
    fireEvent.click(within(await card('arbitrator')).getByRole('button', { name: '退出' }));
    expect(await screen.findByText('已退出仲裁员')).toBeInTheDocument();
    expect(m.to('POST', '/api/v1/settings/arbitrator')[0]!.body).toEqual({ enabled: false });
    expect(within(await card('reviewer')).getByText('已开通')).toBeInTheDocument();
  });

  it('a failed read shows the error with a retry', async () => {
    const fail = () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用');
    signedIn({
      [GET]: [fail, fail, () => json(200, settings())],
    });
    renderApp('/settings');
    expect(await screen.findByTestId('query-error')).toHaveTextContent('服务暂时不可用');
    fireEvent.click(within(screen.getByTestId('query-error')).getByRole('button'));
    expect(await card('reviewer')).toBeInTheDocument();
  });
});

describe('FR-AC-6 conditions with ✓/✗ (getRoleEligibility, CI-O-005)', () => {
  const ELIG = 'GET /api/v1/settings/eligibility';
  type Eligibility = components['schemas']['RoleEligibility'];
  const eligibility = (over: Partial<Eligibility> = {}): Eligibility => ({
    reviewer: {
      eligible: true,
      conditions: [{ requirement: 'reputation', met: true, required: 60, current: 82, domain: 'livelihood' }],
    },
    arbitrator: {
      eligible: false,
      conditions: [
        { requirement: 'reviewer', met: false },
        { requirement: 'reputation', met: true, required: 80, current: 82, domain: 'livelihood' },
        { requirement: 'reviews', met: false, required: 5, current: 2 },
      ],
    },
    ...over,
  });
  const lines = (el: HTMLElement) =>
    within(el)
      .getAllByTestId('role-condition')
      .map(
        (li) =>
          `${li.dataset.met === 'true' ? '✓' : '✗'} ${li.textContent!.replace(/^[✓✗](已满足|未满足)：\s*/, '')}`,
      );

  it('each condition with ✓ or ✗ and its numbers; the reviewer also lists the two postponed ones in grey without a mark', async () => {
    signedIn({ [GET]: () => json(200, settings()), [ELIG]: () => json(200, eligibility()) });
    renderApp('/settings');
    const rv = await card('reviewer');
    await waitFor(() => expect(within(rv).getAllByTestId('role-condition')).toHaveLength(1));
    expect(lines(rv)).toEqual(['✓ 领域信誉 ≥ 60，目前最高 82（民生）']);
    const postponed = within(rv).getAllByTestId('role-condition-postponed');
    expect(postponed.map((p) => p.textContent)).toEqual([
      '实名认证（认证功能上线后生效）',
      '近 30 天无被删内容或限制账号（认证功能上线后生效）',
    ]);
    for (const p of postponed) expect(p.textContent).not.toMatch(/[✓✗]/);
    expect(within(rv).getByRole('button', { name: '申请开通' })).toBeEnabled();
    const ar = await card('arbitrator');
    expect(lines(ar)).toEqual([
      '✗ 已开通评审员',
      '✓ 领域信誉 ≥ 80，目前最高 82（民生）',
      '✗ 完成 5 次评审，目前 2 次',
    ]);
    expect(within(ar).queryAllByTestId('role-condition-postponed')).toHaveLength(0);
    // the screen reader hears the mark as words
    expect(within(ar).getAllByText('未满足：')).toHaveLength(2);
  });

  it('eligible=false: 「申请开通」 is disabled and the gaps are listed; nothing is sent', async () => {
    const m = signedIn({ [GET]: () => json(200, settings()), [ELIG]: () => json(200, eligibility()) });
    renderApp('/settings');
    const ar = await card('arbitrator');
    const gaps = await within(ar).findByTestId('role-arbitrator-gaps');
    expect(gaps).toHaveTextContent('暂不满足：已开通评审员；完成 5 次评审，目前 2 次');
    const btn = within(ar).getByRole('button', { name: '申请开通' });
    expect(btn).toBeDisabled();
    expect(btn).toHaveAttribute('aria-describedby', 'role-arbitrator-gaps');
    fireEvent.click(btn);
    expect(m.to('POST', '/api/v1/settings/arbitrator')).toHaveLength(0);
  });

  it('an enabled role can always be left, whatever the conditions say', async () => {
    signedIn({
      [GET]: () => json(200, settings({ is_reviewer: true, is_arbitrator: true })),
      [ELIG]: () => json(200, eligibility()),
    });
    renderApp('/settings');
    const ar = await card('arbitrator');
    await within(ar).findAllByTestId('role-condition');
    expect(within(ar).queryByTestId('role-arbitrator-gaps')).toBeNull();
    expect(within(ar).getByRole('button', { name: '退出' })).toBeEnabled();
  });

  it('a switch reads the conditions again (the arbitrator’s 已开通评审员 turns ✓)', async () => {
    let reviewer = false;
    const m = signedIn({
      [GET]: () => json(200, settings()),
      [ELIG]: () =>
        json(
          200,
          eligibility({
            arbitrator: {
              eligible: false,
              conditions: [
                { requirement: 'reviewer', met: reviewer },
                { requirement: 'reviews', met: false, required: 5, current: 2 },
              ],
            },
          }),
        ),
      [REVIEWER]: () => {
        reviewer = true;
        return json(200, settings({ is_reviewer: true }));
      },
    });
    renderApp('/settings');
    const ar = await card('arbitrator');
    await waitFor(() => expect(lines(ar)[0]).toBe('✗ 已开通评审员'));
    fireEvent.click(within(await card('reviewer')).getByRole('button', { name: '申请开通' }));
    await waitFor(() => expect(lines(ar)[0]).toBe('✓ 已开通评审员'));
    expect(m.to('GET', '/api/v1/settings/eligibility')).toHaveLength(2);
  });

  it('the server still decides: a 403 on an eligible role shows its message', async () => {
    signedIn({
      [GET]: () => json(200, settings()),
      [ELIG]: () => json(200, eligibility()),
      [REVIEWER]: () => apiError(403, 'FORBIDDEN', '暂不满足评审员资格：领域信誉 ≥ 60，目前最高 58'),
    });
    renderApp('/settings');
    const rv = await card('reviewer');
    await within(rv).findAllByTestId('role-condition');
    fireEvent.click(within(rv).getByRole('button', { name: '申请开通' }));
    expect(await within(rv).findByTestId('role-reviewer-error')).toHaveTextContent('目前最高 58');
  });

  it('a failed read keeps the PRD conditions and the button: the server decides on the request', async () => {
    const m = signedIn({
      [GET]: () => json(200, settings()),
      [ELIG]: () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用'),
    });
    renderApp('/settings');
    const rv = await card('reviewer');
    // the failed state, not the pending one (both show the PRD wording): after the one retry of a 503
    await waitFor(() => expect(screen.getByTestId('roles').dataset.eligibility).toBe('error'), {
      timeout: 4000,
    });
    expect(m.to('GET', '/api/v1/settings/eligibility')).toHaveLength(2);
    expect(within(rv).getByText('至少一个领域信誉 ≥ 60（你目前最高：民生 82）')).toBeInTheDocument();
    expect(within(rv).queryAllByTestId('role-condition')).toHaveLength(0);
    expect(within(rv).getAllByTestId('role-condition-postponed')).toHaveLength(2);
    expect(within(await card('arbitrator')).getByRole('button', { name: '申请开通' })).toBeEnabled();
  });

  it('conditionText: each requirement, without numbers, and an unknown one', () => {
    expect(
      conditionText({ requirement: 'reputation', met: false, required: 60, current: 70, domain: 'health' }),
    ).toBe('领域信誉 ≥ 60，目前最高 70（健康）');
    expect(conditionText({ requirement: 'reputation', met: false, required: 60 })).toBe('领域信誉 ≥ 60');
    expect(conditionText({ requirement: 'reviews', met: false, required: 5, current: 0 })).toBe(
      '完成 5 次评审，目前 0 次',
    );
    expect(conditionText({ requirement: 'reviewer', met: true })).toBe('已开通评审员');
    expect(conditionText({ requirement: 'kyc', met: false })).toBe('其他条件');
    expect(conditionText({ requirement: 'kyc', met: false, required: 1, current: 0 })).toBe(
      '其他条件：需要 1，目前 0',
    );
  });
});

describe('FR-AC-6 插件隐私 (FR-PL-4 settings of the account)', () => {
  const open = async () => {
    renderApp('/settings?tab=privacy');
    return screen.findByRole('switch', { name: '查询网页完整地址' });
  };

  it('shows the account settings; auto_hint says it has no effect yet', async () => {
    signedIn({ [GET]: () => json(200, settings()) });
    expect(await open()).toBeChecked();
    expect(screen.getByRole('switch', { name: '浏览时自动提示' })).not.toBeChecked();
    expect(screen.getByText(MSG_AUTO_HINT_NOTE)).toBeInTheDocument();
    expect(screen.getByText('mail.example.com')).toBeInTheDocument();
    expect(screen.getByText('不查询这些网站（1/200）')).toBeInTheDocument();
  });

  it('a switch sends only the changed field and shows the answer', async () => {
    const m = signedIn({
      [GET]: () => json(200, settings()),
      [PUT]: () => json(200, settings({ full_url_lookup: false })),
    });
    fireEvent.click(await open());
    await waitFor(() => expect(screen.getByRole('switch', { name: '查询网页完整地址' })).not.toBeChecked());
    expect(m.to('PUT', '/api/v1/settings')[0]!.body).toEqual({ full_url_lookup: false });
  });

  it('adding a site normalises it and sends the whole list; removing sends the list without it', async () => {
    const m = signedIn({
      [GET]: () => json(200, settings()),
      [PUT]: [
        () => json(200, settings({ skip_domains: ['mail.example.com', 'bank.example.com'] })),
        () => json(200, settings({ skip_domains: ['bank.example.com'] })),
      ],
    });
    await open();
    fireEvent.change(screen.getByRole('textbox', { name: '添加不查询的网站' }), {
      target: { value: ' https://WWW.Bank.example.com/login ' },
    });
    fireEvent.click(screen.getByRole('button', { name: '添加' }));
    expect(await screen.findByText('已加入不查询名单')).toBeInTheDocument();
    expect(m.to('PUT', '/api/v1/settings')[0]!.body).toEqual({
      skip_domains: ['mail.example.com', 'bank.example.com'],
    });
    expect(screen.getByRole('textbox', { name: '添加不查询的网站' })).toHaveValue('');
    fireEvent.click(screen.getByRole('button', { name: '移除 mail.example.com' }));
    expect(await screen.findByText('已移出名单')).toBeInTheDocument();
    expect(m.to('PUT', '/api/v1/settings')[1]!.body).toEqual({ skip_domains: ['bank.example.com'] });
    expect(screen.queryByText('mail.example.com')).toBeNull();
  });

  it('an invalid or listed site is refused on the page and nothing is sent', async () => {
    const m = signedIn({ [GET]: () => json(200, settings()) });
    await open();
    const box = screen.getByRole('textbox', { name: '添加不查询的网站' });
    fireEvent.change(box, { target: { value: 'not a host' } });
    fireEvent.click(screen.getByRole('button', { name: '添加' }));
    expect(await screen.findByRole('alert')).toHaveTextContent(MSG_SKIP_INVALID);
    fireEvent.change(box, { target: { value: 'www.mail.example.com' } });
    fireEvent.click(screen.getByRole('button', { name: '添加' }));
    expect(await screen.findByRole('alert')).toHaveTextContent(MSG_SKIP_DUPLICATE);
    expect(m.to('PUT', '/api/v1/settings')).toHaveLength(0);
  });

  it('a refused save shows the server message and keeps the old value', async () => {
    signedIn({
      [GET]: () => json(200, settings()),
      [PUT]: () => apiError(403, 'ACCOUNT_BANNED', '账号已被封禁'),
    });
    fireEvent.click(await open());
    expect(await screen.findByText('账号已被封禁')).toBeInTheDocument();
    expect(screen.getByRole('switch', { name: '查询网页完整地址' })).toBeChecked();
  });
});

describe('FR-AC-6 negative cases (review of the 2026-12-28 batch)', () => {
  function deferred() {
    let resolve!: (r: Response) => void;
    const promise = new Promise<Response>((r) => (resolve = r));
    return { promise, resolve };
  }

  it('a second add while the first save is pending sends nothing (the list is sent whole)', async () => {
    const d = deferred();
    const m = signedIn({ [GET]: () => json(200, settings()), [PUT]: () => d.promise });
    renderApp('/settings?tab=privacy');
    const box = await screen.findByRole('textbox', { name: '添加不查询的网站' });
    fireEvent.change(box, { target: { value: 'a.example.com' } });
    fireEvent.keyDown(box, { key: 'Enter', code: 'Enter', keyCode: 13 });
    await waitFor(() => expect(m.to('PUT', '/api/v1/settings')).toHaveLength(1));
    fireEvent.change(box, { target: { value: 'b.example.com' } });
    fireEvent.keyDown(box, { key: 'Enter', code: 'Enter', keyCode: 13 });
    await act(() => new Promise((r) => setTimeout(r, 30)));
    expect(m.to('PUT', '/api/v1/settings')).toHaveLength(1);
    await act(async () =>
      d.resolve(json(200, settings({ skip_domains: ['mail.example.com', 'a.example.com'] }))),
    );
    expect(await screen.findByText('a.example.com')).toBeInTheDocument();
  });

  it('a second click on a role switch while its request is pending sends nothing', async () => {
    const d = deferred();
    const m = signedIn({ [GET]: () => json(200, settings()), [REVIEWER]: () => d.promise });
    renderApp('/settings');
    const btn = within(await card('reviewer')).getByRole('button', { name: '申请开通' });
    fireEvent.click(btn);
    fireEvent.click(btn);
    await act(() => new Promise((r) => setTimeout(r, 30)));
    expect(m.to('POST', '/api/v1/settings/reviewer')).toHaveLength(1);
    await act(async () => d.resolve(json(200, settings({ is_reviewer: true }))));
    expect(await screen.findByRole('status')).toHaveTextContent('已开通评审员');
  });

  it("a save answered after an account switch in another tab is not written into the next user's settings", async () => {
    const d = deferred();
    const OTHER = { ...USER, id: '01HZ8K3M5Q7R9T1V3X5Z7B9D3G', nickname: '小红' };
    const m = signedIn({
      'POST /api/v1/auth/refresh': [() => json(200, tokenPair(2, ME)), () => json(200, tokenPair(3, OTHER))],
      [GET]: (c) =>
        json(
          200,
          settings({
            skip_domains: c.auth === 'Bearer access-3' ? ['red.example.com'] : ['mail.example.com'],
          }),
        ),
      [PUT]: () => d.promise,
    });
    renderApp('/settings?tab=privacy');
    const box = await screen.findByRole('textbox', { name: '添加不查询的网站' });
    fireEvent.change(box, { target: { value: 'a.example.com' } });
    fireEvent.click(screen.getByRole('button', { name: '添加' }));
    await waitFor(() => expect(m.to('PUT', '/api/v1/settings')).toHaveLength(1));
    localStorage.setItem(SESSION_USER_KEY, OTHER.id);
    act(() => session.syncFromStorage(SESSION_USER_KEY));
    expect(await screen.findByText('red.example.com')).toBeInTheDocument();
    await act(async () =>
      d.resolve(json(200, settings({ skip_domains: ['mail.example.com', 'a.example.com'] }))),
    );
    await act(() => new Promise((r) => setTimeout(r, 50)));
    expect(screen.getByText('red.example.com')).toBeInTheDocument();
    expect(screen.queryByText('a.example.com')).toBeNull();
    expect(screen.queryByText('已加入不查询名单')).toBeNull();
  });
});
