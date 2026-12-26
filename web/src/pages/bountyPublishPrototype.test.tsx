import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { REFRESH_TOKEN_KEY } from '../auth/session';
import { BOUNTY_ID, bounty, bountyDetail } from '../test/bounties';
import { CLAIM_ID, detail } from '../test/claims';
import { apiError, json, mockFetch, tokenPair, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);

const CREATE = 'POST /api/v1/bounties';
const WALLET = 'GET /api/v1/wallet';
const CLAIM = `GET /api/v1/claims/${CLAIM_ID}`;
const PUBLISH = `/bounties/new?claim_id=${CLAIM_ID}`;
const CRITERIA = '找到原始研究并说明样本量';

function wallet(available: number, extra: Record<string, unknown> = {}) {
  return { available, frozen: 0, updated_at: '2026-12-22T09:00:00Z', ...extra };
}

function publishPage(extra: Record<string, Handler | Handler[]> = {}) {
  localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
  return mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    [CLAIM]: () => json(200, detail({ allowed_actions: ['vote', 'create_bounty'] })),
    [WALLET]: () => json(200, wallet(5000)),
    ...extra,
  });
}

async function form() {
  await screen.findByTestId('user-entry');
  const f = await screen.findByTestId('publish-form');
  await screen.findByText(/^可用积分 \d+$/);
  return f;
}

const button = (f: HTMLElement) => within(f).getByRole('button', { name: /并发布/ });
const agree = (f: HTMLElement) => within(f).getByRole('checkbox', { name: /不涉及人肉搜索或他人隐私/ });
const radio = (f: HTMLElement, name: RegExp) => within(f).getByRole('radio', { name });

function fillValid(f: HTMLElement, reward = '200') {
  fireEvent.change(within(f).getByRole('textbox', { name: '验收标准' }), { target: { value: CRITERIA } });
  fireEvent.change(within(f).getByLabelText('悬赏积分'), { target: { value: reward } });
}

describe('FR-BT-1 发起悬赏 as the prototype Bounty.dc.html', { timeout: 20_000 }, () => {
  it('heading, the claim line, the fields in the prototype order, the 发布之后 column; no 「你想查清什么」', async () => {
    publishPage();
    renderApp(PUBLISH);
    const f = await form();
    expect(screen.getByRole('heading', { level: 1, name: '发起悬赏核实' })).toBeInTheDocument();
    const line = screen.getByTestId('publish-claim');
    expect(line).toHaveTextContent('关联说法：喝咖啡会导致骨质疏松');
    expect(within(line).getByRole('link', { name: '喝咖啡会导致骨质疏松' })).toHaveAttribute(
      'href',
      `/claims/${CLAIM_ID}`,
    );
    // Order of the controls: 验收标准, 谁来核实, 悬赏积分, 截止时间, 门槛, pledge, button.
    const order = [
      within(f).getByRole('textbox', { name: '验收标准' }),
      radio(f, /^真人核实/),
      radio(f, /^UTrust AI/),
      within(f).getByLabelText('悬赏积分'),
      within(f).getByLabelText('截止时间'),
      within(f).getByLabelText('接单信誉门槛'),
      agree(f),
      button(f),
    ];
    for (let i = 1; i < order.length; i++)
      expect(
        order[i - 1]!.compareDocumentPosition(order[i]!) & Node.DOCUMENT_POSITION_FOLLOWING,
      ).toBeTruthy();
    expect(within(f).getByText('谁来核实')).toBeInTheDocument();
    expect(within(f).getByText('适合需要实地或采访的问题')).toBeInTheDocument();
    expect(within(f).getByText('适合可公开检索的问题')).toBeInTheDocument();
    expect(screen.queryByText('你想查清什么')).toBeNull();

    const aside = screen.getByTestId('after-publish');
    for (const text of [
      '发布之后',
      '1. 接单人提交证据（选 UTrust AI 时只有 UTrust AI 能接单）',
      '2. AI 初审，不合格最多退回 2 次',
      '3. 你验收；48 小时未处理视为通过',
      '4. 验收不通过时，接单人可以接受结果或申请仲裁',
      '每次发布收 1 积分发布费，无论悬赏结果如何都不退还。',
      '无人接单或截止前没有提交证据时，赏金退还给你。',
      '真人核实另冻结赏金的 20% 作补偿金，悬赏结束时解冻；只有仲裁判你败诉且双方未接受调解时，用来补偿接单人和仲裁员。',
      '结论和关键来源在悬赏完成后立即公开，完整报告 30 天后公开。',
    ])
      expect(within(aside).getByText(text)).toBeInTheDocument();
  });

  it('CI-C-012 (3) the page says one thing about publication: conclusion and key sources at once, the report after 30 days', async () => {
    publishPage();
    renderApp(PUBLISH);
    await form();
    // 「适合可公开检索的问题」 (the UTrust AI card) is about the question, not about publishing the result.
    const lines = screen
      .getAllByText(/公开/)
      .map((e) => e.textContent)
      .filter((t) => t !== '适合可公开检索的问题');
    expect(lines).toEqual(['结论和关键来源在悬赏完成后立即公开，完整报告 30 天后公开。']);
    expect(screen.queryByText(/只有当事人和平台后台能看到/)).toBeNull();
  });

  it('真人核实 is chosen by default; the UTrust AI card switches the mode and is sent', async () => {
    const m = publishPage({ [CREATE]: () => json(201, bountyDetail(bounty(1, { id: BOUNTY_ID }))) });
    renderApp(PUBLISH);
    const f = await form();
    // One named group of two native radios with one name: arrow keys move between them, readers say 「谁来核实」.
    const group = within(f).getByRole('radiogroup', { name: '谁来核实' });
    expect(within(group).getAllByRole('radio')).toHaveLength(2);
    expect(radio(f, /^真人核实/)).toHaveAttribute('name', 'mode');
    expect(radio(f, /^UTrust AI/)).toHaveAttribute('name', 'mode');
    expect(radio(f, /^真人核实/)).toBeChecked();
    expect(radio(f, /^UTrust AI/)).not.toBeChecked();
    const aside = screen.getByTestId('after-publish');
    expect(aside).toHaveTextContent('4. 验收不通过时，接单人可以接受结果或申请仲裁');
    fireEvent.click(radio(f, /^UTrust AI/));
    await waitFor(() => expect(radio(f, /^UTrust AI/)).toBeChecked());
    expect(radio(f, /^真人核实/)).not.toBeChecked();
    // State machine B13: a UTrust AI bounty cannot go to arbitration; a rejection refunds it (B12).
    expect(aside).toHaveTextContent('4. 验收不通过时，赏金退回给你（UTrust AI 核实不进入仲裁）');
    expect(aside).not.toHaveTextContent('申请仲裁');
    fillValid(f);
    fireEvent.click(agree(f));
    fireEvent.click(button(f));
    await waitFor(() => expect(m.to('POST', '/api/v1/bounties')).toHaveLength(1));
    expect(m.to('POST', '/api/v1/bounties')[0]!.body).toMatchObject({ mode: 'ai' });
  });

  it('the button names what is frozen and the fee apart: reward + hold for 真人核实, the reward for UTrust AI', async () => {
    publishPage();
    renderApp(PUBLISH);
    const f = await form();
    expect(button(f)).toHaveTextContent('冻结积分并发布');
    fillValid(f, '200');
    await waitFor(() => expect(button(f)).toHaveTextContent('冻结 240 积分并发布（另收 1 积分发布费）'));
    fireEvent.click(radio(f, /^UTrust AI/));
    await waitFor(() => expect(button(f)).toHaveTextContent('冻结 200 积分并发布（另收 1 积分发布费）'));
    // E45: a reward out of range shows no number on the button.
    fireEvent.change(within(f).getByLabelText('悬赏积分'), { target: { value: '9' } });
    await waitFor(() => expect(button(f)).toHaveTextContent(/^冻结积分并发布$/));
  });

  it('CI-C-004 (4) the button and 发布之后 use Wallet.bounty_fees', async () => {
    publishPage({
      [WALLET]: () => json(200, wallet(5000, { bounty_fees: { publish_fee: 3, compensation_percent: 25 } })),
    });
    renderApp(PUBLISH);
    const f = await form();
    fillValid(f, '201');
    await waitFor(() => expect(button(f)).toHaveTextContent('冻结 251 积分并发布（另收 3 积分发布费）'));
    const aside = screen.getByTestId('after-publish');
    expect(aside).toHaveTextContent('每次发布收 3 积分发布费，无论悬赏结果如何都不退还。');
    expect(aside).toHaveTextContent('真人核实另冻结赏金的 25% 作补偿金');
  });

  it('CI-C-004 without the wallet no fee number is made up, in the button or in 发布之后', async () => {
    publishPage({ [WALLET]: () => apiError(503, 'SERVICE_UNAVAILABLE', '服务暂时不可用，请稍后再试') });
    renderApp(PUBLISH);
    const f = await screen.findByTestId('publish-form');
    fillValid(f, '200');
    expect(await screen.findByText('服务暂时不可用，请稍后再试', {}, { timeout: 8000 })).toBeInTheDocument();
    expect(button(f)).toHaveTextContent(/^冻结积分并发布$/);
    const aside = screen.getByTestId('after-publish');
    expect(aside).toHaveTextContent('每次发布收发布费，无论悬赏结果如何都不退还。');
    expect(aside).toHaveTextContent('真人核实另冻结赏金的一部分作补偿金');
    expect(aside).not.toHaveTextContent(/\d+ 积分发布费|\d+%/);
  });

  it('the pledge must be ticked: unticked → its message and nothing sent; ticked → sent without it', async () => {
    const m = publishPage({ [CREATE]: () => json(201, bountyDetail(bounty(1, { id: BOUNTY_ID }))) });
    renderApp(PUBLISH);
    const f = await form();
    expect(agree(f)).not.toBeChecked();
    expect(within(f).getByText('不涉及人肉搜索或他人隐私，遵守社区规则')).toBeInTheDocument();
    fillValid(f);
    fireEvent.click(button(f));
    expect(await within(f).findByText('请先勾选：不涉及人肉搜索或他人隐私')).toBeInTheDocument();
    expect(m.to('POST', '/api/v1/bounties')).toHaveLength(0);
    fireEvent.click(agree(f));
    await waitFor(() => expect(within(f).queryByText('请先勾选：不涉及人肉搜索或他人隐私')).toBeNull());
    fireEvent.click(button(f));
    await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent(`/bounties/${BOUNTY_ID}`));
    const sent = m.to('POST', '/api/v1/bounties');
    expect(sent).toHaveLength(1);
    expect(sent[0]!.body).not.toHaveProperty('agree');
  });

  it('without a claim: the same heading above the claim picker', async () => {
    publishPage();
    renderApp('/bounties/new');
    await screen.findByTestId('user-entry');
    expect(await screen.findByRole('heading', { level: 1, name: '发起悬赏核实' })).toBeInTheDocument();
    expect(screen.getByTestId('claim-picker')).toHaveTextContent('先选要核实的说法：');
    expect(screen.queryByTestId('publish-form')).toBeNull();
  });
});
