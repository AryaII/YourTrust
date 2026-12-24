import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { REFRESH_TOKEN_KEY } from '../auth/session';
import { CLAIM_ID, comment, detail, evidence, page } from '../test/claims';
import { json, mockFetch, tokenPair, type Handler } from '../test/fetchMock';
import { renderApp } from '../test/renderApp';

const DETAIL = `GET /api/v1/claims/${CLAIM_ID}`;
const EVIDENCES = `GET /api/v1/claims/${CLAIM_ID}/evidences`;
const COMMENTS = `GET /api/v1/claims/${CLAIM_ID}/comments`;
const SUMMARY = `GET /api/v1/claims/${CLAIM_ID}/ai-summary`;
const PATH = `/claims/${CLAIM_ID}`;

const E1 = evidence(1);
const E2 = evidence(2, { stance: 'refute' });
const E3 = evidence(3);
const VOTED = detail({
  stats: { credible_count: 3, not_credible_count: 1, like_count: 1, participant_count: 4 },
  my_votes: { like: false, credibility: 'credible' },
  allowed_actions: ['vote', 'comment', 'add_evidence'],
});
const SUMMARY_BODY = {
  claim_id: CLAIM_ID,
  summary: '公告显示停水仅涉及东部 [1]，小区通知与之一致 [2]，另有说法 [7] 未找到来源。',
  generated_at: '2026-12-25T08:00:00Z',
  evidence_count: 2,
  model: 'fake',
  references: [
    { n: 1, evidence_id: E1.id },
    { n: 2, evidence_id: E2.id },
  ],
};

function signedIn(d: ReturnType<typeof detail>, extra: Record<string, Handler | Handler[]> = {}) {
  localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
  return mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
    [DETAIL]: () => json(200, d),
    [EVIDENCES]: () => json(200, page([E1, E2], 1, false, 2)),
    [COMMENTS]: () => json(200, page([comment(1)], 1, false, 1)),
    [SUMMARY]: () => json(200, SUMMARY_BODY),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    ...extra,
  });
}

const item = (id: string) => document.getElementById(`evidence-${id}`)!;
const refLink = (n: number) => screen.findByRole('link', { name: `查看证据 [${n}]` });

describe('FR-PL-3 AI summary references (CI-C-008 (9))', { timeout: 20_000 }, () => {
  const scrolled: Element[] = [];
  beforeEach(() => {
    scrolled.splice(0);
    // jsdom has no layout, so no scrollIntoView: record which element the page scrolls to.
    Element.prototype.scrollIntoView = vi.fn(function (this: Element) {
      scrolled.push(this);
    });
  });
  afterEach(() => {
    delete (Element.prototype as Partial<Element>).scrollIntoView;
  });

  it('each marker with an entry is a link; the evidence list shows the same numbers', async () => {
    signedIn(VOTED);
    renderApp(PATH);
    const card = await screen.findByTestId('ai-summary');
    const text = await within(card).findByTestId('ai-summary-text');
    expect(text).toHaveTextContent(SUMMARY_BODY.summary);
    const links = within(text).getAllByRole('link');
    expect(links.map((a) => a.textContent)).toEqual(['[1]', '[2]']);
    expect(links[0]).toHaveAttribute('href', `#evidence-${E1.id}`);
    await screen.findByText('证据说明 2');
    expect(within(item(E1.id)).getByTestId('evidence-ref')).toHaveTextContent('[1]');
    expect(within(item(E2.id)).getByTestId('evidence-ref')).toHaveTextContent('[2]');
  });

  it('a marker without an entry is plain text', async () => {
    signedIn(VOTED);
    renderApp(PATH);
    const text = await screen.findByTestId('ai-summary-text');
    expect(text).toHaveTextContent('另有说法 [7] 未找到来源');
    expect(within(text).queryByRole('link', { name: '查看证据 [7]' })).toBeNull();
    expect(within(text).getAllByRole('link')).toHaveLength(2);
  });

  it('clicking a marker scrolls to that evidence item and marks it briefly', async () => {
    signedIn(VOTED);
    renderApp(PATH);
    await screen.findByText('证据说明 2');
    fireEvent.click(await refLink(2));
    await waitFor(() => expect(item(E2.id)).toHaveAttribute('data-marked', 'true'));
    expect(scrolled).toEqual([item(E2.id)]);
    // Keyboard users land on the item.
    expect(document.activeElement).toBe(item(E2.id));
    expect(item(E1.id)).not.toHaveAttribute('data-marked');
    // The URL is not changed by the link.
    expect(window.location.hash).toBe('');
    await waitFor(() => expect(item(E2.id)).not.toHaveAttribute('data-marked'), { timeout: 4000 });
  });

  it('from the opinions tab a marker opens the evidence tab first', async () => {
    signedIn(VOTED);
    renderApp(PATH);
    await screen.findByText('证据说明 1');
    fireEvent.click(await screen.findByRole('tab', { name: /^观点/ }));
    await screen.findByTestId('comment-section');
    fireEvent.click(await refLink(1));
    await waitFor(() => expect(item(E1.id)).toHaveAttribute('data-marked', 'true'));
    expect(screen.getByRole('tab', { name: /^事实证据/ })).toHaveAttribute('aria-selected', 'true');
    expect(scrolled).toEqual([item(E1.id)]);
  });

  it('an item on a later page: the pages are loaded until it is there', async () => {
    const m = signedIn(VOTED, {
      [EVIDENCES]: (c) =>
        c.query.get('page') === '2'
          ? json(200, page([E2], 2, false, 3))
          : json(200, page([E1, E3], 1, true, 3)),
    });
    renderApp(PATH);
    await screen.findByText('证据说明 3');
    expect(screen.queryByText('证据说明 2')).toBeNull();
    fireEvent.click(await refLink(2));
    await waitFor(() => expect(item(E2.id)).toHaveAttribute('data-marked', 'true'));
    expect(scrolled).toEqual([item(E2.id)]);
    expect(m.to('GET', `/api/v1/claims/${CLAIM_ID}/evidences`)).toHaveLength(2);
  });

  it('an item that is in no page: nothing is marked and nothing breaks', async () => {
    const m = signedIn(VOTED, { [EVIDENCES]: () => json(200, page([E1], 1, false, 1)) });
    renderApp(PATH);
    await screen.findByText('证据说明 1');
    fireEvent.click(await refLink(2));
    await new Promise((r) => setTimeout(r, 100));
    expect(document.querySelector('[data-marked]')).toBeNull();
    expect(scrolled).toEqual([]);
    expect(m.to('GET', `/api/v1/claims/${CLAIM_ID}/evidences`)).toHaveLength(1);
    // Clicking the marker of a present item afterwards still works.
    fireEvent.click(await refLink(1));
    await waitFor(() => expect(item(E1.id)).toHaveAttribute('data-marked', 'true'));
    expect(scrolled).toEqual([item(E1.id)]);
  });

  it('a later page that fails ends the click; the next click asks for it again', async () => {
    let failing = true;
    const m = signedIn(VOTED, {
      [EVIDENCES]: (c) =>
        c.query.get('page') === '2'
          ? failing
            ? json(500, { code: 'INTERNAL', message: '服务器错误' })
            : json(200, page([E2], 2, false, 3))
          : json(200, page([E1, E3], 1, true, 3)),
    });
    const evidenceCalls = () => m.to('GET', `/api/v1/claims/${CLAIM_ID}/evidences`).length;
    renderApp(PATH);
    await screen.findByText('证据说明 3');
    fireEvent.click(await refLink(2));
    // Page 2 fails, the client retries a 5xx once (App.tsx), fails again: the click is given up.
    await waitFor(() => expect(evidenceCalls()).toBe(3), { timeout: 5000 });
    await screen.findByText('服务器错误');
    await new Promise((r) => setTimeout(r, 300));
    expect(evidenceCalls()).toBe(3);
    expect(scrolled).toEqual([]);
    failing = false;
    fireEvent.click(await refLink(2));
    await waitFor(() => expect(item(E2.id)).toHaveAttribute('data-marked', 'true'));
    expect(evidenceCalls()).toBe(4);
  });

  it('at most 10 evidence pages are loaded for one click', async () => {
    let n = 10;
    const m = signedIn(VOTED, {
      [EVIDENCES]: (c) => {
        const p = Number(c.query.get('page'));
        return json(200, page([evidence(n++)], p, true, null));
      },
    });
    renderApp(PATH);
    await screen.findByText('证据说明 10');
    fireEvent.click(await refLink(2));
    await waitFor(() => expect(m.to('GET', `/api/v1/claims/${CLAIM_ID}/evidences`)).toHaveLength(10));
    await new Promise((r) => setTimeout(r, 200));
    expect(m.to('GET', `/api/v1/claims/${CLAIM_ID}/evidences`)).toHaveLength(10);
    expect(scrolled).toEqual([]);
  });

  it('leaving the evidence tab drops a pending click: no jump when coming back', async () => {
    let release: (() => void) | undefined;
    signedIn(VOTED, {
      [EVIDENCES]: (c) =>
        c.query.get('page') === '2'
          ? new Promise<Response>((r) => (release = () => r(json(200, page([E2], 2, false, 3)))))
          : json(200, page([E1, E3], 1, true, 3)),
    });
    renderApp(PATH);
    await screen.findByText('证据说明 3');
    fireEvent.click(await refLink(2));
    await waitFor(() => expect(release).toBeDefined());
    fireEvent.click(screen.getByRole('tab', { name: /^观点/ }));
    await screen.findByTestId('comment-section');
    release!();
    fireEvent.click(screen.getByRole('tab', { name: /^事实证据/ }));
    await screen.findByText('证据说明 2');
    await new Promise((r) => setTimeout(r, 100));
    expect(document.querySelector('[data-marked]')).toBeNull();
    expect(scrolled).toEqual([]);
  });

  it('no references (older summary): the text as before, no links, no numbers', async () => {
    const old: Partial<typeof SUMMARY_BODY> = { ...SUMMARY_BODY };
    delete old.references;
    signedIn(VOTED, { [SUMMARY]: () => json(200, old) });
    renderApp(PATH);
    const text = await screen.findByTestId('ai-summary-text');
    expect(text).toHaveTextContent(SUMMARY_BODY.summary);
    expect(within(text).queryAllByRole('link')).toHaveLength(0);
    await screen.findByText('证据说明 2');
    expect(screen.queryAllByTestId('evidence-ref')).toHaveLength(0);
  });

  it('markup in the summary stays text next to the links', async () => {
    const evil = '<img src=x onerror="window.__ai=1">整理 [1]';
    signedIn(VOTED, { [SUMMARY]: () => json(200, { ...SUMMARY_BODY, summary: evil }) });
    renderApp(PATH);
    const text = await screen.findByTestId('ai-summary-text');
    await within(text).findByRole('link', { name: '查看证据 [1]' });
    expect(text).toHaveTextContent(evil);
    expect(text.querySelector('img')).toBeNull();
  });

  it('E58 before a credibility vote: no summary and no numbers in the evidence list', async () => {
    const m = signedIn(detail({ my_votes: { like: false, credibility: null }, allowed_actions: ['vote'] }));
    renderApp(PATH);
    await screen.findByText('证据说明 2');
    await screen.findByTestId('user-entry');
    expect(screen.queryByTestId('ai-summary')).toBeNull();
    expect(screen.queryAllByTestId('evidence-ref')).toHaveLength(0);
    expect(m.to('GET', `/api/v1/claims/${CLAIM_ID}/ai-summary`)).toHaveLength(0);
  });
});
