import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import App from './App';
import { MatchedClaim } from './MatchedClaim';
import {
  EVIDENCE_BODY_MAX,
  MSG_BODY_EMPTY,
  MSG_BODY_LONG,
  MSG_LINK_BAD,
  MSG_LINK_EMPTY,
  MSG_LINK_LONG,
  MSG_LINK_SCHEME,
  MSG_SENT,
  MSG_STANCE,
  SOURCE_URL_MAX,
  evidenceProblem,
  sourceUrlValue,
} from './EvidenceForm';
import {
  USER,
  claim,
  err,
  events,
  evidence,
  evidencePage,
  json,
  lookup,
  setup,
  type Call,
  type Handler,
} from '../test/fakeApi';
import type { ClaimSummary, Evidence } from '../api/types';

/**
 * The evidence form inside an opened claim card (CI-C-009 (4) option (b), prototype `Main.dc.html`, 已匹配):
 * stance, one sentence, a source link, 「提交证据」, through `createEvidence` without materials.
 */

const LOOKUP = 'POST /api/v1/claims/lookup';
const EVIDENCES = 'GET /api/v1/claims/{id}/evidences';
const DETAIL = 'GET /api/v1/claims/{id}';
const CREATE = 'POST /api/v1/claims/{id}/evidences';
const KEY = /^[0-9a-f-]{36}$/;
const SUPPORT = /^支\s?持$/;
const REFUTE = /^反\s?驳$/;

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

const idOf = (c: Call) => c.path.split('/')[4] ?? '';
const posts = (calls: Call[]) => calls.filter((c) => c.method === 'POST' && c.path.endsWith('/evidences'));
const reads = (calls: Call[]) => calls.filter((c) => c.method === 'GET' && c.path.endsWith('/evidences'));

function detailOf(c: ClaimSummary, allowed = ['vote', 'comment', 'add_evidence', 'create_bounty']) {
  return {
    claim: { ...c, source_urls: [] },
    creator: { id: '01HCREATORZZZZZZZZZZZZZZZZ', nickname: '发起人' },
    stats: null,
    my_votes: { like: false, dislike: false, credibility: null },
    allowed_actions: allowed,
    ai_summary_available: false,
  };
}

/** A matched page with one bound claim, its card open; `items` is what each evidence read answers. */
function matched(routes: Record<string, Handler>, signedIn: boolean, items?: (id: string) => Evidence[]) {
  const c = claim({ title: '本市本周末全城停水 48 小时' });
  const t = setup({
    signedIn,
    routes: {
      [LOOKUP]: () => json(200, lookup({ result_type: 'exact', exact: [c] })),
      [DETAIL]: (call) => json(200, detailOf(claim({ id: idOf(call) }))),
      [EVIDENCES]: (call) =>
        json(200, evidencePage(items ? items(idOf(call)) : [1, 2, 3].map((n) => evidence(idOf(call), n)))),
      ...routes,
    },
  });
  render(<App deps={t.deps} />);
  return { ...t, claim: c };
}

async function form() {
  return within(await screen.findByTestId('evidence-form'));
}

/** Waits until a signed-in user's form can send (the session is restored and the claim is read). */
async function readyForm() {
  const f = await form();
  await waitFor(() => expect(f.getByRole('button', { name: '提交证据' })).toBeEnabled());
  await screen.findAllByTestId('evidence-item');
  return f;
}

function fill(f: ReturnType<typeof within>, v: { stance?: RegExp; body?: string; link?: string }) {
  if (v.stance) fireEvent.click(f.getByRole('button', { name: v.stance }));
  if (v.body !== undefined) fireEvent.change(f.getByLabelText('证据说明'), { target: { value: v.body } });
  if (v.link !== undefined) fireEvent.change(f.getByLabelText('证据链接'), { target: { value: v.link } });
}

// While a request is in flight the button's name starts with the loading icon's label.
const send = (f: ReturnType<typeof within>) => fireEvent.click(f.getByRole('button', { name: /提交证据$/ }));

function created(c: Call): Response {
  const b = c.body as { stance: 'support' | 'refute'; body: string; source_url: string };
  return json(201, evidence(idOf(c), 9, { ...b, author: { id: 'u', nickname: '小明' } }));
}

describe('FR-CL-5 evidence form in the side panel (CI-C-009 (4))', () => {
  it('the card shows the form as in the prototype: 支持 / 反驳, 证据说明, 证据链接, 「提交证据」, and the line to the claim page', async () => {
    const t = matched({}, true);
    const f = await readyForm();
    expect(f.getAllByText('提交证据')).toHaveLength(2); // the heading and the button
    const stances = within(f.getByRole('group', { name: '立场' })).getAllByRole('button');
    expect(stances.map((b) => b.textContent?.replace(/\s/g, ''))).toEqual(['支持', '反驳']);
    for (const b of stances) expect(b).toHaveAttribute('aria-pressed', 'false');
    expect(f.getByLabelText('证据说明')).toHaveAttribute('placeholder', '用一句话说明这条证据能证明什么');
    expect(f.getByLabelText('证据链接')).toHaveAttribute('placeholder', '粘贴来源链接');
    expect(f.getByText(/要上传图片或文件，请到/)).toBeInTheDocument();
    expect(f.getByRole('link', { name: '说法页' })).toHaveAttribute(
      'href',
      expect.stringContaining(`/claims/${t.claim.id}`),
    );
    // The form replaces the old link to the website.
    expect(screen.queryByRole('link', { name: '提交证据' })).toBeNull();
    fireEvent.click(f.getByRole('button', { name: REFUTE }));
    expect(f.getByRole('button', { name: REFUTE })).toHaveAttribute('aria-pressed', 'true');
    expect(f.getByRole('button', { name: SUPPORT })).toHaveAttribute('aria-pressed', 'false');
  });

  it('FR-AC-8 a guest gets the login prompt first (trigger evidence), before any check, and nothing is sent', async () => {
    const t = matched({}, false);
    const f = await form();
    await screen.findAllByTestId('evidence-item');
    send(f); // empty form: the prompt comes before 「请先选择支持或反驳」
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    await waitFor(() => expect(events(t.calls, 'login_prompted')[0]?.props).toEqual({ trigger: 'evidence' }));
    expect(f.queryByText(MSG_STANCE)).toBeNull();
    expect(posts(t.calls)).toHaveLength(0);
  });

  it('a filled form from a guest keeps its text after the prompt and sends nothing', async () => {
    const t = matched({}, false);
    const f = await form();
    await screen.findAllByTestId('evidence-item');
    fill(f, { stance: SUPPORT, body: '公告原文', link: 'https://water.example/notice' });
    send(f);
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    expect(f.getByLabelText('证据说明')).toHaveValue('公告原文');
    expect(f.getByLabelText('证据链接')).toHaveValue('https://water.example/notice');
    expect(posts(t.calls)).toHaveLength(0);
  });

  it('each missing part is named next to its field, in the order of the form, and nothing is sent', async () => {
    const t = matched({}, true);
    const f = await readyForm();
    send(f);
    expect(await f.findByTestId('evidence-error-stance')).toHaveTextContent(MSG_STANCE);
    fill(f, { stance: SUPPORT });
    expect(f.queryByRole('alert')).toBeNull(); // a change clears the message
    send(f);
    expect(await f.findByTestId('evidence-error-body')).toHaveTextContent(MSG_BODY_EMPTY);
    expect(f.getByLabelText('证据说明')).toHaveAttribute('aria-invalid', 'true');
    fill(f, { body: '   ' });
    send(f);
    expect(await f.findByTestId('evidence-error-body')).toHaveTextContent(MSG_BODY_EMPTY);
    fill(f, { body: '公告原文' });
    expect(f.getByLabelText('证据说明')).toHaveAttribute('aria-invalid', 'false');
    send(f);
    expect(await f.findByTestId('evidence-error-link')).toHaveTextContent(MSG_LINK_EMPTY);
    expect(f.getAllByRole('alert')).toHaveLength(1);
    expect(posts(t.calls)).toHaveLength(0);
  });

  it('E31 a link that is not http or https is refused next to the link field and nothing is sent', async () => {
    const t = matched({}, true);
    const f = await readyForm();
    fill(f, { stance: REFUTE, body: '公告原文', link: 'ftp://water.example/notice' });
    send(f);
    const msg = await f.findByTestId('evidence-error-link');
    expect(msg).toHaveTextContent(MSG_LINK_SCHEME);
    const input = f.getByLabelText('证据链接');
    expect(input).toHaveAttribute('aria-invalid', 'true');
    // The message sits right after the link field, before the button.
    expect(input.compareDocumentPosition(msg) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(
      msg.compareDocumentPosition(f.getByRole('button', { name: /提交证据$/ })) &
        Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    fill(f, { link: 'javascript:alert(1)' });
    send(f);
    expect(await f.findByTestId('evidence-error-link')).toHaveTextContent(MSG_LINK_SCHEME);
    expect(posts(t.calls)).toHaveLength(0);
  });

  it('success: createEvidence with the stance, the trimmed sentence and the link, a key; 「已提交证据」, the form empties, the evidence is read again', async () => {
    let fresh = false;
    const t = matched({ [CREATE]: (c) => ((fresh = true), created(c)) }, true, (id) => {
      return fresh
        ? [evidence(id, 9, { body: '新提交的证据', author: { id: 'u', nickname: '小明' } }), evidence(id, 1)]
        : [evidence(id, 1)];
    });
    const f = await readyForm();
    expect(reads(t.calls)).toHaveLength(1);
    fill(f, { stance: REFUTE, body: '  供水公司公告：仅东区停水  ', link: ' HTTPS://water.example/notice ' });
    send(f);
    expect(await f.findByRole('status')).toHaveTextContent(MSG_SENT);
    const [p] = posts(t.calls);
    expect(p?.path).toBe(`/api/v1/claims/${t.claim.id}/evidences`);
    expect(p?.body).toEqual({
      stance: 'refute',
      body: '供水公司公告：仅东区停水',
      source_url: 'https://water.example/notice',
    });
    expect(p?.idempotencyKey).toMatch(KEY);
    expect(p?.auth).toMatch(/^Bearer /);
    expect(f.getByLabelText('证据说明')).toHaveValue('');
    expect(f.getByLabelText('证据链接')).toHaveValue('');
    expect(f.getByRole('button', { name: REFUTE })).toHaveAttribute('aria-pressed', 'false');
    // The list of the card is read again and shows the new item.
    expect(await screen.findByText('新提交的证据')).toBeInTheDocument();
    expect(reads(t.calls)).toHaveLength(2);
  });

  it('the list keeps its items on screen while it is read again', async () => {
    let answer: ((r: Response) => void) | null = null;
    let n = 0;
    const c = claim();
    const t = setup({
      signedIn: true,
      routes: {
        [LOOKUP]: () => json(200, lookup({ result_type: 'exact', exact: [c] })),
        [DETAIL]: (call) => json(200, detailOf(claim({ id: idOf(call) }))),
        [EVIDENCES]: (call) =>
          (n += 1) === 1
            ? json(200, evidencePage([evidence(idOf(call), 1)]))
            : new Promise<Response>((r) => (answer = r)),
        [CREATE]: created,
      },
    });
    render(<App deps={t.deps} />);
    const f = await readyForm();
    fill(f, { stance: SUPPORT, body: '公告原文', link: 'https://water.example/notice' });
    send(f);
    await f.findByRole('status');
    await waitFor(() => expect(answer).not.toBeNull());
    expect(screen.getAllByTestId('evidence-item')).toHaveLength(1);
    answer!(json(200, evidencePage([evidence(c.id, 9, { body: '新提交的证据' }), evidence(c.id, 1)])));
    expect(await screen.findByText('新提交的证据')).toBeInTheDocument();
  });

  it('idempotency: a retry after a lost answer reuses the key; a changed text gets a new key', async () => {
    let n = 0;
    const t = matched(
      {
        [CREATE]: (c) => {
          n += 1;
          if (n === 1) throw new TypeError('network');
          return created(c);
        },
      },
      true,
    );
    const f = await readyForm();
    fill(f, { stance: SUPPORT, body: '公告原文', link: 'https://water.example/notice' });
    send(f);
    expect(await f.findByRole('alert')).toHaveTextContent('网络连接失败，请检查网络后重试');
    expect(f.getByLabelText('证据说明')).toHaveValue('公告原文'); // nothing is lost
    send(f);
    expect(await f.findByRole('status')).toHaveTextContent(MSG_SENT);
    fill(f, { stance: SUPPORT, body: '另一条', link: 'https://water.example/other' });
    send(f);
    await waitFor(() => expect(posts(t.calls)).toHaveLength(3));
    const keys = posts(t.calls).map((c) => c.idempotencyKey);
    expect(keys[0]).toBe(keys[1]);
    expect(keys[2]).not.toBe(keys[1]);
  });

  it('one request at a time: a second click while the first is in flight sends nothing', async () => {
    let answer!: (r: Response) => void;
    let first: Call | null = null;
    const t = matched({ [CREATE]: (c) => ((first = c), new Promise<Response>((r) => (answer = r))) }, true);
    const f = await readyForm();
    fill(f, { stance: SUPPORT, body: '公告原文', link: 'https://water.example/notice' });
    send(f);
    await waitFor(() => expect(posts(t.calls)).toHaveLength(1));
    send(f);
    fireEvent.keyDown(f.getByLabelText('证据链接'), { key: 'Enter', code: 'Enter', keyCode: 13 });
    answer(created(first!));
    expect(await f.findByRole('status')).toHaveTextContent(MSG_SENT);
    expect(posts(t.calls)).toHaveLength(1);
  });

  it('E34 a folded claim: the server message is shown, the text stays', async () => {
    const t = matched({ [CREATE]: () => err(409, 'CLAIM_FOLDED', '该说法已折叠') }, true);
    const f = await readyForm();
    fill(f, { stance: SUPPORT, body: '公告原文', link: 'https://water.example/notice' });
    send(f);
    expect(await f.findByRole('alert')).toHaveTextContent('该说法已折叠');
    expect(f.getByLabelText('证据说明')).toHaveValue('公告原文');
    expect(f.queryByRole('status')).toBeNull();
    expect(reads(t.calls)).toHaveLength(1);
  });

  it('a 400 from the server shows its message', async () => {
    matched({ [CREATE]: () => err(400, 'VALIDATION_FAILED', '来源链接格式不正确') }, true);
    const f = await readyForm();
    fill(f, { stance: SUPPORT, body: '公告原文', link: 'https://water.example/notice' });
    send(f);
    expect(await f.findByRole('alert')).toHaveTextContent('来源链接格式不正确');
  });

  it('signing out while a request is in flight: the late answer is dropped, the guest sees no 「已提交证据」 and nothing is read again', async () => {
    let answer!: (r: Response) => void;
    let first: Call | null = null;
    const t = matched(
      {
        [CREATE]: (c) => ((first = c), new Promise<Response>((r) => (answer = r))),
        'POST /api/v1/auth/logout': () => json(204, undefined),
      },
      true,
    );
    const f = await readyForm();
    fill(f, { stance: SUPPORT, body: '公告原文', link: 'https://water.example/notice' });
    send(f);
    await waitFor(() => expect(posts(t.calls)).toHaveLength(1));
    fireEvent.click(screen.getByRole('button', { name: /^退\s?出$/ }));
    await screen.findByText(/^访客 /);
    answer(created(first!));
    const g = await form();
    await waitFor(() => expect(g.getByRole('button', { name: '提交证据' })).toBeEnabled());
    expect(screen.queryByText(MSG_SENT)).toBeNull();
    expect(reads(t.calls)).toHaveLength(1);
    // The guest's click now gets the prompt; nothing more is sent.
    send(g);
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    expect(posts(t.calls)).toHaveLength(1);
  });

  it('review: a signed-in user’s draft goes when they sign out; the guest does not see it', async () => {
    const t = matched({ 'POST /api/v1/auth/logout': () => json(204, undefined) }, true);
    const f = await readyForm();
    fill(f, { stance: SUPPORT, body: '我的草稿', link: 'https://water.example/notice' });
    fireEvent.click(screen.getByRole('button', { name: /^退\s?出$/ }));
    await screen.findByText(/^访客 /);
    const g = await form();
    await waitFor(() => expect(g.getByLabelText('证据说明')).toHaveValue(''));
    expect(g.getByLabelText('证据链接')).toHaveValue('');
    for (const b of within(g.getByRole('group', { name: '立场' })).getAllByRole('button'))
      expect(b).toHaveAttribute('aria-pressed', 'false');
    expect(posts(t.calls)).toHaveLength(0);
  });

  it('review: a guest’s draft stays when they sign in, and is sent then', async () => {
    const c = claim();
    const t = setup({
      routes: {
        [DETAIL]: (call) => json(200, detailOf(claim({ id: idOf(call) }))),
        [EVIDENCES]: (call) => json(200, evidencePage([evidence(idOf(call), 1)])),
        [CREATE]: created,
      },
    });
    const prompt = vi.fn();
    const view = render(
      <MatchedClaim
        api={t.deps.api}
        claimId={c.id}
        auth={{ status: 'guest', user: null }}
        onLoginPrompt={prompt}
      />,
    );
    const f = await form();
    fill(f, { stance: REFUTE, body: '访客写的', link: 'https://water.example/notice' });
    send(f);
    expect(prompt).toHaveBeenCalledWith('evidence');
    view.rerender(
      <MatchedClaim
        api={t.deps.api}
        claimId={c.id}
        auth={{ status: 'user', user: USER }}
        onLoginPrompt={prompt}
      />,
    );
    const g = await form();
    expect(g.getByLabelText('证据说明')).toHaveValue('访客写的');
    expect(g.getByRole('button', { name: REFUTE })).toHaveAttribute('aria-pressed', 'true');
    await waitFor(() => expect(g.getByRole('button', { name: /提交证据$/ })).toBeEnabled());
    send(g);
    expect(await g.findByRole('status')).toHaveTextContent(MSG_SENT);
    // This bare card's session holds no token; the Bearer header is checked in the panel test of a success.
    expect(posts(t.calls).map((c) => c.body)).toEqual([
      { stance: 'refute', body: '访客写的', source_url: 'https://water.example/notice' },
    ]);
  });

  it('while a signed-in user’s claim is read the form is shown and cannot send', async () => {
    let answer!: (r: Response) => void;
    let detailCall: Call | null = null;
    const t = matched(
      { [DETAIL]: (c) => ((detailCall = c), new Promise<Response>((r) => (answer = r))) },
      true,
    );
    const f = await form();
    await waitFor(() => expect(detailCall).not.toBeNull());
    expect(f.getByRole('button', { name: /提交证据$/ })).toBeDisabled();
    answer(json(200, detailOf(claim({ id: idOf(detailCall!) }))));
    await waitFor(() => expect(f.getByRole('button', { name: /提交证据$/ })).toBeEnabled());
    expect(posts(t.calls)).toHaveLength(0);
  });

  it('CI-C-020 a failed re-read after a submit keeps the items, with the error bar above them; 重试 reads again', async () => {
    let n = 0;
    const t = matched(
      {
        [CREATE]: created,
        [EVIDENCES]: (call) => {
          n += 1;
          if (n === 2) throw new TypeError('network');
          const items = [evidence(idOf(call), 1, { body: '已有的证据' })];
          if (n >= 3) items.unshift(evidence(idOf(call), 2, { body: '公告原文' }));
          return json(200, evidencePage(items));
        },
      },
      true,
    );
    const f = await readyForm();
    fill(f, { stance: SUPPORT, body: '公告原文', link: 'https://water.example/notice' });
    send(f);
    expect(await f.findByRole('status')).toHaveTextContent(MSG_SENT);
    const bar = await screen.findByTestId('refetch-error');
    expect(bar).toHaveTextContent('网络连接失败，请检查网络后重试');
    expect(screen.getByText('已有的证据')).toBeInTheDocument();
    // The bar comes before the items.
    const item = screen.getAllByTestId('evidence-item')[0]!;
    expect(bar.compareDocumentPosition(item) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    fireEvent.click(within(bar).getByRole('button', { name: /^重\s*试$/ }));
    await waitFor(() => expect(reads(t.calls)).toHaveLength(3));
    await waitFor(() => expect(screen.queryByTestId('refetch-error')).toBeNull());
    expect(screen.getAllByTestId('evidence-item')).toHaveLength(2);
  });

  it('a first read of the evidence that fails on the network shows the network message', async () => {
    matched({ [EVIDENCES]: () => Promise.reject(new TypeError('network')) }, false);
    expect(await screen.findByText('网络连接失败，请检查网络后重试')).toBeInTheDocument();
  });

  it('CI-A-012 (2) a signed-in user without add_evidence in allowed_actions gets no form', async () => {
    matched({ [DETAIL]: (c) => json(200, detailOf(claim({ id: idOf(c) }), ['vote'])) }, true);
    await screen.findByText('小明');
    await screen.findAllByTestId('evidence-item');
    await waitFor(() => expect(screen.getByRole('button', { name: /^可\s?信$/ })).toBeEnabled());
    expect(screen.queryByTestId('evidence-form')).toBeNull();
  });
});

describe('FR-CL-5 evidenceProblem (side panel)', () => {
  const ok = 'https://a.example/x';
  it('names the first problem in the order of the form', () => {
    expect(evidenceProblem(null, '', '')).toBe(MSG_STANCE);
    expect(evidenceProblem('support', ' ', '')).toBe(MSG_BODY_EMPTY);
    expect(evidenceProblem('support', '说明', ' ')).toBe(MSG_LINK_EMPTY);
    expect(evidenceProblem('refute', '说明', ok)).toBeNull();
  });

  it('the sentence counts characters, not UTF-16 units', () => {
    expect(evidenceProblem('support', '𠀀'.repeat(EVIDENCE_BODY_MAX), ok)).toBeNull();
    expect(evidenceProblem('support', '字'.repeat(EVIDENCE_BODY_MAX + 1), ok)).toBe(MSG_BODY_LONG);
  });

  it('E31 the link: http or https only, at most 2048, with a host; E32 it is never fetched', () => {
    const fetchSpy = vi.spyOn(globalThis, 'fetch');
    expect(evidenceProblem('support', '说明', 'www.example.com')).toBe(MSG_LINK_SCHEME);
    expect(evidenceProblem('support', '说明', 'mailto:a@b.c')).toBe(MSG_LINK_SCHEME);
    expect(evidenceProblem('support', '说明', 'Http://a.example')).toBeNull();
    expect(evidenceProblem('support', '说明', `https://a.example/${'x'.repeat(SOURCE_URL_MAX)}`)).toBe(
      MSG_LINK_LONG,
    );
    expect(evidenceProblem('support', '说明', 'https://')).toBe(MSG_LINK_BAD);
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  it('the scheme is sent in lower case and the link trimmed', () => {
    expect(sourceUrlValue('  HTTPS://A.example/Path ')).toBe('https://A.example/Path');
    expect(sourceUrlValue('   ')).toBeNull();
  });
});
