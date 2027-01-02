import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { CLAIM_ID, comment, detail, evidence, page } from '../test/claims';
import { apiError, json, mockFetch, tokenPair, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';
import { ticket } from '../test/tickets';
import { rememberSession } from '../test/users';

beforeEach(resetAll);

const DETAIL = `GET /api/v1/claims/${CLAIM_ID}`;
const EVIDENCES = `GET /api/v1/claims/${CLAIM_ID}/evidences`;
const COMMENTS = `GET /api/v1/claims/${CLAIM_ID}/comments`;
const REPORT = 'POST /api/v1/reports';
const KEY = /^[0-9a-f-]{36}$/;
const OTHER = { id: '01HZ8K3M5Q7R9T1V3X5Z7B9O99', nickname: '路人丁' };
const OTHERS_EVIDENCE = evidence(2, { author: OTHER, body: '这张截图是伪造的' });
const OWN_EVIDENCE = evidence(1);
const OTHERS_COMMENT = comment(2, { user: OTHER, body: '别信，都是假的' });

function claimPage(allowed: string[], extra: Record<string, Handler | Handler[]> = {}) {
  return {
    [DETAIL]: () => json(200, detail({ allowed_actions: allowed })),
    [EVIDENCES]: () => json(200, page([OWN_EVIDENCE, OTHERS_EVIDENCE], 1, false, 2)),
    [COMMENTS]: () => json(200, page([comment(1), OTHERS_COMMENT], 1, false, 2)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    ...extra,
  };
}

function signedIn(handlers: Record<string, Handler | Handler[]>) {
  rememberSession();
  return mockFetch({ 'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)), ...handlers });
}

const reportPath = (type: string, id: string) => `/reports/new?type=${type}&id=${id}`;

async function fillAndSubmit(category: string, detail?: string) {
  fireEvent.click(await screen.findByRole('radio', { name: category }));
  if (detail !== undefined)
    fireEvent.change(screen.getByLabelText('具体说明'), { target: { value: detail } });
  fireEvent.click(screen.getByRole('button', { name: '提交举报' }));
}

describe('FR-MD-1 举报入口（说法页）', { timeout: 20_000 }, () => {
  it('signed in: 「举报这条说法」 in the header, 「举报」 on evidence and opinions of others, never on your own', async () => {
    signedIn(claimPage(['vote', 'comment', 'report']));
    renderApp(`/claims/${CLAIM_ID}`);
    expect(await screen.findByTestId('report-claim')).toHaveTextContent('举报这条说法');
    expect(within(screen.getByTestId('claim-header')).getByTestId('report-claim')).toBeInTheDocument();
    const items = await screen.findAllByTestId('evidence');
    expect(within(items[0]!).queryByTestId('report-evidence')).toBeNull();
    expect(within(items[1]!).getByTestId('report-evidence')).toHaveTextContent('举报');

    fireEvent.click(screen.getByRole('tab', { name: /观点/ }));
    const comments = await screen.findAllByTestId('comment');
    expect(within(comments[0]!).queryByTestId('report-comment')).toBeNull();
    expect(within(comments[1]!).getByTestId('report-comment')).toBeInTheDocument();
  });

  it('without `report` for the claim: no claim entry; evidence and opinions of others stay reportable (CI-C-021 (9))', async () => {
    signedIn(claimPage(['vote', 'comment']));
    renderApp(`/claims/${CLAIM_ID}`);
    const items = await screen.findAllByTestId('evidence');
    expect(screen.queryByTestId('report-claim')).toBeNull();
    expect(within(items[0]!).queryByTestId('report-evidence')).toBeNull();
    expect(within(items[1]!).getByTestId('report-evidence')).toBeInTheDocument();
  });

  it('a guest sees the entry and gets the login prompt; nothing is sent', async () => {
    const api = mockFetch({
      'POST /api/v1/auth/refresh': () => apiError(401, 'UNAUTHENTICATED', '登录已过期'),
      ...claimPage([]),
    });
    renderApp(`/claims/${CLAIM_ID}`);
    fireEvent.click(await screen.findByTestId('report-claim'));
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    expect(screen.getByTestId('location')).toHaveTextContent(`/claims/${CLAIM_ID}`);
    expect(api.to('POST', '/api/v1/reports')).toHaveLength(0);
  });

  it('the evidence entry opens the report page for that item, its text in the box', async () => {
    signedIn(claimPage(['report']));
    renderApp(`/claims/${CLAIM_ID}`);
    const items = await screen.findAllByTestId('evidence');
    fireEvent.click(within(items[1]!).getByTestId('report-evidence'));
    expect(await screen.findByTestId('report-form')).toBeInTheDocument();
    expect(screen.getByTestId('location')).toHaveTextContent(reportPath('evidence', OTHERS_EVIDENCE.id));
    expect(screen.getByTestId('report-target')).toHaveTextContent('证据：这张截图是伪造的');
  });
});

describe('FR-MD-1 举报页', { timeout: 20_000 }, () => {
  it('sends target, category and detail with an Idempotency-Key, then shows the ticket and its progress', async () => {
    const api = signedIn({
      [REPORT]: () => json(201, ticket(1, { stage: 'ai_screening', status: 'processing' })),
    });
    renderApp(reportPath('comment', OTHERS_COMMENT.id));
    await fillAndSubmit('泄露隐私或人肉搜索', '  贴出了别人的门牌号  ');

    const done = await screen.findByTestId('report-done');
    expect(done).toHaveTextContent(`举报已提交，编号 ${ticket(1).id}`);
    expect(done).toHaveTextContent('你可以随时在审核中心查看进度');
    expect(within(done).getByTestId('ticket-steps')).toHaveAttribute('data-stage', 'ai_screening');
    expect(done.querySelector('.ant-steps-item-process')).toHaveTextContent('AI 初筛');
    const [call] = api.to('POST', '/api/v1/reports');
    expect(call!.body).toEqual({
      target_type: 'comment',
      target_id: OTHERS_COMMENT.id,
      category: 'privacy_leak',
      detail: '贴出了别人的门牌号',
    });
    expect(call!.headers.get('Idempotency-Key')).toMatch(KEY);

    fireEvent.click(screen.getByRole('button', { name: '去审核中心查看进度' }));
    await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent('/tickets'));
  });

  it('the seven categories of the contract, 恶意举报 included; an empty detail is not sent', async () => {
    const api = signedIn({ [REPORT]: () => json(201, ticket(1)) });
    renderApp(reportPath('claim', CLAIM_ID));
    await screen.findByTestId('report-form');
    expect(screen.getAllByRole('radio').map((r) => r.closest('label')?.textContent)).toEqual([
      '虚假或伪造证据',
      '暴力或煽动',
      '泄露隐私或人肉搜索',
      '广告或灰产',
      '刷分或刷票',
      '恶意举报',
      '其他',
    ]);
    await fillAndSubmit('其他', '   ');
    await screen.findByTestId('report-done');
    expect(api.to('POST', '/api/v1/reports')[0]!.body).toEqual({
      target_type: 'claim',
      target_id: CLAIM_ID,
      category: 'other',
    });
  });

  it('no category: the form says so and nothing is sent', async () => {
    const api = signedIn({});
    renderApp(reportPath('claim', CLAIM_ID));
    fireEvent.click(await screen.findByRole('button', { name: '提交举报' }));
    expect(await screen.findByText('请选择违反了什么规章')).toBeInTheDocument();
    expect(api.to('POST', '/api/v1/reports')).toHaveLength(0);
  });

  it('E16 a report on a target that already has one: the merged ticket the server answers with is shown', async () => {
    const merged = ticket(7, {
      stage: 'human_review',
      status: 'processing',
      created_at: '2026-12-20T01:00:00Z',
    });
    signedIn({ [REPORT]: () => json(201, merged) });
    renderApp(reportPath('evidence', OTHERS_EVIDENCE.id));
    await fillAndSubmit('虚假或伪造证据');
    const done = await screen.findByTestId('report-done');
    expect(done).toHaveTextContent(`编号 ${merged.id}`);
    expect(done).toHaveTextContent('同一内容的重复举报会合并成一张工单');
    expect(done.querySelector('.ant-steps-item-process')).toHaveTextContent('人工审核');
  });

  it('a retry after a network error or a 503 keeps the same Idempotency-Key', async () => {
    let n = 0;
    const api = signedIn({
      [REPORT]: [
        () => {
          n += 1;
          throw new TypeError('network');
        },
        () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用，请稍后再试'),
        () => json(201, ticket(1)),
      ],
    });
    renderApp(reportPath('user', OTHER.id));
    await fillAndSubmit('广告或灰产', '站外导流');
    expect(await screen.findByTestId('report-alert')).toHaveTextContent('网络连接失败');
    fireEvent.click(screen.getByRole('button', { name: '提交举报' }));
    expect(await screen.findByText('服务暂时不可用，请稍后再试')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: '提交举报' }));
    await screen.findByTestId('report-done');
    const keys = api.to('POST', '/api/v1/reports').map((c) => c.headers.get('Idempotency-Key'));
    expect(n).toBe(1);
    expect(keys).toHaveLength(3);
    expect(new Set(keys).size).toBe(1);
  });

  it('a field error of the server sits under its field; ACCOUNT_BANNED is the alert', async () => {
    signedIn({
      [REPORT]: [
        () =>
          apiError(422, 'VALIDATION_FAILED', '填写的内容不符合要求', {
            details: { fields: [{ field: 'detail', message: '具体说明含有不允许的内容' }] },
          }),
        () => apiError(403, 'ACCOUNT_BANNED', '账号已被封禁'),
      ],
    });
    renderApp(reportPath('claim', CLAIM_ID));
    await fillAndSubmit('其他', '说明');
    expect(await screen.findByText('具体说明含有不允许的内容')).toBeInTheDocument();
    expect(screen.queryByTestId('report-alert')).toBeNull();
    fireEvent.change(screen.getByLabelText('具体说明'), { target: { value: '说明二' } });
    fireEvent.click(screen.getByRole('button', { name: '提交举报' }));
    expect(await screen.findByTestId('report-alert')).toHaveTextContent('账号已被封禁');
    expect(screen.queryByTestId('report-done')).toBeNull();
  });

  it('without a target in the address: no form, the way to the entries', async () => {
    const api = signedIn({});
    renderApp('/reports/new?type=planet&id=1');
    expect(await screen.findByTestId('report-no-target')).toHaveTextContent(
      '请从要举报的内容旁边的「举报」进入',
    );
    expect(screen.queryByTestId('report-form')).toBeNull();
    expect(api.to('POST', '/api/v1/reports')).toHaveLength(0);
  });

  it('返回 with no history in the site (opened directly) goes home', async () => {
    signedIn(claimPage(['report']));
    renderApp(reportPath('claim', CLAIM_ID));
    await screen.findByTestId('report-form');
    fireEvent.click(screen.getByRole('button', { name: /^返\s?回$/ }));
    await waitFor(() => expect(screen.getByTestId('location').textContent).toBe('/'));
  });

  it('返回 after the entry on the claim page leads back to the claim', async () => {
    signedIn(claimPage(['report']));
    renderApp(`/claims/${CLAIM_ID}`);
    fireEvent.click(await screen.findByTestId('report-claim'));
    await screen.findByTestId('report-form');
    fireEvent.click(screen.getByRole('button', { name: /^返\s?回$/ }));
    await waitFor(() => expect(screen.getByTestId('location').textContent).toBe(`/claims/${CLAIM_ID}`));
  });

  it('a guest opening the address gets the login prompt', async () => {
    mockFetch({
      'POST /api/v1/auth/refresh': () => apiError(401, 'UNAUTHENTICATED', '登录已过期'),
      'POST /api/v1/events': () => json(202, { accepted: 1 }),
    });
    renderApp(reportPath('claim', CLAIM_ID));
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    expect(screen.queryByTestId('report-form')).toBeNull();
  });
});
