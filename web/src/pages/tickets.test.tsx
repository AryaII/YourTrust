import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { apiError, json, mockFetch, tokenPair, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';
import { ticket, ticketPage } from '../test/tickets';
import { rememberSession } from '../test/users';

beforeEach(resetAll);

const MINE = 'GET /api/v1/tickets/mine';
const CONTACT = 'POST /api/v1/tickets/contact';
const KEY = /^[0-9a-f-]{36}$/;

function signedIn(handlers: Record<string, Handler | Handler[]>) {
  rememberSession();
  return mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    ...handlers,
  });
}

const rows = () => screen.findAllByTestId('ticket-row');
const current = (row: HTMLElement) =>
  row.querySelector('.ant-steps-item-process, .ant-steps-item-finish:last-child');

describe('FR-MD-3 我的工单：进度可见', { timeout: 20_000 }, () => {
  it('each ticket: kind, summary, status, the five steps with the current one, submitted and due times', async () => {
    signedIn({
      [MINE]: () =>
        json(
          200,
          ticketPage([
            ticket(1, { stage: 'submitted', status: 'pending', summary: '举报：观点「别信，都是假的」' }),
            ticket(2, {
              kind: 'inquiry',
              stage: 'human_review',
              status: 'processing',
              summary: '咨询：折叠规则',
            }),
            ticket(3, {
              kind: 'report',
              stage: 'closed',
              status: 'done',
              result: '已折叠该证据，作者核实信誉 −10。',
            }),
          ]),
        ),
    });
    renderApp('/tickets');
    const [r1, r2, r3] = await rows();

    expect(r1).toHaveTextContent('举报');
    expect(r1).toHaveTextContent('举报：观点「别信，都是假的」');
    expect(r1).toHaveTextContent('待处理');
    const steps = [...r1!.querySelectorAll('.ant-steps-item-title')].map((e) => e.textContent);
    expect(steps).toEqual(['已提交', 'AI 初筛', '人工审核', '处理结果', '结案']);
    expect(within(r1!).getByTestId('ticket-steps')).toHaveAttribute('data-stage', 'submitted');
    expect(r1!.querySelector('.ant-steps-item-process')).toHaveTextContent('已提交');
    expect(within(r1!).getByTestId('ticket-times')).toHaveTextContent(
      `编号 ${ticket(1).id} · 提交于 2026/12/21 17:00 · 处理时限 2026/12/23 17:00`,
    );

    expect(r2).toHaveTextContent('咨询');
    expect(r2).toHaveTextContent('处理中');
    expect(r2!.querySelector('.ant-steps-item-process')).toHaveTextContent('人工审核');

    // closed: every step done, the result as plain text, no due time any more
    expect(r3).toHaveTextContent('已处理');
    expect(r3!.querySelectorAll('.ant-steps-item-finish')).toHaveLength(5);
    expect(current(r3!)).toHaveTextContent('结案');
    expect(within(r3!).getByTestId('ticket-result')).toHaveTextContent(
      '处理结果：已折叠该证据，作者核实信誉 −10。',
    );
    expect(within(r3!).getByTestId('ticket-times')).not.toHaveTextContent('处理时限');
  });

  it('加载更多 reads the next page while has_more', async () => {
    const api = signedIn({
      [MINE]: [
        () => json(200, ticketPage([ticket(1)], 1, true)),
        () => json(200, ticketPage([ticket(2)], 2, false)),
      ],
    });
    renderApp('/tickets');
    expect(await rows()).toHaveLength(1);
    fireEvent.click(screen.getByRole('button', { name: '加载更多' }));
    await waitFor(() => expect(screen.getAllByTestId('ticket-row')).toHaveLength(2));
    expect(screen.queryByRole('button', { name: '加载更多' })).toBeNull();
    expect(api.to('GET', '/api/v1/tickets/mine').map((c) => c.query.get('page'))).toEqual(['1', '2']);
  });

  it('CI-C-020 a failed refetch keeps the rows with the error bar above them', async () => {
    signedIn({
      [MINE]: [
        () => json(200, ticketPage([ticket(1)])),
        () => apiError(500, 'INTERNAL', '服务器出错了，请稍后再试'),
      ],
      [CONTACT]: () => json(201, ticket(9, { kind: 'inquiry' })),
    });
    renderApp('/tickets');
    expect(await rows()).toHaveLength(1);
    const form = screen.getByTestId('contact-form');
    fireEvent.change(within(form).getByLabelText('主题'), { target: { value: '折叠规则' } });
    fireEvent.change(within(form).getByLabelText('内容'), { target: { value: '我的观点为什么被折叠了？' } });
    fireEvent.click(within(form).getByRole('button', { name: '发 送' }));
    expect(await screen.findByTestId('refetch-error', {}, { timeout: 5000 })).toBeInTheDocument();
    expect(screen.getAllByTestId('ticket-row')).toHaveLength(1);
  });

  it('CI-C-020 a failed 加载更多 keeps the rows and offers the retry', async () => {
    signedIn({
      [MINE]: [
        () => json(200, ticketPage([ticket(1)], 1, true)),
        () => apiError(500, 'INTERNAL', '服务器出错了，请稍后再试'),
      ],
    });
    renderApp('/tickets');
    expect(await rows()).toHaveLength(1);
    fireEvent.click(screen.getByRole('button', { name: '加载更多' }));
    expect(await screen.findByTestId('refetch-error', {}, { timeout: 5000 })).toBeInTheDocument();
    expect(screen.getAllByTestId('ticket-row')).toHaveLength(1);
  });

  it('no ticket yet: says so; a failed first read shows the error with a retry', async () => {
    signedIn({
      [MINE]: [
        () => apiError(500, 'INTERNAL', '服务器出错了，请稍后再试'),
        () => apiError(500, 'INTERNAL', '服务器出错了，请稍后再试'),
        () => json(200, ticketPage([])),
      ],
    });
    renderApp('/tickets');
    expect(await screen.findByText('服务器出错了，请稍后再试')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /重\s*试/ }));
    expect(await screen.findByText(/还没有工单/)).toBeInTheDocument();
  });
});

describe('FR-MD-6 审核中心统一入口', { timeout: 20_000 }, () => {
  it('one page: 我的工单, 联系审核团队, 提交申诉, 申请仲裁; reached from the user menu', async () => {
    signedIn({ [MINE]: () => json(200, ticketPage([])) });
    renderApp('/');
    fireEvent.mouseEnter(await screen.findByTestId('user-entry'));
    fireEvent.click(await screen.findByText('审核中心'));
    await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent('/tickets'));
    expect(await screen.findByRole('heading', { name: '审核中心' })).toBeInTheDocument();
    for (const title of ['我的工单', '联系审核团队', '提交申诉', '申请仲裁'])
      expect(screen.getByText(title, { selector: '.ant-card-head-title' })).toBeInTheDocument();
    expect(screen.getByText(/结果发出后 7 天内可以申诉一次/)).toBeInTheDocument();
    expect(screen.getByText(/在那个悬赏的详情页点「申请仲裁」/)).toBeInTheDocument();
  });

  it('联系审核团队: the lengths of the contract are checked before anything is sent', async () => {
    const api = signedIn({ [MINE]: () => json(200, ticketPage([])) });
    renderApp('/tickets');
    const form = await screen.findByTestId('contact-form');
    fireEvent.change(within(form).getByLabelText('主题'), { target: { value: ' 问 ' } });
    fireEvent.change(within(form).getByLabelText('内容'), { target: { value: '太短了' } });
    fireEvent.click(within(form).getByRole('button', { name: '发 送' }));
    expect(await within(form).findByText('主题至少 2 个字')).toBeInTheDocument();
    expect(within(form).getByText('内容至少 10 个字')).toBeInTheDocument();
    expect(api.to('POST', '/api/v1/tickets/contact')).toHaveLength(0);
  });

  it('联系审核团队: sends the trimmed text with an Idempotency-Key, shows the new ticket and reads the list again', async () => {
    const sent = ticket(9, { kind: 'inquiry', summary: '咨询：折叠规则', due_at: '2026-12-24T09:00:00Z' });
    const api = signedIn({
      [MINE]: [() => json(200, ticketPage([])), () => json(200, ticketPage([sent]))],
      [CONTACT]: () => json(201, sent),
    });
    renderApp('/tickets');
    const form = await screen.findByTestId('contact-form');
    fireEvent.change(within(form).getByLabelText('主题'), { target: { value: '  折叠规则  ' } });
    fireEvent.change(within(form).getByLabelText('内容'), {
      target: { value: ' 我的观点为什么被折叠了？想知道依据。 ' },
    });
    fireEvent.click(within(form).getByRole('button', { name: '发 送' }));
    expect(await screen.findByTestId('contact-sent')).toHaveTextContent(
      `已发送，编号 ${sent.id}，处理时限 2026/12/24 17:00`,
    );
    const [call] = api.to('POST', '/api/v1/tickets/contact');
    expect(call!.body).toEqual({ subject: '折叠规则', body: '我的观点为什么被折叠了？想知道依据。' });
    expect(call!.headers.get('Idempotency-Key')).toMatch(KEY);
    expect(await rows()).toHaveLength(1);
    expect(api.to('GET', '/api/v1/tickets/mine')).toHaveLength(2);
    expect(within(form).getByLabelText('主题')).toHaveValue('');
  });

  it('联系审核团队: a retry after a 503 keeps the key; a field error sits under its field', async () => {
    const api = signedIn({
      [MINE]: () => json(200, ticketPage([])),
      [CONTACT]: [
        () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用，请稍后再试'),
        () =>
          apiError(422, 'VALIDATION_FAILED', '填写的内容不符合要求', {
            details: { fields: [{ field: 'subject', message: '主题含有不允许的内容' }] },
          }),
      ],
    });
    renderApp('/tickets');
    const form = await screen.findByTestId('contact-form');
    fireEvent.change(within(form).getByLabelText('主题'), { target: { value: '折叠规则' } });
    fireEvent.change(within(form).getByLabelText('内容'), { target: { value: '我的观点为什么被折叠了？' } });
    fireEvent.click(within(form).getByRole('button', { name: '发 送' }));
    expect(await screen.findByTestId('contact-alert')).toHaveTextContent('服务暂时不可用');
    fireEvent.click(within(form).getByRole('button', { name: '发 送' }));
    expect(await within(form).findByText('主题含有不允许的内容')).toBeInTheDocument();
    const keys = api.to('POST', '/api/v1/tickets/contact').map((c) => c.headers.get('Idempotency-Key'));
    expect(keys).toHaveLength(2);
    expect(keys[0]).toBe(keys[1]);
  });

  it('a guest gets the login prompt and no ticket is read', async () => {
    const api = mockFetch({
      'POST /api/v1/auth/refresh': () => apiError(401, 'UNAUTHENTICATED', '登录已过期'),
      'POST /api/v1/events': () => json(202, { accepted: 1 }),
    });
    renderApp('/tickets');
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    expect(api.to('GET', '/api/v1/tickets/mine')).toHaveLength(0);
  });
});
