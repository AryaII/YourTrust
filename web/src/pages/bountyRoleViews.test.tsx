import { cleanup, fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import type { components } from '../api/schema';
import { REFRESH_TOKEN_KEY } from '../auth/session';
import { roleBanner } from '../components/bounty/bountyProgress';
import { BOUNTY_ID, viewOf } from '../test/bounties';
import { apiError, json, mockFetch, tokenPair } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';

beforeEach(resetAll);

type BountyDetail = components['schemas']['BountyDetail'];
type Status = BountyDetail['bounty']['status'];
type Role = BountyDetail['my_role'];
type Action = BountyDetail['allowed_actions'][number];

const PATH = `/bounties/${BOUNTY_ID}`;
const DETAIL = `GET /api/v1/bounties/${BOUNTY_ID}`;

/**
 * What the server lists in `allowed_actions` for each state and role (spec 13.4 状态与权限; the server's
 * `bounty.AllowedActions`, proved by `TestFR_BT_10_AllowedActionsOwnedByRole`): the poster owns cancel, accept and
 * reject, the taker submit, accept_result and request_arbitration, anyone else only take.
 */
const SERVER: Record<Status, Record<Role, Action[]>> = {
  open: { poster: ['cancel'], taker: [], other: ['take'] },
  in_progress: { poster: [], taker: ['submit'], other: [] },
  ai_precheck: { poster: [], taker: [], other: [] },
  pending_acceptance: { poster: ['accept', 'reject'], taker: [], other: [] },
  rejected: { poster: [], taker: ['accept_result', 'request_arbitration'], other: [] },
  arbitrating: { poster: [], taker: [], other: [] },
  completed: { poster: [], taker: [], other: [] },
  refunded: { poster: [], taker: [], other: [] },
  cancelled: { poster: [], taker: [], other: [] },
};

const POSTER_ACTIONS: Action[] = ['cancel', 'accept', 'reject'];
const TAKER_ACTIONS: Action[] = ['submit', 'accept_result', 'request_arbitration'];
const OTHER_ACTIONS: Action[] = ['take'];
const OWN: Record<Role, Action[]> = { poster: POSTER_ACTIONS, taker: TAKER_ACTIONS, other: OTHER_ACTIONS };

/** The control each action shows on the page (`BountyActions`). */
const LABEL: Record<Exclude<Action, 'submit' | 'rate'>, string> = {
  take: '接单',
  cancel: '取消悬赏',
  accept: '验收通过',
  reject: '验收不通过',
  accept_result: '接受结果',
  request_arbitration: '申请仲裁',
};

/** Two-character Ant Design buttons get a space between the characters. */
const name = (label: string) => new RegExp(`^${Array.from(label).join('\\s*')}$`);

/** The actions the page offers right now, read from what is on the screen. */
function shown(): Action[] {
  const box = screen.getByTestId('bounty-actions');
  const out: Action[] = [];
  if (within(box).queryByTestId('submit-form')) out.push('submit');
  for (const [a, label] of Object.entries(LABEL) as [Action, string][])
    if (within(box).queryByRole('button', { name: name(label) })) out.push(a);
  return out.sort();
}

function signedIn(detail: BountyDetail) {
  localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
  return mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    [DETAIL]: () => json(200, detail),
  });
}

const CASES = (Object.keys(SERVER) as Status[]).flatMap((s) =>
  (['poster', 'taker', 'other'] as Role[]).map((r) => [s, r, SERVER[s][r]] as const),
);

describe('FR-BT-10 the poster’s and the taker’s views of the bounty page', { timeout: 20_000 }, () => {
  it('the fixture matches the rule: every action listed for a role is owned by that role', () => {
    for (const [, role, actions] of CASES) for (const a of actions) expect(OWN[role]).toContain(a);
  });

  it.each(CASES)('%s as %s: exactly the actions %j, none of another side', async (status, role, actions) => {
    signedIn(viewOf(status, role, actions));
    renderApp(PATH);
    await screen.findByTestId('bounty-actions');
    expect(shown()).toEqual([...actions].sort());
    const foreign = (Object.keys(OWN) as Role[]).filter((r) => r !== role).flatMap((r) => OWN[r]);
    for (const a of foreign) expect(shown()).not.toContain(a);

    // Each side is told whose view it is; anyone else gets no banner and no role.
    const banner = roleBanner(role);
    if (banner) expect(screen.getByTestId('role-banner')).toHaveTextContent(banner);
    else expect(screen.queryByTestId('role-banner')).toBeNull();
    if (role === 'other') {
      expect(screen.queryByTestId('role-note')).toBeNull();
      expect(screen.queryByTestId('submissions')).toBeNull();
      expect(screen.queryByTestId('no-submissions')).toBeNull();
      expect(screen.queryByTestId('compensation-hold')).toBeNull();
    }
  });

  it('the poster sees 你是发起人 and the taker 你是接单人; the banner names only their own side', async () => {
    signedIn(viewOf('pending_acceptance', 'poster', SERVER.pending_acceptance.poster));
    renderApp(PATH);
    expect(await screen.findByTestId('role-note')).toHaveTextContent('你是发起人');
    expect(screen.getByTestId('role-banner')).toHaveTextContent('【发起人】');
    expect(screen.getByTestId('role-banner')).not.toHaveTextContent('接单人');
    cleanup();
    resetAll();

    signedIn(viewOf('rejected', 'taker', SERVER.rejected.taker));
    renderApp(PATH);
    expect(await screen.findByTestId('role-note')).toHaveTextContent('你是接单人');
    expect(screen.getByTestId('role-banner')).toHaveTextContent('【接单人】');
    expect(screen.getByTestId('role-banner')).not.toHaveTextContent('发起人');
  });

  it('a 403 from the server for an action the page offered is shown as the server words it, nothing else changes', async () => {
    const m = mockFetch({
      'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
      'POST /api/v1/events': () => json(202, { accepted: 1 }),
      [DETAIL]: () => json(200, viewOf('pending_acceptance', 'poster', ['accept', 'reject'])),
      [`POST /api/v1/bounties/${BOUNTY_ID}/accept`]: () => apiError(403, 'FORBIDDEN', '只有发起人可以验收'),
    });
    localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
    renderApp(PATH);
    fireEvent.click(await screen.findByRole('button', { name: name('验收通过') }));
    const tip = await screen.findByRole('tooltip');
    fireEvent.click(within(tip).getByRole('button', { name: name('确定') }));
    expect(await screen.findByTestId('action-alert')).toHaveTextContent('只有发起人可以验收');
    expect(m.to('POST', `/api/v1/bounties/${BOUNTY_ID}/accept`)).toHaveLength(1);
    expect(screen.getByTestId('bounty-status')).toHaveTextContent('待验收');
  });

  it('a guest sees neither side: the login prompt, no bounty read, no action of any role', async () => {
    const m = mockFetch({ 'POST /api/v1/events': () => json(202, { accepted: 1 }) });
    renderApp(PATH);
    expect(await screen.findByText('完整功能请登录')).toBeInTheDocument();
    await waitFor(() => expect(m.calls.filter((c) => c.path !== '/api/v1/events')).toHaveLength(0));
    expect(screen.queryByTestId('bounty-actions')).toBeNull();
    expect(screen.queryByTestId('role-banner')).toBeNull();
    for (const label of Object.values(LABEL))
      expect(screen.queryByRole('button', { name: name(label) })).toBeNull();
  });
});
