import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { REFRESH_TOKEN_KEY } from '../auth/session';
import { ORDER_ID, topupOrder } from '../test/bounties';
import { apiError, json, mockFetch, tokenPair, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';
import { USER } from '../test/users';
import { TOPUP_NOTE, TOPUP_TERMS } from './TopupPage';

beforeEach(resetAll);

const WALLET = 'GET /api/v1/wallet';
const TOPUP = 'POST /api/v1/topup';
const ORDER = `GET /api/v1/topup/${ORDER_ID}`;
const BALANCE = { available: 520, frozen: 0, updated_at: '2026-12-22T09:00:00Z' };

function signedIn(handlers: Record<string, Handler | Handler[]> = {}) {
  localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
  return mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    [WALLET]: () => json(200, BALANCE),
    ...handlers,
  });
}

const confirmButton = () => screen.getByRole('button', { name: '确认支付' });

async function topupPage() {
  await screen.findByTestId('user-entry');
  await screen.findByRole('button', { name: '确认支付' });
}

function follows(a: Element, b: Element) {
  return Boolean(a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING);
}

function inOrder(...els: Element[]) {
  for (let i = 1; i < els.length; i++) expect(follows(els[i - 1]!, els[i]!)).toBe(true);
}

describe('FR-AC-3 top-up page as the prototype TopUp.dc.html', () => {
  it('heading 积分充值 with 返回个人主页, then the main column in the prototype order', async () => {
    signedIn();
    renderApp('/wallet/topup');
    await topupPage();
    expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent('积分充值');
    expect(screen.getByRole('link', { name: '返回个人主页' })).toHaveAttribute('href', `/users/${USER.id}`);

    const main = screen.getByTestId('topup-main');
    expect(await within(main).findByTestId('topup-available')).toHaveTextContent('520');
    const heading = within(main).getByText('选择金额（1 元 = 10 积分）');
    const group = within(main).getByRole('radiogroup', { name: '选择金额（1 元 = 10 积分）' });
    expect(
      within(group)
        .getAllByRole('radio')
        .map((r) => r.closest('label')?.textContent),
    ).toEqual(['10 元', '50 元', '100 元', '500 元', '其他金额']);
    const method = within(main).getByTestId('topup-method');
    expect(method).toHaveTextContent('模拟支付（不会真的扣款）');
    const terms = within(main).getByTestId('topup-terms');
    expect(terms).toHaveTextContent(TOPUP_TERMS);
    inOrder(
      within(main).getByText('当前可用积分'),
      heading,
      group,
      within(main).getByText('支付方式'),
      method,
      terms,
      confirmButton(),
    );
  });

  it('the right column: 订单摘要, 充值记录 linking to the wallet, and the note', async () => {
    signedIn();
    renderApp('/wallet/topup');
    await topupPage();
    const aside = screen.getByTestId('topup-aside');
    const summary = within(aside).getByTestId('topup-summary');
    expect(summary).toHaveTextContent('订单摘要');
    expect(summary).toHaveTextContent('充值 ¥100，获得 1000 积分');
    expect(await within(summary).findByTestId('topup-after')).toHaveTextContent('支付后余额：1520 积分');
    const records = within(aside).getByTestId('topup-records');
    expect(records).toHaveTextContent('充值记录');
    expect(within(records).getByRole('link', { name: '去钱包查看' })).toHaveAttribute('href', '/wallet');
    expect(within(aside).getByTestId('topup-note')).toHaveTextContent(TOPUP_NOTE);
    inOrder(summary, records, within(aside).getByTestId('topup-note'));
    // The main column comes first.
    inOrder(screen.getByTestId('topup-main'), aside);
  });

  it('E42 the summary follows the amount, and shows no figures for an amount out of range', async () => {
    const m = signedIn();
    renderApp('/wallet/topup');
    await topupPage();
    await screen.findByTestId('topup-available');
    fireEvent.click(screen.getByText('500 元'));
    const summary = screen.getByTestId('topup-summary');
    expect(summary).toHaveTextContent('充值 ¥500，获得 5000 积分');
    expect(within(summary).getByTestId('topup-after')).toHaveTextContent('支付后余额：5520 积分');

    fireEvent.click(screen.getByText('其他金额'));
    // Visible label = accessible name; the range is the description.
    const input = screen.getByLabelText('充值金额（元）');
    expect(input).toHaveAccessibleDescription('10 到 5000 的整数');
    expect(summary).toHaveTextContent('选择 10 到 5000 元的整数金额后显示');
    expect(within(summary).queryByTestId('topup-after')).toBeNull();
    fireEvent.change(input, { target: { value: '9' } });
    await waitFor(() => expect(summary).toHaveTextContent('选择 10 到 5000 元的整数金额后显示'));
    // E42: nothing is ordered for 9 CNY.
    expect(confirmButton()).toBeDisabled();
    fireEvent.click(confirmButton());
    expect(m.to('POST', '/api/v1/topup')).toHaveLength(0);
    fireEvent.change(input, { target: { value: '2000' } });
    await waitFor(() => expect(summary).toHaveTextContent('充值 ¥2000，获得 20000 积分'));
    expect(within(summary).getByTestId('topup-after')).toHaveTextContent('支付后余额：20520 积分');
  });

  it('a failed balance read shows a retry and does not block the order', async () => {
    const m = signedIn({
      // A 5xx read is retried once by the query client before the page shows the error.
      [WALLET]: [
        () => apiError(500, 'INTERNAL', '服务暂时不可用'),
        () => apiError(500, 'INTERNAL', '服务暂时不可用'),
        () => json(200, BALANCE),
      ],
      [TOPUP]: () => json(201, topupOrder()),
      [ORDER]: () => json(200, topupOrder()),
    });
    renderApp('/wallet/topup');
    await topupPage();
    const retry = await screen.findByRole('button', { name: /重\s*试/ }, { timeout: 5000 });
    expect(screen.getByTestId('topup-after')).toHaveTextContent('支付后余额：读取余额后显示');
    expect(confirmButton()).toBeEnabled();
    fireEvent.click(retry);
    expect(await screen.findByTestId('topup-available')).toHaveTextContent('520');
    expect(m.to('GET', '/api/v1/wallet')).toHaveLength(3);
    fireEvent.click(confirmButton());
    expect(await screen.findByTestId('topup-pending')).toBeInTheDocument();
  });

  it('only what the contract has: no payment method choice and no tick box before paying (CI-D-009)', async () => {
    const m = signedIn({ [TOPUP]: () => json(201, topupOrder()), [ORDER]: () => json(200, topupOrder()) });
    renderApp('/wallet/topup');
    await topupPage();
    for (const name of ['支付宝', '微信支付', '银行卡']) expect(screen.queryByText(name)).toBeNull();
    expect(screen.queryByRole('checkbox')).toBeNull();
    expect(confirmButton()).toBeEnabled();
    fireEvent.click(confirmButton());
    expect(await screen.findByTestId('topup-pending')).toBeInTheDocument();
    // The request carries the amount only: nothing the prototype adds is sent.
    expect(m.to('POST', '/api/v1/topup')[0]!.body).toEqual({ amount_cny: 100 });
  });

  it('a refused order: the error sits under the button', async () => {
    signedIn({ [TOPUP]: () => apiError(403, 'ACCOUNT_BANNED', '账号已被封禁') });
    renderApp('/wallet/topup');
    await topupPage();
    fireEvent.click(confirmButton());
    const error = await screen.findByTestId('topup-error');
    expect(error).toHaveTextContent('账号已被封禁');
    inOrder(confirmButton(), error);
  });

  it('following an order keeps the frame: heading, 充值记录 and the note, without the amount summary or a wallet read', async () => {
    const m = signedIn({ [ORDER]: () => json(200, topupOrder()) });
    renderApp(`/wallet/topup?order=${ORDER_ID}`);
    const pending = await screen.findByTestId('topup-pending');
    expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent('积分充值');
    const aside = screen.getByTestId('topup-aside');
    expect(within(aside).getByTestId('topup-records')).toBeInTheDocument();
    expect(within(aside).getByTestId('topup-note')).toHaveTextContent(TOPUP_NOTE);
    expect(screen.queryByTestId('topup-summary')).toBeNull();
    inOrder(pending, aside);
    // The balance is not shown here, so it is not read.
    expect(m.to('GET', '/api/v1/wallet')).toHaveLength(0);
  });
});
