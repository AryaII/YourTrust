import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { apiError, json, mockFetch, tokenPair, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';
import { ticket, ticketPage } from '../test/tickets';
import { rememberSession } from '../test/users';

beforeEach(resetAll);

const MINE = 'GET /api/v1/tickets/mine';
const APPEAL = 'POST /api/v1/appeals';
const KEY = /^[0-9a-f-]{36}$/;
const REASON = '  我只是转述了公告原文，没有泄露任何人的隐私。  ';

/** A decision on the reader's own content that can still be appealed, and one that cannot. */
const DECIDED = ticket(1, {
  stage: 'resolved',
  status: 'done',
  summary: '你的观点被举报：泄露隐私',
  result: '已折叠该观点，核实信誉 −10。',
  can_appeal: true,
});
const OLD = ticket(2, { stage: 'closed', status: 'done', result: '维持原状。', can_appeal: false });
const APPEALED = ticket(3, {
  kind: 'appeal',
  stage: 'submitted',
  status: 'pending',
  summary: '申诉：泄露隐私',
});

function signedIn(handlers: Record<string, Handler | Handler[]>) {
  rememberSession();
  return mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    ...handlers,
  });
}

async function row(id: string) {
  await screen.findAllByTestId('ticket-row');
  return screen.getAllByTestId('ticket-row').find((r) => r.dataset.ticketId === id)!;
}

async function openAndWrite(reason: string) {
  const r = await row(DECIDED.id);
  fireEvent.click(within(r).getByTestId('appeal-open'));
  fireEvent.change(within(r).getByLabelText('申诉理由'), { target: { value: reason } });
  fireEvent.click(within(r).getByRole('button', { name: '提交申诉' }));
  return r;
}

describe('FR-MD-5 申诉入口和表单', { timeout: 20_000 }, () => {
  it('「申诉」 only on a ticket the server marks can_appeal; the form says the rule', async () => {
    signedIn({ [MINE]: () => json(200, ticketPage([DECIDED, OLD])) });
    renderApp('/tickets');
    const r1 = await row(DECIDED.id);
    expect(within(await row(OLD.id)).queryByTestId('appeal-open')).toBeNull();
    fireEvent.click(within(r1).getByTestId('appeal-open'));
    expect(within(r1).getByTestId('appeal-form')).toHaveTextContent(
      '结果发出后 7 天内可以申诉一次，由没参与原处理的审核员复核；申诉期间原处理保持不变。',
    );
  });

  it('a reason under 10 characters is refused before anything is sent', async () => {
    const api = signedIn({ [MINE]: () => json(200, ticketPage([DECIDED])) });
    renderApp('/tickets');
    const r = await openAndWrite('处理错了');
    expect(await within(r).findByText('申诉理由至少 10 个字')).toBeInTheDocument();
    expect(api.to('POST', '/api/v1/appeals')).toHaveLength(0);
  });

  it('sends ticket_id and the trimmed reason with an Idempotency-Key; the list is read again', async () => {
    const api = signedIn({
      [MINE]: [
        () => json(200, ticketPage([DECIDED])),
        () => json(200, ticketPage([APPEALED, { ...DECIDED, can_appeal: false }])),
      ],
      [APPEAL]: () => json(201, APPEALED),
    });
    renderApp('/tickets');
    await openAndWrite(REASON);
    expect(await screen.findByTestId('appeal-sent')).toHaveTextContent(`申诉已提交，编号 ${APPEALED.id}`);
    const [call] = api.to('POST', '/api/v1/appeals');
    expect(call!.body).toEqual({ ticket_id: DECIDED.id, reason: REASON.trim() });
    expect(call!.headers.get('Idempotency-Key')).toMatch(KEY);
    await waitFor(() => expect(screen.getAllByTestId('ticket-row')).toHaveLength(2));
    expect(api.to('GET', '/api/v1/tickets/mine')).toHaveLength(2);
    // the decided ticket keeps the message and has no 「申诉」 any more; the appeal is a ticket of its own
    const r = await row(DECIDED.id);
    expect(within(r).getByTestId('appeal-sent')).toBeInTheDocument();
    expect(within(r).queryByTestId('appeal-open')).toBeNull();
    expect(await row(APPEALED.id)).toHaveTextContent('申诉');
  });

  it('E21 past the 7 days or already appealed: the server message, the list read again, no second try', async () => {
    const api = signedIn({
      [MINE]: [
        () => json(200, ticketPage([DECIDED])),
        () => json(200, ticketPage([{ ...DECIDED, can_appeal: false }])),
      ],
      [APPEAL]: () => apiError(409, 'APPEAL_NOT_ALLOWED', '已超过 7 天申诉期，或该处理已申诉过'),
    });
    renderApp('/tickets');
    const r = await openAndWrite(REASON);
    // once the list says can_appeal=false the form gives way to a notice that keeps the server's message
    const closed = await within(r).findByTestId('appeal-closed');
    expect(closed).toHaveTextContent('此处理已不能再申诉（已申诉或已超过 7 天）');
    expect(closed).toHaveTextContent('已超过 7 天申诉期，或该处理已申诉过');
    expect(api.to('GET', '/api/v1/tickets/mine')).toHaveLength(2);
    expect(within(r).queryByTestId('appeal-form')).toBeNull();
    expect(within(r).queryByTestId('appeal-open')).toBeNull();
    expect(api.to('POST', '/api/v1/appeals')).toHaveLength(1);
  });

  it('the form open while a refetch says the ticket can no longer be appealed: a notice, not a silent vanish', async () => {
    signedIn({
      [MINE]: [
        () => json(200, ticketPage([DECIDED])),
        () => json(200, ticketPage([APPEALED, { ...DECIDED, can_appeal: false }])),
      ],
      [APPEAL]: () => {
        throw new TypeError('network');
      },
      'POST /api/v1/tickets/contact': () => json(201, ticket(9, { kind: 'inquiry' })),
    });
    renderApp('/tickets');
    const r = await openAndWrite(REASON);
    expect(await within(r).findByTestId('appeal-alert')).toHaveTextContent('网络连接失败');
    // another write on the page reads the list again, and it finds the appeal already made (it went through
    // before the connection dropped)
    const form = screen.getByTestId('contact-form');
    fireEvent.change(within(form).getByLabelText('主题'), { target: { value: '折叠规则' } });
    fireEvent.change(within(form).getByLabelText('内容'), { target: { value: '我的观点为什么被折叠了？' } });
    fireEvent.click(within(form).getByRole('button', { name: '发 送' }));
    expect(await within(r).findByTestId('appeal-closed')).toHaveTextContent('申诉工单见「我的工单」列表');
  });

  it('a retry after a network error keeps the same Idempotency-Key', async () => {
    const api = signedIn({
      [MINE]: () => json(200, ticketPage([DECIDED])),
      [APPEAL]: [
        () => {
          throw new TypeError('network');
        },
        () => json(201, APPEALED),
      ],
    });
    renderApp('/tickets');
    const r = await openAndWrite(REASON);
    expect(await within(r).findByTestId('appeal-alert')).toHaveTextContent('网络连接失败');
    fireEvent.click(within(r).getByRole('button', { name: '提交申诉' }));
    expect(await screen.findByTestId('appeal-sent')).toBeInTheDocument();
    const keys = api.to('POST', '/api/v1/appeals').map((c) => c.headers.get('Idempotency-Key'));
    expect(keys).toHaveLength(2);
    expect(keys[0]).toBe(keys[1]);
  });

  it('?appeal=<id> opens the form of that ticket', async () => {
    signedIn({ [MINE]: () => json(200, ticketPage([DECIDED, OLD])) });
    renderApp(`/tickets?appeal=${DECIDED.id}`);
    expect(within(await row(DECIDED.id)).getByTestId('appeal-form')).toBeInTheDocument();
  });

  it('?appeal=<id> of a ticket that cannot be appealed opens nothing', async () => {
    signedIn({ [MINE]: () => json(200, ticketPage([DECIDED, OLD])) });
    renderApp(`/tickets?appeal=${OLD.id}`);
    await row(OLD.id);
    expect(screen.queryByTestId('appeal-form')).toBeNull();
  });
});
