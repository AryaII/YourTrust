import { screen, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import type { components } from '../api/schema';
import { REFRESH_TOKEN_KEY } from '../auth/session';
import { BOUNTY_ID, submission, viewOf } from '../test/bounties';
import { json, mockFetch, tokenPair } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);

type BountyDetail = components['schemas']['BountyDetail'];

const PATH = `/bounties/${BOUNTY_ID}`;
const DETAIL = `GET /api/v1/bounties/${BOUNTY_ID}`;

/** The accepted submission as the server sends it to anybody from `result_public_at` on (CI-A-031). */
const ACCEPTED = submission(2, {
  precheck_status: 'pass',
  precheck_reasons: [],
  note: '采访记录见附件',
  evidence: [
    {
      stance: 'refute',
      body: '原始论文并未得出这个结论',
      source_url: 'https://example.com/paper',
      material_keys: ['evidence/u/OBJ1'],
      materials: [
        {
          id: '01HZ8K3M5Q7R9T1V3X5Z7B9M01',
          mime: 'application/pdf',
          size_bytes: 2048,
          download_url: 'https://minio.example/a.pdf?X-Amz-Expires=900',
        },
      ],
    },
    { stance: 'support', body: '<b>不是 HTML</b>' },
  ],
});

function show(view: BountyDetail) {
  localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
  mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    [DETAIL]: () => json(200, view),
  });
  renderApp(PATH);
}

describe('FR-BT-9 悬赏结果 30 天后公开', { timeout: 20_000 }, () => {
  it('a non-party before the public date: the card only, no result and no preview (CI-A-031 (1))', async () => {
    show(viewOf('completed', 'other', [], { submissions: [], submission_count: 2 }));
    expect(await screen.findByTestId('card-only')).toHaveTextContent(
      '提交记录和验收结果只有发起人和接单人能看到。',
    );
    expect(screen.queryByTestId('public-result')).toBeNull();
    expect(screen.queryByTestId('submission')).toBeNull();
    expect(screen.queryByText('公开的核实结果')).toBeNull();
  });

  it('a non-party after the public date: the accepted submission in full under the public-result heading', async () => {
    show(viewOf('completed', 'other', [], { submissions: [ACCEPTED], submission_count: 2 }));
    const section = await screen.findByTestId('public-result');
    expect(within(section).getByText('公开的核实结果')).toBeInTheDocument();
    const items = within(section).getAllByTestId('submission');
    expect(items).toHaveLength(1);
    const item = items[0]!;
    expect(within(item).getByText('被验收的提交')).toBeInTheDocument();
    expect(within(item).getAllByTestId('submission-evidence')).toHaveLength(2);
    expect(within(item).getByText('反驳')).toBeInTheDocument();
    expect(within(item).getByText('原始论文并未得出这个结论')).toBeInTheDocument();
    // Plain text, never markup.
    expect(within(item).getByText('<b>不是 HTML</b>')).toBeInTheDocument();
    expect(within(item).getByRole('link', { name: 'https://example.com/paper' })).toBeInTheDocument();
    const files = within(within(item).getByTestId('material-links')).getAllByRole('link');
    expect(files.map((a) => a.textContent)).toEqual(['PDF 1（2 KB）']);
    expect(within(item).getByText('补充说明：采访记录见附件')).toBeInTheDocument();
    // No pre-check for a non-party: neither the tag nor the reasons, and no "第 N 次提交" numbering.
    expect(within(item).queryByText('初审通过')).toBeNull();
    expect(within(item).queryByTestId('precheck-reasons')).toBeNull();
    expect(within(item).queryByText(/第 \d+ 次提交/)).toBeNull();
    // The party-only blocks stay away.
    expect(screen.queryByTestId('card-only')).toBeNull();
    expect(screen.queryByTestId('submissions')).toBeNull();
    expect(screen.queryByTestId('no-submissions')).toBeNull();
    expect(screen.queryByTestId('compensation-hold')).toBeNull();
  });

  it('a party: unchanged, every submission with its pre-check, no public-result section', async () => {
    for (const role of ['poster', 'taker'] as const) {
      resetAll();
      const first = submission(1, { precheck_status: 'fail', precheck_reasons: ['来源不是原始研究'] });
      show(viewOf('completed', role, [], { submissions: [first, ACCEPTED], submission_count: 2 }));
      const list = await screen.findByTestId('submissions');
      expect(within(list).getByText('提交的证据（2 次）')).toBeInTheDocument();
      expect(within(list).getByText('第 2 次提交')).toBeInTheDocument();
      expect(within(list).getByText('第 1 次提交')).toBeInTheDocument();
      expect(within(list).getByTestId('precheck-reasons')).toHaveTextContent('来源不是原始研究');
      expect(screen.queryByTestId('public-result')).toBeNull();
      expect(screen.queryByText('公开的核实结果')).toBeNull();
      expect(screen.queryByTestId('card-only')).toBeNull();
    }
  });
});
