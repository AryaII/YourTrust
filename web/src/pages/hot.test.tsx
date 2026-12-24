import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { claim, page } from '../test/claims';
import { REFRESH_TOKEN_KEY } from '../auth/session';
import { apiError, json, mockFetch, tokenPair } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);

const HOT = 'GET /api/v1/claims/hot';

describe('FR-CL-1 hot list', () => {
  it('a guest sees the list in the server order, ranked, without a token', async () => {
    // The server sorts by hot_score (ties newest first); the page must not re-sort, even by hot_score.
    const items = [claim(3, { hot_score: 1 }), claim(1, { hot_score: 50 }), claim(2, { hot_score: 50 })];
    const m = mockFetch({ [HOT]: () => json(200, page(items, 1, false)) });
    renderApp('/');
    const cards = await screen.findAllByTestId('claim-card');
    expect(cards.map((c) => within(c).getByRole('link').textContent)).toEqual([
      '说法标题第 3 条',
      '说法标题第 1 条',
      '说法标题第 2 条',
    ]);
    expect(within(cards[0]!).getByRole('link')).toHaveAttribute('href', `/claims/${items[0]!.id}`);
    expect(screen.getByText('1')).toBeInTheDocument();
    const call = m.to('GET', '/api/v1/claims/hot')[0]!;
    expect(call.query.get('page')).toBe('1');
    expect(call.auth).toBeNull();
  });

  it('cards show evidence and comment counts but no vote numbers (no statistics before voting)', async () => {
    mockFetch({ [HOT]: () => json(200, page([claim(7, { vote_count: 987 })])) });
    renderApp('/');
    const card = await screen.findByTestId('claim-card');
    expect(card).toHaveTextContent('证据 7');
    expect(card).toHaveTextContent('评论 14');
    expect(card).toHaveTextContent('健康');
    expect(card).toHaveTextContent('尚无定论');
    expect(card.textContent).not.toContain('987');
    expect(card.textContent).not.toMatch(/票|%/);
  });

  it('shows the verdict of a claim that has one', async () => {
    mockFetch({ [HOT]: () => json(200, page([claim(1, { verdict_state: 'final', verdict: 'refuted' })])) });
    renderApp('/');
    expect(await screen.findByText('定论：不实')).toBeInTheDocument();
  });

  it('an empty list shows 暂时没有热点 and the entry to start one; a guest gets the login prompt', async () => {
    const m = mockFetch({
      [HOT]: () => json(200, page([])),
      'POST /api/v1/events': () => json(202, { accepted: 1 }),
    });
    renderApp('/');
    expect(await screen.findByText('暂时没有热点')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: '发起核实' }));
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    await waitFor(() => expect(m.to('POST', '/api/v1/events')).toHaveLength(1));
    expect(m.to('POST', '/api/v1/events')[0]!.body).toMatchObject({
      events: [{ event_name: 'login_prompted', props: { trigger: 'create_claim' } }],
    });
    expect(screen.getByTestId('location').textContent).toBe('/');
  });

  it('发起核实 above a full list opens the create form for a signed-in user', async () => {
    localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
    mockFetch({
      'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
      [HOT]: () => json(200, page([claim(1), claim(2)])),
    });
    renderApp('/');
    await screen.findAllByTestId('claim-card');
    await screen.findByTestId('user-entry');
    fireEvent.click(screen.getByRole('button', { name: '发起核实' }));
    expect(await screen.findByRole('textbox', { name: '说法标题' })).toBeInTheDocument();
    expect(screen.getByTestId('location').textContent).toBe('/claims/new');
  });

  it('pages through the list with ?page=, at most 5 pages of 20', async () => {
    const m = mockFetch({
      [HOT]: (c) => json(200, page([claim(Number(c.query.get('page')))], Number(c.query.get('page')), true)),
    });
    renderApp('/?page=4');
    expect(await screen.findByText('说法标题第 4 条')).toBeInTheDocument();
    // Ranks continue across pages.
    expect(screen.getByText('61')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /下一页/ }));
    expect(await screen.findByText('说法标题第 5 条')).toBeInTheDocument();
    expect(screen.getByTestId('location').textContent).toBe('/?page=5');
    // has_more is still true, but the list holds only the top 100.
    expect(screen.getByRole('button', { name: /下一页/ })).toBeDisabled();
    fireEvent.click(screen.getByRole('button', { name: /上一页/ }));
    expect(await screen.findByText('说法标题第 4 条')).toBeInTheDocument();
    expect(m.to('GET', '/api/v1/claims/hot').map((c) => c.query.get('page'))).toEqual(['4', '5']);
  });

  it('a page number out of range is clamped', async () => {
    const m = mockFetch({ [HOT]: () => json(200, page([claim(1)], 5, false)) });
    renderApp('/?page=99');
    await screen.findByText('说法标题第 1 条');
    expect(m.to('GET', '/api/v1/claims/hot')[0]!.query.get('page')).toBe('5');
  });

  it('a failed load shows the error and can retry', async () => {
    mockFetch({
      [HOT]: [
        () => apiError(500, 'INTERNAL', '服务器出错了'),
        () => apiError(500, 'INTERNAL', '服务器出错了'),
        () => json(200, page([claim(1)])),
      ],
    });
    renderApp('/');
    // App retries a 5xx once before showing the error.
    expect(await screen.findByText('服务器出错了', {}, { timeout: 3000 })).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: /重\s*试/ }));
    expect(await screen.findByText('说法标题第 1 条')).toBeInTheDocument();
  });
});
