import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import App, { MSG_SKIPPED } from './App';
import { MSG_AUTO_HINT_NOTE, MSG_CLEARED } from './SettingsDrawer';
import {
  PAGE,
  claim,
  err,
  events,
  json,
  lookup,
  lookups,
  setup,
  sharedStore,
  type Call,
  type Handler,
} from '../test/fakeApi';
import { memoryStore } from '../lib/storage';
import {
  ACCOUNT_SETTINGS_KEY,
  DEFAULT_SETTINGS,
  GUEST_SETTINGS_KEY,
  SETTINGS_WAIT_MS,
  SKIP_MAX,
} from '../settings/privacy';
import { ANON_ID_KEY, resetAnonId } from '../lib/telemetry';
import { LOOKUP_TIMEOUT_MS, clearLookupRecords } from '../lookup/lookup';
import { fakeClock } from '../test/clock';

const LOOKUP = 'POST /api/v1/claims/lookup';
const GET_SETTINGS = 'GET /api/v1/settings';
const PUT_SETTINGS = 'PUT /api/v1/settings';
/** Ant Design puts a space between two Chinese characters in a button. */
const SETTINGS_BTN = /^设\s?置$/;
const ACCOUNT = { ...DEFAULT_SETTINGS, is_reviewer: false, is_arbitrator: false };

const related = (): Handler => () =>
  json(
    200,
    lookup({
      result_type: 'related',
      candidates: [{ claim: claim({ title: '候选' }), similarity: 0.5, rank: 1, basis: 'title' }],
    }),
  );

const creates = (calls: Call[]) => calls.filter((c) => c.method === 'POST' && c.path === '/api/v1/claims');

async function withLocal(t: ReturnType<typeof setup>, s: Partial<typeof DEFAULT_SETTINGS>) {
  await t.local.set(GUEST_SETTINGS_KEY, JSON.stringify({ ...DEFAULT_SETTINGS, ...s }));
}

async function storedGuest(t: ReturnType<typeof setup>) {
  return JSON.parse((await t.local.get(GUEST_SETTINGS_KEY))!) as typeof DEFAULT_SETTINGS;
}

async function storedAccount(t: ReturnType<typeof setup>) {
  return (JSON.parse((await t.local.get(ACCOUNT_SETTINGS_KEY))!) as { settings: typeof DEFAULT_SETTINGS })
    .settings;
}

async function openSettings() {
  fireEvent.click(screen.getByRole('button', { name: SETTINGS_BTN }));
  return screen.findByText('隐私设置');
}

const settle = () => act(() => new Promise((r) => setTimeout(r, 50)));

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe('FR-PL-4', () => {
  it('E11 a site on the skip list: the page is not read, no request and no lookup event', async () => {
    const t = setup({ routes: { [LOOKUP]: () => json(200, lookup({})) } });
    await withLocal(t, { skip_domains: ['example.com'] });
    render(<App deps={t.deps} />);
    expect(await screen.findByText(MSG_SKIPPED)).toBeInTheDocument();
    // the guard handed to the tab reader refuses this page before injection (deps.test.ts covers the injection)
    const guard = t.read.mock.calls[0]![0]!;
    expect(guard(PAGE.url)).toBe(true);
    expect(guard('https://example.org/')).toBe(false);
    await settle();
    expect(lookups(t.calls)).toHaveLength(0);
    expect(events(t.calls)).toHaveLength(0); // neither panel_opened nor lookup_result (12.4)
  });

  it('E11 a subdomain of a listed site is skipped too, even when the reader returns the page', async () => {
    const t = setup({
      page: { ...PAGE, url: 'https://news.example.com/a' },
      routes: { [LOOKUP]: () => json(200, lookup({})) },
    });
    await withLocal(t, { skip_domains: ['example.com'] });
    render(<App deps={t.deps} />);
    expect(await screen.findByText(MSG_SKIPPED)).toBeInTheDocument();
    await settle();
    expect(lookups(t.calls)).toHaveLength(0);
    expect(events(t.calls)).toHaveLength(0);
  });

  it('E12 full-URL lookup off: the lookup has no url, only domain_hash; 「就是这条」 is disabled', async () => {
    const t = setup({ routes: { [LOOKUP]: related() } });
    await withLocal(t, { full_url_lookup: false });
    render(<App deps={t.deps} />);
    const btn = await screen.findByRole('button', { name: '就是这条' });
    expect(btn).toBeDisabled();
    const body = lookups(t.calls)[0]!.body as Record<string, string>;
    expect(body.url).toBeUndefined();
    expect(body.domain_hash).toMatch(/^[0-9a-f]{16}$/);
    expect(JSON.stringify(t.calls.map((c) => c.body))).not.toContain('example.com');
  });

  it('E12 signed in: the account setting is read before the lookup and wins over the local copy', async () => {
    const t = setup({
      signedIn: true,
      routes: {
        [GET_SETTINGS]: () => json(200, { ...ACCOUNT, full_url_lookup: false }),
        [LOOKUP]: () => json(200, lookup({})),
        'POST /api/v1/claims': () => err(500, 'INTERNAL', '服务器出错了'),
      },
    });
    await withLocal(t, { full_url_lookup: true });
    render(<App deps={t.deps} />);
    await screen.findByText('暂无说法');
    const order = t.calls.map((c) => `${c.method} ${c.path}`).filter((k) => !k.includes('/auth/'));
    expect(order.indexOf(GET_SETTINGS)).toBeLessThan(order.indexOf(LOOKUP));
    expect((lookups(t.calls)[0]!.body as Record<string, string>).url).toBeUndefined();
    expect(await storedAccount(t)).toMatchObject({ full_url_lookup: false });
    expect(await storedGuest(t)).toMatchObject({ full_url_lookup: true });
    // 「发起核实」 sends the title only, not the address, and says so
    expect(screen.getByTestId('create-claim-source')).toHaveTextContent(
      '来源网址不会附上：已关闭完整网址查询',
    );
    fireEvent.click(screen.getByRole('button', { name: '发起核实' }));
    await waitFor(() => expect(creates(t.calls)).toHaveLength(1));
    expect(creates(t.calls)[0]!.body).toEqual({ title: '某新闻标题', domain: 'livelihood', via: 'plugin' });
  });

  it('a guest turns full-URL lookup off: saved on this device only, binding stops at once, the next lookup sends no url', async () => {
    const t = setup({ routes: { [LOOKUP]: related() } });
    render(<App deps={t.deps} />);
    expect(await screen.findByRole('button', { name: '就是这条' })).toBeEnabled();
    await openSettings();
    expect(screen.getByText('访客的设置只保存在本机。')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('switch', { name: '完整网址查询' }));
    await waitFor(() => expect(screen.getByRole('switch', { name: '完整网址查询' })).not.toBeChecked());
    expect(await storedGuest(t)).toMatchObject({ full_url_lookup: false });
    expect(t.calls.filter((c) => c.path === '/api/v1/settings')).toHaveLength(0);
    expect(screen.getByRole('button', { name: '就是这条' })).toBeDisabled();
    // within the 5-second reuse: a result found with the URL is not reused once the URL is no longer sent
    fireEvent.click(screen.getByRole('button', { name: /^重新查询$/ }));
    await waitFor(() => expect(lookups(t.calls)).toHaveLength(2));
    expect((lookups(t.calls)[1]!.body as Record<string, string>).url).toBeUndefined();
  });

  it('E11 「不查询当前网站」 adds the host; the result leaves the screen and 「重新查询」 sends nothing', async () => {
    const t = setup({ routes: { [LOOKUP]: () => json(200, lookup({})) } });
    render(<App deps={t.deps} />);
    await screen.findByText('暂无说法');
    expect(screen.getByRole('button', { name: '发起核实' })).toBeInTheDocument();
    await openSettings();
    fireEvent.click(screen.getByRole('button', { name: /不查询当前网站（example\.com）/ }));
    await waitFor(() =>
      expect(screen.getAllByTestId('skip-domain').map((e) => e.textContent)).toEqual([
        expect.stringContaining('example.com'),
      ]),
    );
    expect(screen.queryByRole('button', { name: /不查询当前网站/ })).toBeNull();
    expect(await screen.findByText(MSG_SKIPPED)).toBeInTheDocument();
    expect(screen.queryByText('暂无说法')).toBeNull();
    expect(screen.queryByRole('button', { name: '发起核实' })).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: /^重新查询$/ }));
    await settle();
    expect(screen.getByText(MSG_SKIPPED)).toBeInTheDocument();
    expect(lookups(t.calls)).toHaveLength(1);
  });

  it('E13 signed in, the account settings request hangs: the lookup still runs with the local copy, inside 3 s', async () => {
    const t = setup({
      signedIn: true,
      routes: {
        [GET_SETTINGS]: () => new Promise<Response>(() => undefined),
        [LOOKUP]: () => json(200, lookup({})),
      },
    });
    await withLocal(t, { full_url_lookup: false });
    const tick = fakeClock();
    const at = Date.now();
    render(<App deps={t.deps} />);
    await tick(SETTINGS_WAIT_MS);
    expect(await screen.findByText('暂无说法')).toBeInTheDocument();
    expect(Date.now() - at).toBeLessThan(3000);
    expect((lookups(t.calls)[0]!.body as Record<string, string>).url).toBeUndefined(); // the local copy was obeyed
  });

  it('E13 the local settings cannot be read: the 3-second message, and the page is not read or looked up', async () => {
    const t = setup({ routes: { [LOOKUP]: () => json(200, lookup({})) } });
    t.local.get = () => new Promise<string | null>(() => undefined);
    const tick = fakeClock();
    render(<App deps={t.deps} />);
    await tick(LOOKUP_TIMEOUT_MS);
    expect(await screen.findByText('暂时无法查询，请稍后重试')).toBeInTheDocument();
    expect(t.read).not.toHaveBeenCalled();
    expect(lookups(t.calls)).toHaveLength(0);
  });

  it('review 2: 「清除查询记录」 in one window makes another window drop the old anon_id and session', async () => {
    const shared = sharedStore();
    const a = setup({ routes: { [LOOKUP]: () => json(200, lookup({})) }, local: shared.window() });
    const b = setup({ routes: { [LOOKUP]: () => json(200, lookup({})) }, local: shared.window() });
    a.deps.telemetry.track({ name: 'panel_opened', props: { domain_hash: '0123456789abcdef' } });
    await waitFor(() => expect(events(a.calls)).toHaveLength(1));
    b.deps.telemetry.track({ name: 'panel_opened', props: { domain_hash: '0123456789abcdef' } });
    await waitFor(() => expect(events(b.calls)).toHaveLength(1));
    const old = events(b.calls)[0]!.anon_id!;
    expect(events(a.calls)[0]!.anon_id).toBe(old);
    const oldSession = (
      b.calls.find((c) => c.path === '/api/v1/events')!.body as { events: { session_id: string }[] }
    ).events[0]!.session_id;

    await clearLookupRecords({
      cache: a.deps.cache,
      local: a.deps.local,
      telemetry: a.deps.telemetry,
      resetAnonId,
    });
    await settle();
    b.deps.telemetry.track({ name: 'panel_opened', props: { domain_hash: '0123456789abcdef' } });
    await waitFor(() => expect(events(b.calls)).toHaveLength(2));
    const next = events(b.calls)[1] as { anon_id?: string };
    const nextSession = (
      b.calls.filter((c) => c.path === '/api/v1/events')[1]!.body as {
        events: { session_id: string }[];
      }
    ).events[0]!.session_id;
    expect(next.anon_id).toMatch(/^[0-9a-f-]{36}$/);
    expect(next.anon_id).not.toBe(old);
    expect(nextSession).not.toBe(oldSession);
  });

  it('the skip list: typed domains are normalised; bad input, duplicates and a full list are refused; remove works', async () => {
    const t = setup({ routes: { [LOOKUP]: () => json(200, lookup({})) } });
    render(<App deps={t.deps} />);
    await screen.findByText('暂无说法');
    await openSettings();
    const input = screen.getByRole('textbox', { name: '添加域名' });
    const add = () => fireEvent.click(screen.getByRole('button', { name: /^添\s?加$/ }));
    const items = () => screen.queryAllByTestId('skip-domain').map((e) => e.textContent);

    fireEvent.change(input, { target: { value: 'not a domain' } });
    add();
    expect(await screen.findByRole('alert')).toHaveTextContent('请输入域名，例如 example.com');

    fireEvent.change(input, { target: { value: 'https://WWW.Bank.Example/login' } });
    add();
    await waitFor(() => expect(items()).toEqual([expect.stringContaining('bank.example')]));
    expect(input).toHaveValue('');

    fireEvent.change(input, { target: { value: 'bank.example' } });
    add();
    expect(await screen.findByRole('alert')).toHaveTextContent('已在名单中');

    fireEvent.click(screen.getByRole('button', { name: '移除 bank.example' }));
    await waitFor(() => expect(items()).toEqual([]));
    expect(await storedGuest(t)).toMatchObject({ skip_domains: [] });
  });

  it('a full list (200) shows 「名单已满」 and adds nothing', async () => {
    const t = setup({ routes: { [LOOKUP]: () => json(200, lookup({})) } });
    const full = Array.from({ length: SKIP_MAX }, (_, i) => `s${i}.example`);
    await withLocal(t, { skip_domains: full });
    render(<App deps={t.deps} />);
    await screen.findByText('暂无说法');
    await openSettings();
    expect(screen.getByText(`不查询名单（${SKIP_MAX}/${SKIP_MAX}）`)).toBeInTheDocument();
    const box = screen.getByRole('textbox', { name: '添加域名' });
    fireEvent.change(box, { target: { value: 'new.example' } });
    // Look for 「添加」 next to the input, not in the whole drawer: the first role query over the 200 rows and their
    // 「移除」 buttons costs about 0.8 s, which is most of this test.
    fireEvent.click(within(box.parentElement!).getByRole('button', { name: /^添\s?加$/ }));
    expect(await screen.findByRole('alert')).toHaveTextContent('名单已满');
    expect((await storedGuest(t)).skip_domains).toHaveLength(SKIP_MAX);
  });

  it('signed in: a change is sent to the account (changed field only); a refusal shows the message and keeps the old value', async () => {
    let refuse = false;
    const t = setup({
      signedIn: true,
      routes: {
        [GET_SETTINGS]: () => json(200, ACCOUNT),
        [PUT_SETTINGS]: (c) =>
          refuse
            ? err(403, 'ACCOUNT_BANNED', '账号已被封禁')
            : json(200, { ...ACCOUNT, ...(c.body as object) }),
        [LOOKUP]: () => json(200, lookup({})),
      },
    });
    render(<App deps={t.deps} />);
    await screen.findByText('暂无说法');
    await openSettings();
    expect(screen.getByText('设置保存在你的账号中，登录时以账号设置为准。')).toBeInTheDocument();
    expect(screen.getByText(MSG_AUTO_HINT_NOTE)).toBeInTheDocument(); // CI-C-007 (2): stored, no effect in P0
    fireEvent.click(screen.getByRole('switch', { name: '自动提示' }));
    await waitFor(() => expect(screen.getByRole('switch', { name: '自动提示' })).not.toBeChecked());
    const put = t.calls.find((c) => c.method === 'PUT')!;
    expect(put.body).toEqual({ auto_hint: false });
    expect(put.auth).toBe('Bearer at2');

    refuse = true;
    fireEvent.click(screen.getByRole('switch', { name: '完整网址查询' }));
    expect(await screen.findByText('账号已被封禁')).toBeInTheDocument();
    expect(screen.getByRole('switch', { name: '完整网址查询' })).toBeChecked();
    expect(await storedAccount(t)).toMatchObject({ full_url_lookup: true, auto_hint: false });
  });

  it('CI-C-007 (4) logging out in the panel shows the guest settings again and the next lookup obeys them', async () => {
    const t = setup({
      signedIn: true,
      routes: {
        [GET_SETTINGS]: () =>
          json(200, { ...ACCOUNT, full_url_lookup: false, skip_domains: ['bank.example'] }),
        'POST /api/v1/auth/logout': () => json(204, undefined),
        [LOOKUP]: () => json(200, lookup({})),
      },
    });
    await withLocal(t, { full_url_lookup: true });
    render(<App deps={t.deps} />);
    await screen.findByText('暂无说法');
    expect((lookups(t.calls)[0]!.body as Record<string, string>).url).toBeUndefined();
    await act(() => t.deps.session.logout());
    await openSettings();
    expect(screen.getByText('访客的设置只保存在本机。')).toBeInTheDocument();
    expect(screen.getByRole('switch', { name: '完整网址查询' })).toBeChecked();
    expect(screen.queryByText('bank.example')).toBeNull();
    await waitFor(async () => expect(await t.local.get(ACCOUNT_SETTINGS_KEY)).toBeNull());
    fireEvent.click(screen.getByRole('button', { name: /^重新查询$/ }));
    await waitFor(() => expect(lookups(t.calls)).toHaveLength(2));
    expect((lookups(t.calls)[1]!.body as Record<string, string>).url).toBe(PAGE.url);
  });

  it('「清除查询记录」: reused results, anon_id and the telemetry session are cleared; the guest id changes', async () => {
    const cache = memoryStore();
    const t = setup({ routes: { [LOOKUP]: () => json(200, lookup({})) }, cache });
    render(<App deps={t.deps} />);
    await screen.findByText('暂无说法');
    await waitFor(() => expect(events(t.calls)).toHaveLength(2));
    const oldAnon = (await t.local.get(ANON_ID_KEY))!;
    expect(screen.getByText(`访客 ${oldAnon.slice(0, 6)}`)).toBeInTheDocument();
    expect((await cache.keys()).some((k) => k.startsWith('yt.lookup.'))).toBe(true);
    const oldSession = (
      t.calls.find((c) => c.path === '/api/v1/events')!.body as { events: { session_id: string }[] }
    ).events[0]!.session_id;

    await openSettings();
    fireEvent.click(screen.getByRole('button', { name: '清除查询记录' }));
    const pop = await screen.findByText('清除查询记录？');
    fireEvent.click(
      within(pop.closest('.ant-popover') as HTMLElement).getByRole('button', { name: /^清\s?除$/ }),
    );
    expect(await screen.findByText(MSG_CLEARED)).toBeInTheDocument();
    expect(await cache.keys()).toEqual([]);
    const newAnon = (await t.local.get(ANON_ID_KEY))!;
    expect(newAnon).toMatch(/^[0-9a-f-]{36}$/);
    expect(newAnon).not.toBe(oldAnon);
    expect(screen.getByText(`访客 ${newAnon.slice(0, 6)}`)).toBeInTheDocument();

    // the next lookup is not reused, and its events carry the new anon_id and a new session_id
    fireEvent.click(screen.getByRole('button', { name: CLOSE_DRAWER }));
    fireEvent.click(screen.getByRole('button', { name: /^重新查询$/ }));
    await waitFor(() => expect(lookups(t.calls)).toHaveLength(2));
    await waitFor(() => expect(events(t.calls, 'lookup_result')).toHaveLength(2));
    const last = t.calls.filter((c) => c.path === '/api/v1/events').at(-1)!.body as {
      events: { session_id: string; anon_id: string }[];
    };
    expect(last.events[0]!.anon_id).toBe(newAnon);
    expect(last.events[0]!.session_id).not.toBe(oldSession);
  });
});

const CLOSE_DRAWER = /close|关闭/i;
