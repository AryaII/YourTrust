import { screen, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import type { components } from '../api/schema';
import { REFRESH_TOKEN_KEY } from '../auth/session';
import { droppedText, durationText } from '../lib/bountyLabels';
import { BOUNTY_ID, submission, viewOf } from '../test/bounties';
import { json, mockFetch, tokenPair } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);

type AiProcess = components['schemas']['AiProcess'];

const PATH = `/bounties/${BOUNTY_ID}`;
const DETAIL = `GET /api/v1/bounties/${BOUNTY_ID}`;
const AI_TAKER = { id: '01HZ8K3M5Q7R9T1V3X5Z7B9A11', nickname: 'UTrust AI' };

const PROCESS: AiProcess = {
  steps: 9,
  searches: 3,
  sources_read: 6,
  sources_used: 2,
  sources_dropped: [
    { url: 'https://example.com/a', reason: 'unreachable' },
    { url: 'https://example.com/b', reason: 'irrelevant' },
    { url: 'https://example.com/c', reason: 'not_grounded' },
    { url: 'https://example.com/d', reason: 'duplicate' },
    { url: 'javascript:alert(1)', reason: 'low_quality' },
  ],
  stopped_by: 'finished',
  duration_ms: 125_400,
};

function showPoster(s: components['schemas']['Submission']) {
  localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
  mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    [DETAIL]: () =>
      json(
        200,
        viewOf(
          'pending_acceptance',
          'poster',
          ['accept'],
          { taker: AI_TAKER, submissions: [s], submission_count: 1 },
          { mode: 'ai' },
        ),
      ),
  });
  renderApp(PATH);
}

describe('FR-BT-11 AI 核实过程', { timeout: 20_000 }, () => {
  it('a UTrust AI submission shows the counts, the dropped sources with their reasons, the ending and the time', async () => {
    showPoster(submission(1, { precheck_status: 'skipped', ai_process: PROCESS }));
    const panel = await screen.findByTestId('ai-process');
    expect(within(panel).getByText('AI 核实过程')).toBeInTheDocument();
    expect(within(panel).getByTestId('ai-process-counts')).toHaveTextContent(
      '搜索 3 次 · 阅读 6 个来源 · 采用 2 个 · 放弃 5 个',
    );
    const dropped = within(panel).getByTestId('ai-process-dropped');
    for (const words of ['无法打开', '与问题无关', '内容对不上', '重复', '质量低']) {
      expect(dropped).toHaveTextContent(`（${words}）`);
    }
    expect(within(panel).getByTestId('ai-process-end')).toHaveTextContent(
      '结束方式：正常完成 · 用时 2 分 5 秒',
    );
    expect(panel).toHaveTextContent('AI 只整理证据，不替你验收');
  });

  it('CI-D-015 (6) every dropped URL is plain text, a javascript: URL included: no link anywhere in the panel', async () => {
    showPoster(submission(1, { ai_process: PROCESS }));
    const panel = await screen.findByTestId('ai-process');
    expect(within(panel).getByText('javascript:alert(1)')).toBeInTheDocument();
    expect(within(panel).getByText('https://example.com/a')).toBeInTheDocument();
    expect(panel.querySelector('a')).toBeNull();
    expect(within(panel).queryByRole('link')).toBeNull();
  });

  it('how the run ended, for each stopped_by; no dropped list when nothing was dropped', async () => {
    showPoster(
      submission(1, {
        ai_process: { ...PROCESS, sources_dropped: [], stopped_by: 'timeout', duration_ms: 42_900 },
      }),
    );
    const panel = await screen.findByTestId('ai-process');
    expect(within(panel).getByTestId('ai-process-counts')).toHaveTextContent('放弃 0 个');
    expect(within(panel).queryByTestId('ai-process-dropped')).toBeNull();
    expect(within(panel).getByTestId('ai-process-end')).toHaveTextContent('结束方式：超时停止 · 用时 42 秒');
  });

  it('a full dropped list (20, the contract maximum) reads 「至少 20 个」: the list may have been cut', async () => {
    const twenty = Array.from({ length: 20 }, (_, i) => ({
      url: `https://example.com/${i}`,
      reason: 'irrelevant' as const,
    }));
    showPoster(submission(1, { ai_process: { ...PROCESS, sources_dropped: twenty } }));
    const panel = await screen.findByTestId('ai-process');
    expect(within(panel).getByTestId('ai-process-counts')).toHaveTextContent('放弃 至少 20 个');
  });

  it('CI-C-018 sources_dropped_total gives the count when present: 35 dropped, 20 listed, no 「至少」', async () => {
    const twenty = Array.from({ length: 20 }, (_, i) => ({
      url: `https://example.com/${i}`,
      reason: 'irrelevant' as const,
    }));
    showPoster(
      submission(1, { ai_process: { ...PROCESS, sources_dropped: twenty, sources_dropped_total: 35 } }),
    );
    const panel = await screen.findByTestId('ai-process');
    const counts = within(panel).getByTestId('ai-process-counts');
    expect(counts).toHaveTextContent('放弃 35 个');
    expect(counts).not.toHaveTextContent('至少');
    expect(within(panel).getByTestId('ai-process-dropped')).toHaveTextContent(
      '放弃的来源（列出其中 20 个）：',
    );
    expect(panel.querySelector('a')).toBeNull();
  });

  it('CI-C-018 a total equal to the list (5 of 5) reads 「放弃 5 个」 and the list has no 「列出其中」', async () => {
    showPoster(submission(1, { ai_process: { ...PROCESS, sources_dropped_total: 5 } }));
    const panel = await screen.findByTestId('ai-process');
    expect(within(panel).getByTestId('ai-process-counts')).toHaveTextContent('放弃 5 个');
    expect(within(panel).getByTestId('ai-process-dropped')).not.toHaveTextContent('列出其中');
  });

  it('droppedText: the total wins, never below the list; without it the list, 「至少」 at 20', () => {
    const list = (n: number) =>
      Array.from({ length: n }, (_, i) => ({ url: `https://e.com/${i}`, reason: 'duplicate' as const }));
    expect(droppedText({ sources_dropped: list(20), sources_dropped_total: 20 })).toBe('20 个');
    expect(droppedText({ sources_dropped: list(3), sources_dropped_total: 0 })).toBe('3 个');
    expect(droppedText({ sources_dropped: list(0), sources_dropped_total: 0 })).toBe('0 个');
    expect(droppedText({ sources_dropped: list(19) })).toBe('19 个');
    expect(droppedText({ sources_dropped: list(20) })).toBe('至少 20 个');
  });

  it('a reason or an ending this page does not know yet still reads as words, never undefined', async () => {
    const odd = {
      ...PROCESS,
      sources_dropped: [{ url: 'https://example.com/x', reason: 'paywalled' }],
      stopped_by: 'cancelled',
    } as unknown as AiProcess;
    showPoster(submission(1, { ai_process: odd }));
    const panel = await screen.findByTestId('ai-process');
    expect(within(panel).getByTestId('ai-process-dropped')).toHaveTextContent('（其他原因）');
    expect(within(panel).getByTestId('ai-process-end')).toHaveTextContent('结束方式：已结束');
    expect(panel).not.toHaveTextContent('undefined');
  });

  it('a submission without ai_process (a human taker, or null) shows no panel', async () => {
    showPoster(submission(1, { ai_process: null }));
    await screen.findByTestId('submission');
    expect(screen.queryByTestId('ai-process')).toBeNull();
  });

  it('durationText: under a second, seconds, minutes', () => {
    expect(durationText(0)).toBe('不到 1 秒');
    expect(durationText(999)).toBe('不到 1 秒');
    expect(durationText(59_999)).toBe('59 秒');
    expect(durationText(60_000)).toBe('1 分');
    expect(durationText(61_000)).toBe('1 分 1 秒');
  });
});
