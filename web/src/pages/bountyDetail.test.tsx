import { act, fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { REFRESH_TOKEN_KEY } from '../auth/session';
import { fieldPath, rejectReasonError, reputationShortfall, submissionsLeft } from '../lib/bountyRules';
import { BOUNTY_ID, submission, viewOf } from '../test/bounties';
import { apiError, json, mockFetch, USER, tokenPair, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);

const PATH = `/bounties/${BOUNTY_ID}`;
const DETAIL = `GET /api/v1/bounties/${BOUNTY_ID}`;
const post = (action: string) => `POST /api/v1/bounties/${BOUNTY_ID}/${action}`;
const KEY = /^[0-9a-f-]{36}$/;
const PRESIGN = 'POST /api/v1/uploads/presign';

function signedIn(handlers: Record<string, Handler | Handler[]>) {
  localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
  return mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    ...handlers,
  });
}

const result =
  (status: string, version = 2) =>
  () =>
    json(200, { bounty_id: BOUNTY_ID, status, version });

/** Two-character Ant Design buttons get a space between the characters. */
const name = (label: string) => new RegExp(`^${Array.from(label).join('\\s*')}$`);

/** Clicks a button that asks first (Popconfirm), then 「确定」. */
async function confirm(label: string) {
  fireEvent.click(await screen.findByRole('button', { name: name(label) }));
  const tip = await screen.findByRole('tooltip');
  fireEvent.click(within(tip).getByRole('button', { name: name('确定') }));
}

async function alertText() {
  return (await screen.findByTestId('action-alert')).textContent;
}

const OPEN_OTHER = viewOf('open', 'other', ['take']);
const TAKEN_OTHER = viewOf('in_progress', 'other', []);

describe('FR-BT-3 take a bounty', { timeout: 20_000 }, () => {
  it('another user takes an open bounty once, with a key; the bounty is read again', async () => {
    const m = signedIn({
      [DETAIL]: [() => json(200, OPEN_OTHER), () => json(200, viewOf('in_progress', 'taker', ['submit']))],
      [post('take')]: result('in_progress'),
    });
    renderApp(PATH);
    expect(await screen.findByTestId('acceptance-criteria')).toHaveTextContent('找到原始研究并说明样本量');
    await confirm('接单');
    expect(await alertText()).toContain('接单成功');
    const sent = m.to('POST', `/api/v1/bounties/${BOUNTY_ID}/take`);
    expect(sent).toHaveLength(1);
    expect(sent[0]!.body).toBeUndefined();
    expect(sent[0]!.auth).toBe('Bearer access-2');
    expect(sent[0]!.headers.get('Idempotency-Key')).toMatch(KEY);
    // Re-read: the taker's form replaces the take button.
    expect(await screen.findByTestId('submit-form')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: name('接单') })).toBeNull();
    expect(m.to('GET', `/api/v1/bounties/${BOUNTY_ID}`)).toHaveLength(2);
  });

  it('E49 someone else took it first: 「已被接走」 and the page shows the state that won', async () => {
    const m = signedIn({
      [DETAIL]: [() => json(200, OPEN_OTHER), () => json(200, TAKEN_OTHER)],
      [post('take')]: () => apiError(409, 'BOUNTY_ALREADY_TAKEN', '已被接走'),
    });
    renderApp(PATH);
    await confirm('接单');
    expect(await alertText()).toBe('已被接走');
    expect(await screen.findByTestId('card-only')).toBeInTheDocument();
    expect(screen.getByTestId('bounty-status')).toHaveTextContent('进行中');
    expect(screen.queryByRole('button', { name: name('接单') })).toBeNull();
    expect(m.to('GET', `/api/v1/bounties/${BOUNTY_ID}`)).toHaveLength(2);
  });

  it('E49 back in the hall after 「已被接走」: the hall is read again, not shown from the cache', async () => {
    const m = signedIn({
      'GET /api/v1/bounties': () =>
        json(200, { items: [OPEN_OTHER.bounty], page: 1, page_size: 20, has_more: false }),
      [DETAIL]: [() => json(200, OPEN_OTHER), () => json(200, TAKEN_OTHER)],
      [post('take')]: () => apiError(409, 'BOUNTY_ALREADY_TAKEN', '已被接走'),
    });
    renderApp('/bounties');
    // The hall row opens the bounty from its title (prototype Plaza.dc.html), not from the whole row.
    fireEvent.click(within(await screen.findByTestId('bounty-card')).getByRole('link'));
    await confirm('接单');
    expect(await alertText()).toBe('已被接走');
    fireEvent.click(screen.getByTestId('history-back'));
    await screen.findByTestId('bounty-card');
    await waitFor(() => expect(m.to('GET', '/api/v1/bounties')).toHaveLength(2));
  });

  it('E50 reputation below the threshold: how many points are missing', async () => {
    signedIn({
      [DETAIL]: () => json(200, OPEN_OTHER),
      [post('take')]: () =>
        apiError(403, 'REPUTATION_TOO_LOW', '信誉不足', {
          details: { required: 20, current: 5, missing: 15 },
        }),
    });
    renderApp(PATH);
    await confirm('接单');
    expect(await alertText()).toBe('信誉不足：还差 15 分（门槛 20 分，当前 5 分）');
    expect(reputationShortfall({})).toBeNull();
  });

  it('E51 three unfinished bounties already: the server message', async () => {
    signedIn({
      [DETAIL]: () => json(200, OPEN_OTHER),
      [post('take')]: () => apiError(409, 'TAKER_LIMIT_REACHED', '你已有 3 单未完成，请先完成已接的悬赏'),
    });
    renderApp(PATH);
    await confirm('接单');
    expect(await alertText()).toBe('你已有 3 单未完成，请先完成已接的悬赏');
  });

  it('E59 the poster gets no take button on their own bounty; a 403 from the server is shown', async () => {
    signedIn({ [DETAIL]: () => json(200, viewOf('open', 'poster', ['cancel'])) });
    renderApp(PATH);
    expect(await screen.findByRole('button', { name: name('取消悬赏') })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: name('接单') })).toBeNull();
    expect(screen.getByText('你是发起人')).toBeInTheDocument();
  });

  it('E59 a 403 CANNOT_TAKE_OWN_BOUNTY is shown as the server words it', async () => {
    signedIn({
      [DETAIL]: () => json(200, OPEN_OTHER),
      [post('take')]: () => apiError(403, 'CANNOT_TAKE_OWN_BOUNTY', '不能接自己发起的悬赏'),
    });
    renderApp(PATH);
    await confirm('接单');
    expect(await alertText()).toBe('不能接自己发起的悬赏');
  });

  it('E60 a human taking a UTrust AI bounty: 「该悬赏只有 UTrust AI 能接」', async () => {
    signedIn({
      [DETAIL]: () => json(200, viewOf('open', 'other', ['take'], {}, { mode: 'ai' })),
      [post('take')]: () => apiError(403, 'AI_ONLY_BOUNTY', '该悬赏只有 UTrust AI 能接'),
    });
    renderApp(PATH);
    expect(await screen.findByText('UTrust AI 核实')).toBeInTheDocument();
    await confirm('接单');
    expect(await alertText()).toBe('该悬赏只有 UTrust AI 能接');
  });

  it('E61 an excluded taker (reopened after 3 failed prechecks): 「你已接过这一单，不能再接」', async () => {
    signedIn({
      [DETAIL]: () => json(200, OPEN_OTHER),
      [post('take')]: () => apiError(403, 'TAKER_EXCLUDED', '你已接过这一单，不能再接'),
    });
    renderApp(PATH);
    await confirm('接单');
    expect(await alertText()).toBe('你已接过这一单，不能再接');
  });

  it('a deadline that passed: 409 BOUNTY_DEADLINE_PASSED is shown and the bounty read again', async () => {
    const m = signedIn({
      [DETAIL]: () => json(200, OPEN_OTHER),
      [post('take')]: () => apiError(409, 'BOUNTY_DEADLINE_PASSED', '悬赏已过截止时间'),
    });
    renderApp(PATH);
    await confirm('接单');
    expect(await alertText()).toBe('悬赏已过截止时间');
    await waitFor(() => expect(m.to('GET', `/api/v1/bounties/${BOUNTY_ID}`)).toHaveLength(2));
  });

  it('a retry after a network error reuses the key; after a definite answer the next click gets a new key', async () => {
    const m = signedIn({
      [DETAIL]: () => json(200, OPEN_OTHER),
      [post('take')]: [
        () => Promise.reject(new TypeError('offline')),
        () => apiError(409, 'TAKER_LIMIT_REACHED', '你已有 3 单未完成'),
        result('in_progress'),
      ],
    });
    renderApp(PATH);
    await confirm('接单');
    expect(await alertText()).toBe('网络连接失败，请检查网络后重试');
    await confirm('接单');
    await waitFor(() => expect(screen.getByTestId('action-alert')).toHaveTextContent('你已有 3 单未完成'));
    await confirm('接单');
    await waitFor(() => expect(screen.getByTestId('action-alert')).toHaveTextContent('接单成功'));
    const keys = m
      .to('POST', `/api/v1/bounties/${BOUNTY_ID}/take`)
      .map((c) => c.headers.get('Idempotency-Key'));
    expect(keys).toHaveLength(3);
    expect(keys[1]).toBe(keys[0]);
    expect(keys[2]).not.toBe(keys[1]);
  });

  it('another user on a bounty that is taken sees the card only: no actions, no submissions', async () => {
    signedIn({ [DETAIL]: () => json(200, TAKEN_OTHER) });
    renderApp(PATH);
    expect(await screen.findByTestId('card-only')).toBeInTheDocument();
    expect(within(screen.getByTestId('bounty-actions')).queryAllByRole('button')).toHaveLength(0);
    expect(screen.queryByText(/^提交记录（/)).toBeNull();
    expect(screen.queryByTestId('compensation-hold')).toBeNull();
  });

  it('a missing bounty: 「悬赏不存在」', async () => {
    signedIn({ [DETAIL]: () => apiError(404, 'NOT_FOUND', '内容不存在') });
    renderApp(PATH);
    expect(await screen.findByText('悬赏不存在')).toBeInTheDocument();
  });

  it('a guest is asked to log in and nothing but telemetry is sent', async () => {
    const m = mockFetch({ 'POST /api/v1/events': () => json(202, { accepted: 1 }) });
    renderApp(PATH);
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    expect(m.calls.filter((c) => c.path !== '/api/v1/events')).toHaveLength(0);
  });
});

/** Fills item `i` of the submit form. */
function fillItem(i: number, v: { stance?: '支持' | '反驳'; body?: string; url?: string }) {
  const item = screen.getAllByTestId('submit-item')[i]!;
  if (v.stance) fireEvent.click(within(item).getByLabelText(v.stance));
  if (v.body !== undefined)
    fireEvent.change(within(item).getAllByRole('textbox')[0]!, { target: { value: v.body } });
  if (v.url !== undefined)
    fireEvent.change(within(item).getByPlaceholderText('https://...'), { target: { value: v.url } });
  return item;
}

const sendSubmit = () =>
  fireEvent.click(within(screen.getByTestId('submit-form')).getByRole('button', { name: '提交证据' }));

const IN_PROGRESS_TAKER = viewOf('in_progress', 'taker', ['submit']);

describe('FR-BT-4 cancel, submit before the deadline', { timeout: 20_000 }, () => {
  it('E2 the poster cancels an open bounty: reward and hold return, the fee does not', async () => {
    const m = signedIn({
      [DETAIL]: [
        () => json(200, viewOf('open', 'poster', ['cancel'])),
        () => json(200, viewOf('cancelled', 'poster', [], { hold_state: 'released' })),
      ],
      [post('cancel')]: result('cancelled'),
    });
    renderApp(PATH);
    expect(await screen.findByTestId('compensation-hold')).toHaveTextContent('20 积分（冻结中）');
    fireEvent.click(await screen.findByRole('button', { name: name('取消悬赏') }));
    expect(await screen.findByText('取消后赏金和补偿金退回，发布费不退。确定取消？')).toBeInTheDocument();
    fireEvent.click(within(screen.getByRole('tooltip')).getByRole('button', { name: name('确定') }));
    expect(await alertText()).toBe('悬赏已取消，赏金和补偿金已退回');
    expect(m.to('POST', `/api/v1/bounties/${BOUNTY_ID}/cancel`)[0]!.headers.get('Idempotency-Key')).toMatch(
      KEY,
    );
    await waitFor(() => expect(screen.getByTestId('bounty-status')).toHaveTextContent('已取消'));
    expect(screen.getByTestId('compensation-hold')).toHaveTextContent('已退回');
  });

  it('E2 a UTrust AI bounty has no compensation hold: the cancel texts do not mention one', async () => {
    signedIn({
      [DETAIL]: () =>
        json(
          200,
          viewOf('open', 'poster', ['cancel'], { hold_state: 'none', compensation_hold: 0 }, { mode: 'ai' }),
        ),
      [post('cancel')]: result('cancelled'),
    });
    renderApp(PATH);
    fireEvent.click(await screen.findByRole('button', { name: name('取消悬赏') }));
    expect(await screen.findByText('取消后赏金退回，发布费不退。确定取消？')).toBeInTheDocument();
    fireEvent.click(within(screen.getByRole('tooltip')).getByRole('button', { name: name('确定') }));
    expect(await alertText()).toBe('悬赏已取消，赏金已退回');
    expect(screen.queryByTestId('compensation-hold')).toBeNull();
  });

  it('「再想想」 sends nothing', async () => {
    const m = signedIn({ [DETAIL]: () => json(200, viewOf('open', 'poster', ['cancel'])) });
    renderApp(PATH);
    fireEvent.click(await screen.findByRole('button', { name: name('取消悬赏') }));
    fireEvent.click(within(await screen.findByRole('tooltip')).getByRole('button', { name: name('再想想') }));
    expect(m.to('POST', `/api/v1/bounties/${BOUNTY_ID}/cancel`)).toHaveLength(0);
  });

  it('the taker submits two items and a note: the exact body, once, with a key', async () => {
    const m = signedIn({
      [DETAIL]: [
        () => json(200, IN_PROGRESS_TAKER),
        () =>
          json(
            200,
            viewOf('ai_precheck', 'taker', [], { submissions: [submission(1)], submission_count: 1 }),
          ),
      ],
      [post('submit')]: result('ai_precheck'),
    });
    renderApp(PATH);
    expect(await screen.findByTestId('submissions-left')).toHaveTextContent('还可提交 3 次');
    fillItem(0, { stance: '支持', body: '  原始研究  ', url: ' HTTPS://example.com/a ' });
    fireEvent.click(screen.getByTestId('add-item'));
    fillItem(1, { stance: '反驳', body: '另一项研究', url: 'https://example.com/b' });
    fireEvent.change(screen.getByLabelText('补充说明（可选）'), { target: { value: '  两项研究对照  ' } });
    sendSubmit();
    expect(await alertText()).toBe('证据已提交，等待 AI 初审');
    const sent = m.to('POST', `/api/v1/bounties/${BOUNTY_ID}/submit`);
    expect(sent).toHaveLength(1);
    expect(sent[0]!.body).toEqual({
      evidence: [
        { stance: 'support', body: '原始研究', source_url: 'https://example.com/a' },
        { stance: 'refute', body: '另一项研究', source_url: 'https://example.com/b' },
      ],
      note: '两项研究对照',
    });
    expect(sent[0]!.headers.get('Idempotency-Key')).toMatch(KEY);
    expect(await screen.findByTestId('submission')).toHaveTextContent('AI 初审中');
    expect(screen.queryByTestId('submit-form')).toBeNull();
  });

  it('E52 an item without a link or material is refused next to its source field, nothing sent', async () => {
    const m = signedIn({ [DETAIL]: () => json(200, IN_PROGRESS_TAKER) });
    renderApp(PATH);
    await screen.findByTestId('submit-form');
    fillItem(0, { stance: '支持', body: '有来源', url: 'https://example.com/a' });
    fireEvent.click(screen.getByTestId('add-item'));
    const second = fillItem(1, { stance: '反驳', body: '没有来源' });
    sendSubmit();
    expect(await within(second).findByText('请填写来源链接或上传材料')).toBeInTheDocument();
    expect(
      within(screen.getAllByTestId('submit-item')[0]!).queryByText('请填写来源链接或上传材料'),
    ).toBeNull();
    expect(m.to('POST', `/api/v1/bounties/${BOUNTY_ID}/submit`)).toHaveLength(0);
  });

  it('E52 at most 10 items: the add button stops at 10', async () => {
    signedIn({ [DETAIL]: () => json(200, IN_PROGRESS_TAKER) });
    renderApp(PATH);
    await screen.findByTestId('submit-form');
    // Re-queried each time: the list re-renders after every add.
    for (let i = 0; i < 12; i += 1) fireEvent.click(screen.getByTestId('add-item'));
    const add = screen.getByTestId('add-item');
    expect(screen.getAllByTestId('submit-item')).toHaveLength(10);
    expect(add).toBeDisabled();
    expect(add).toHaveTextContent('10/10');
  });

  it('E52 a server field error (evidence[1].source_url) goes next to the second item', async () => {
    signedIn({
      [DETAIL]: () => json(200, IN_PROGRESS_TAKER),
      [post('submit')]: () =>
        apiError(400, 'VALIDATION_FAILED', '来源链接格式不正确', {
          details: {
            fields: [{ field: 'evidence[1].source_url', rule: 'url', message: '来源链接格式不正确' }],
          },
        }),
    });
    renderApp(PATH);
    await screen.findByTestId('submit-form');
    fillItem(0, { stance: '支持', body: '一', url: 'https://example.com/a' });
    fireEvent.click(screen.getByTestId('add-item'));
    const second = fillItem(1, { stance: '支持', body: '二', url: 'https://example.com/b' });
    sendSubmit();
    expect(await within(second).findByText('来源链接格式不正确')).toBeInTheDocument();
    expect(screen.queryByTestId('action-alert')).toBeNull();
    expect(fieldPath('evidence[1].source_url')).toEqual(['evidence', 1, 'source_url']);
    expect(fieldPath('note')).toEqual(['note']);
    expect(fieldPath('evidence[x]')).toBeNull();
  });

  it('E53 submitted after the deadline (server time): the message, the bounty read again', async () => {
    const m = signedIn({
      [DETAIL]: [() => json(200, IN_PROGRESS_TAKER), () => json(200, viewOf('refunded', 'taker', []))],
      [post('submit')]: () => apiError(409, 'BOUNTY_DEADLINE_PASSED', '已过截止时间，不能再提交'),
    });
    renderApp(PATH);
    await screen.findByTestId('submit-form');
    fillItem(0, { stance: '支持', body: '晚了', url: 'https://example.com/a' });
    sendSubmit();
    expect(await alertText()).toBe('已过截止时间，不能再提交');
    await waitFor(() => expect(screen.getByTestId('bounty-status')).toHaveTextContent('已退款'));
    expect(screen.queryByTestId('submit-form')).toBeNull();
    expect(m.to('POST', `/api/v1/bounties/${BOUNTY_ID}/submit`)).toHaveLength(1);
  });

  it('a submission with a material: presign, PUT without the bearer token, then material_keys', async () => {
    const m = signedIn({
      [DETAIL]: () => json(200, IN_PROGRESS_TAKER),
      [PRESIGN]: () =>
        json(200, {
          object_key: `evidence/${USER.id}/OBJ1`,
          upload_url: 'https://minio.test/b/OBJ1',
          method: 'PUT',
          headers: { 'Content-Type': 'image/png' },
          expires_in: 900,
        }),
      'PUT /b/OBJ1': () => new Response(null, { status: 200 }),
      [post('submit')]: result('ai_precheck'),
    });
    renderApp(PATH);
    await screen.findByTestId('submit-form');
    const item = fillItem(0, { stance: '支持', body: '截图' });
    const f = new File(['x'], 'shot.png', { type: 'image/png' });
    fireEvent.change(item.querySelector('input[type="file"]')!, { target: { files: [f] } });
    await within(item).findByText('shot.png');
    sendSubmit();
    expect(await alertText()).toBe('证据已提交，等待 AI 初审');
    expect(m.calls.filter((c) => c.method === 'PUT').every((c) => c.auth === null)).toBe(true);
    // a bounty submission's materials are evidence: no `purpose` (CI-B-030 (5), the server's default)
    expect(m.to('POST', '/api/v1/uploads/presign').map((c) => c.body)).toEqual([
      { filename: 'shot.png', mime: 'image/png', size_bytes: 1 },
    ]);
    expect(m.to('POST', `/api/v1/bounties/${BOUNTY_ID}/submit`)[0]!.body).toEqual({
      evidence: [{ stance: 'support', body: '截图', material_keys: [`evidence/${USER.id}/OBJ1`] }],
    });
  });

  it('a failed upload blocks the submission until 重试 or 移除; a 400 on material_keys shows its message', async () => {
    let n = 0;
    const m = signedIn({
      [DETAIL]: () => json(200, IN_PROGRESS_TAKER),
      [PRESIGN]: () => {
        n += 1;
        return json(200, {
          object_key: `evidence/${USER.id}/OBJ${n}`,
          upload_url: `https://minio.test/b/OBJ${n}`,
          method: 'PUT',
          headers: {},
          expires_in: 900,
        });
      },
      'PUT /b/OBJ1': () => Promise.reject(new TypeError('Failed to fetch')),
      'PUT /b/OBJ2': () => new Response(null, { status: 200 }),
      [post('submit')]: [
        () =>
          apiError(400, 'VALIDATION_FAILED', '填写的内容不符合要求', {
            details: {
              fields: [{ field: 'evidence[0].material_keys', message: '材料无效或已过期，请重新上传' }],
            },
          }),
        result('ai_precheck'),
      ],
    });
    const submits = () => m.to('POST', `/api/v1/bounties/${BOUNTY_ID}/submit`);
    renderApp(PATH);
    await screen.findByTestId('submit-form');
    const item = fillItem(0, { stance: '支持', body: '截图', url: 'https://example.com/a' });
    const f = new File(['x'], 'shot.png', { type: 'image/png' });
    fireEvent.change(item.querySelector('input[type="file"]')!, { target: { files: [f] } });
    await within(item).findByText('shot.png');
    sendSubmit();
    // The browser could not reach the object store: the file is marked failed, nothing is submitted.
    expect(await within(item).findByTestId('material-failed')).toHaveTextContent(
      'shot.png：材料上传失败，请重试',
    );
    sendSubmit();
    expect(await within(item).findByText('有材料上传失败，请重试或移除')).toBeInTheDocument();
    await new Promise((r) => setTimeout(r, 100));
    expect(submits()).toHaveLength(0);
    expect(m.to('POST', '/api/v1/uploads/presign')).toHaveLength(1);
    // 重试 uploads it; the server then refuses the key: its message, and the file is failed again.
    fireEvent.click(within(item).getByRole('button', { name: name('重试') }));
    await waitFor(() => expect(within(item).queryByTestId('material-failed')).toBeNull());
    sendSubmit();
    expect(await within(item).findByTestId('material-failed')).toHaveTextContent(
      'shot.png：材料无效或已过期，请重新上传',
    );
    expect(submits()).toHaveLength(1);
    // 移除: the item goes with its link only.
    fireEvent.click(within(item).getByRole('button', { name: name('移除') }));
    await waitFor(() => expect(within(item).queryByText('shot.png')).toBeNull());
    sendSubmit();
    expect(await alertText()).toBe('证据已提交，等待 AI 初审');
    expect(submits().map((c) => c.body)).toEqual([
      {
        evidence: [
          {
            stance: 'support',
            body: '截图',
            source_url: 'https://example.com/a',
            material_keys: [`evidence/${USER.id}/OBJ2`],
          },
        ],
      },
      { evidence: [{ stance: 'support', body: '截图', source_url: 'https://example.com/a' }] },
    ]);
  });

  it('while a 重试 runs no item can be added or removed, so its result lands on the right file', async () => {
    let n = 0;
    let finish!: () => void;
    const held = new Promise<void>((r) => (finish = r));
    signedIn({
      [DETAIL]: () => json(200, IN_PROGRESS_TAKER),
      [PRESIGN]: () => {
        n += 1;
        return json(200, {
          object_key: `evidence/${USER.id}/OBJ${n}`,
          upload_url: `https://minio.test/b/OBJ${n}`,
          method: 'PUT',
          headers: {},
          expires_in: 900,
        });
      },
      'PUT /b/OBJ1': () => new Response(null, { status: 500 }),
      'PUT /b/OBJ2': () => held.then(() => new Response(null, { status: 200 })),
    });
    renderApp(PATH);
    await screen.findByTestId('submit-form');
    fireEvent.click(screen.getByTestId('add-item'));
    fillItem(0, { stance: '支持', body: '链接', url: 'https://example.com/a' });
    const item = fillItem(1, { stance: '支持', body: '截图' });
    const f = new File(['x'], 'shot.png', { type: 'image/png' });
    fireEvent.change(item.querySelector('input[type="file"]')!, { target: { files: [f] } });
    await within(item).findByText('shot.png');
    sendSubmit();
    const failed = await within(item).findByTestId('material-failed');
    fireEvent.click(within(failed).getByRole('button', { name: name('重试') }));
    const first = screen.getAllByTestId('submit-item')[0]!;
    await waitFor(() => expect(within(first).getByRole('button', { name: name('删除') })).toBeDisabled());
    expect(screen.getByTestId('add-item')).toBeDisabled();
    finish();
    await waitFor(() => expect(within(first).getByRole('button', { name: name('删除') })).toBeEnabled());
    expect(within(item).queryByTestId('material-failed')).toBeNull();
    expect(within(item).queryByText('材料正在上传，请稍候')).toBeNull();
  });

  it('a precheck that sent it back: its reasons as plain text and 「还可提交 2 次」', async () => {
    const failed = submission(1, {
      precheck_status: 'fail',
      precheck_reasons: ['<b>没有</b>回应样本量', '来源不是原始研究'],
    });
    signedIn({
      [DETAIL]: () =>
        json(200, viewOf('in_progress', 'taker', ['submit'], { submissions: [failed], submission_count: 1 })),
    });
    renderApp(PATH);
    const notice = await screen.findByTestId('precheck-failed');
    expect(notice).toHaveTextContent('第 1 次提交被 AI 初审退回，还可提交 2 次');
    expect(notice).toHaveTextContent('<b>没有</b>回应样本量');
    expect(notice.querySelector('b')).toBeNull();
    expect(screen.getByTestId('submissions-left')).toHaveTextContent('还可提交 2 次');
    expect(submissionsLeft({ submission_count: 3, submissions: [] })).toBe(0);
  });

  it('CI-A-012 a sent-back submission after the deadline: the reasons, but no 「还可提交」 and no form unless the server allows submit', async () => {
    const failed = submission(1, { precheck_status: 'fail', precheck_reasons: ['来源不是原始研究'] });
    signedIn({
      [DETAIL]: () =>
        json(200, viewOf('in_progress', 'taker', [], { submissions: [failed], submission_count: 1 })),
    });
    renderApp(PATH);
    const notice = await screen.findByTestId('precheck-failed');
    expect(notice).toHaveTextContent('第 1 次提交被 AI 初审退回');
    expect(notice).toHaveTextContent('来源不是原始研究');
    expect(notice).not.toHaveTextContent('还可提交');
    expect(screen.queryByTestId('submissions-left')).toBeNull();
  });

  it('CI-C-005 the poster and the taker see the submitted materials as download links in the server order', async () => {
    const withFiles = submission(1, {
      precheck_status: 'pass',
      evidence: [
        {
          stance: 'support',
          body: '截图和论文',
          material_keys: ['evidence/u/OBJ1', 'evidence/u/OBJ2', 'evidence/u/OBJ3'],
          materials: [
            {
              id: '01HZ8K3M5Q7R9T1V3X5Z7B9M01',
              mime: 'application/pdf',
              size_bytes: 122_880,
              download_url: 'https://minio.example/a.pdf?X-Amz-Expires=900',
            },
            {
              id: '01HZ8K3M5Q7R9T1V3X5Z7B9M02',
              mime: 'image/png',
              size_bytes: 2_621_440,
              download_url: 'https://minio.example/b.png?X-Amz-Expires=900',
            },
            {
              id: '01HZ8K3M5Q7R9T1V3X5Z7B9M03',
              mime: 'image/jpeg',
              size_bytes: 2048,
              download_url: 'javascript:alert(1)',
            },
          ],
        },
      ],
    });
    for (const role of ['poster', 'taker'] as const) {
      resetAll();
      signedIn({
        [DETAIL]: () =>
          json(
            200,
            viewOf('pending_acceptance', role, [], { submissions: [withFiles], submission_count: 1 }),
          ),
      });
      const view = renderApp(PATH);
      const links = within(await screen.findByTestId('material-links')).getAllByRole('link');
      expect(links.map((a) => a.textContent)).toEqual(['PDF 1（120 KB）', '图片 2（2.5 MB）']);
      expect(links[0]).toHaveAttribute('href', 'https://minio.example/a.pdf?X-Amz-Expires=900');
      expect(links[0]).toHaveAttribute('target', '_blank');
      expect(links[0]!.getAttribute('rel')).toContain('noopener');
      // Anything but http(s) is shown as text, never as a link.
      expect(screen.getByTestId('material-links')).toHaveTextContent('图片 3（2 KB）');
      expect(screen.queryByTestId('material-count')).toBeNull();
      view.unmount();
    }
  });

  it('CI-C-005 a server without materials: the number of files only', async () => {
    const keysOnly = submission(1, {
      precheck_status: 'pass',
      evidence: [{ stance: 'refute', body: '截图', material_keys: ['evidence/u/OBJ1', 'evidence/u/OBJ2'] }],
    });
    signedIn({
      [DETAIL]: () =>
        json(
          200,
          viewOf('pending_acceptance', 'poster', [], { submissions: [keysOnly], submission_count: 1 }),
        ),
    });
    renderApp(PATH);
    expect(await screen.findByTestId('material-count')).toHaveTextContent('材料 2 个');
    expect(screen.queryByTestId('material-links')).toBeNull();
  });
});

const PENDING_POSTER = viewOf('pending_acceptance', 'poster', ['accept', 'reject'], {
  submissions: [submission(1, { precheck_status: 'pass' })],
  submission_count: 1,
  due_at: '2026-12-25T08:00:00Z',
});

describe('FR-BT-6 the poster accepts or rejects', { timeout: 20_000 }, () => {
  it('accept: once with a key; the 48-hour rule is shown', async () => {
    const m = signedIn({
      [DETAIL]: [() => json(200, PENDING_POSTER), () => json(200, viewOf('completed', 'poster', []))],
      [post('accept')]: result('completed'),
    });
    renderApp(PATH);
    expect(await screen.findByTestId('due-hint')).toHaveTextContent(
      '请在 2026/12/25 16:00 前验收，逾期未操作视为通过并结算',
    );
    expect(screen.getByTestId('submission')).toHaveTextContent('初审通过');
    await confirm('验收通过');
    expect(await alertText()).toBe('已验收通过，赏金已结算给接单人');
    const sent = m.to('POST', `/api/v1/bounties/${BOUNTY_ID}/accept`);
    expect(sent).toHaveLength(1);
    expect(sent[0]!.headers.get('Idempotency-Key')).toMatch(KEY);
    await waitFor(() => expect(screen.getByTestId('bounty-status')).toHaveTextContent('已完成'));
  });

  it('reject: under 10 characters the button is disabled and the count shows; then sent trimmed, once', async () => {
    let release!: (r: Response) => void;
    const m = signedIn({
      [DETAIL]: [() => json(200, PENDING_POSTER), () => json(200, viewOf('rejected', 'poster', []))],
      [post('reject')]: () => new Promise<Response>((r) => (release = r)),
    });
    renderApp(PATH);
    fireEvent.click(await screen.findByRole('button', { name: '验收不通过' }));
    const box = screen.getByLabelText('不通过原因');
    fireEvent.change(box, { target: { value: '  不符合标准  ' } });
    expect(screen.getByTestId('reason-count')).toHaveTextContent('已输入 5 字，至少 10 字');
    const send = screen.getByRole('button', { name: '提交不通过' });
    expect(send).toBeDisabled();
    fireEvent.change(box, { target: { value: '  样本量没有写明，不符合标准  ' } });
    expect(screen.getByTestId('reason-count')).toHaveTextContent('已输入 13 字');
    expect(send).toBeEnabled();
    fireEvent.click(send);
    fireEvent.click(send);
    await waitFor(() => expect(m.to('POST', `/api/v1/bounties/${BOUNTY_ID}/reject`)).toHaveLength(1));
    await act(async () => release(json(200, { bounty_id: BOUNTY_ID, status: 'rejected', version: 3 })));
    expect(await alertText()).toBe('已提交验收不通过，等待接单人回应');
    const sent = m.to('POST', `/api/v1/bounties/${BOUNTY_ID}/reject`);
    expect(sent).toHaveLength(1);
    expect(sent[0]!.body).toEqual({ reason: '样本量没有写明，不符合标准' });
    expect(rejectReasonError('一'.repeat(501))).toBe('不通过原因最长 500 个字');
    // Counted in characters like the server: an emoji is one, and 500 of them are accepted, not cut.
    expect(rejectReasonError('😀'.repeat(500))).toBeNull();
  });

  it('E55 the 48-hour job settled first: the 409 is shown and the page shows 已完成', async () => {
    const m = signedIn({
      [DETAIL]: [() => json(200, PENDING_POSTER), () => json(200, viewOf('completed', 'poster', []))],
      [post('reject')]: () => apiError(409, 'ILLEGAL_STATE_TRANSITION', '状态已变化，请刷新后重试'),
    });
    renderApp(PATH);
    fireEvent.click(await screen.findByRole('button', { name: '验收不通过' }));
    fireEvent.change(screen.getByLabelText('不通过原因'), {
      target: { value: '样本量没有写明，不符合标准' },
    });
    fireEvent.click(screen.getByRole('button', { name: '提交不通过' }));
    expect(await alertText()).toBe('状态已变化，请刷新后重试');
    await waitFor(() => expect(screen.getByTestId('bounty-status')).toHaveTextContent('已完成'));
    expect(screen.queryByRole('button', { name: '验收不通过' })).toBeNull();
    // The open reason form goes too: the server no longer allows a reject.
    expect(screen.queryByTestId('reject-form')).toBeNull();
    expect(screen.queryByRole('button', { name: '提交不通过' })).toBeNull();
    expect(m.to('GET', `/api/v1/bounties/${BOUNTY_ID}`)).toHaveLength(2);
  });

  it('E55 accept that lost the race (VERSION_CONFLICT) re-reads the bounty', async () => {
    const m = signedIn({
      [DETAIL]: [() => json(200, PENDING_POSTER), () => json(200, viewOf('completed', 'poster', []))],
      [post('accept')]: () => apiError(409, 'VERSION_CONFLICT', '内容已被修改，请刷新后重试'),
    });
    renderApp(PATH);
    await confirm('验收通过');
    expect(await alertText()).toBe('内容已被修改，请刷新后重试');
    await waitFor(() => expect(m.to('GET', `/api/v1/bounties/${BOUNTY_ID}`)).toHaveLength(2));
  });

  it('the taker waiting for acceptance has no accept or reject; 「AI 初审未完成」 when the precheck was skipped', async () => {
    signedIn({
      [DETAIL]: () =>
        json(
          200,
          viewOf('pending_acceptance', 'taker', [], {
            ai_precheck_skipped: true,
            submissions: [submission(1, { precheck_status: 'skipped' })],
          }),
        ),
    });
    renderApp(PATH);
    expect(await screen.findByText('你是接单人')).toBeInTheDocument();
    expect(screen.getAllByText('AI 初审未完成').length).toBeGreaterThanOrEqual(2);
    expect(screen.queryByRole('button', { name: name('验收通过') })).toBeNull();
    expect(screen.queryByRole('button', { name: '验收不通过' })).toBeNull();
  });
});

const REJECTED_TAKER = viewOf('rejected', 'taker', ['accept_result', 'request_arbitration'], {
  reject_reason: '样本量没有写明，<i>不符合</i>标准',
  submissions: [submission(1, { precheck_status: 'pass' })],
  due_at: '2026-12-26T08:00:00Z',
});

describe('FR-BT-7 the taker accepts the result or requests arbitration', { timeout: 20_000 }, () => {
  it('sees the reason as plain text and the 48-hour rule; accepting the result refunds the poster', async () => {
    const m = signedIn({
      [DETAIL]: [() => json(200, REJECTED_TAKER), () => json(200, viewOf('refunded', 'taker', []))],
      [post('accept-result')]: result('refunded'),
    });
    renderApp(PATH);
    const reason = await screen.findByTestId('reject-reason');
    expect(reason).toHaveTextContent('样本量没有写明，<i>不符合</i>标准');
    expect(reason.querySelector('i')).toBeNull();
    expect(screen.getByTestId('due-hint')).toHaveTextContent(
      '请在 2026/12/26 16:00 前选择，逾期未回应视为接受结果',
    );
    await confirm('接受结果');
    expect(await alertText()).toBe('已接受结果，赏金退回发起人');
    expect(
      m.to('POST', `/api/v1/bounties/${BOUNTY_ID}/accept-result`)[0]!.headers.get('Idempotency-Key'),
    ).toMatch(KEY);
    await waitFor(() => expect(screen.getByTestId('bounty-status')).toHaveTextContent('已退款'));
  });

  it('requests arbitration once; the bounty then links to the arbitration', async () => {
    const ARB = '01HZ8K3M5Q7R9T1V3X5Z7B9A01';
    const m = signedIn({
      [DETAIL]: [
        () => json(200, REJECTED_TAKER),
        () => json(200, viewOf('arbitrating', 'taker', [], { arbitration_id: ARB })),
      ],
      [post('arbitration')]: () => json(201, { id: ARB }),
    });
    renderApp(PATH);
    await confirm('申请仲裁');
    expect(await alertText()).toBe('已申请仲裁');
    expect(m.to('POST', `/api/v1/bounties/${BOUNTY_ID}/arbitration`)).toHaveLength(1);
    expect(await screen.findByTestId('arbitration-link')).toHaveAttribute('href', `/arbitrations/${ARB}`);
    expect(screen.getByTestId('bounty-status')).toHaveTextContent('仲裁中');
  });

  it('an arbitration already requested: the server message', async () => {
    signedIn({
      [DETAIL]: () => json(200, REJECTED_TAKER),
      [post('arbitration')]: () => apiError(409, 'ARBITRATION_ALREADY_REQUESTED', '已经申请过仲裁'),
    });
    renderApp(PATH);
    await confirm('申请仲裁');
    expect(await alertText()).toBe('已经申请过仲裁');
  });

  it('the poster of a rejected bounty only reads: no accept-result or arbitration buttons', async () => {
    signedIn({ [DETAIL]: () => json(200, { ...REJECTED_TAKER, my_role: 'poster', allowed_actions: [] }) });
    renderApp(PATH);
    expect(await screen.findByTestId('reject-reason')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: name('接受结果') })).toBeNull();
    expect(screen.queryByRole('button', { name: name('申请仲裁') })).toBeNull();
  });
});
