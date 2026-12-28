import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import type { components } from '../api/schema';
import { REFRESH_TOKEN_KEY } from '../auth/session';
import { ARB_ENTRY_OFF, MY_ARBS_EMPTY, MY_CLAIMS_EMPTY, arbitrationDots, hasMore } from '../lib/myLists';
import { certificationText, tabParam } from '../lib/profileLabels';
import { claim, page } from '../test/claims';
import { json, mockFetch, tokenPair, type Handler } from '../test/fetchMock';
import { renderApp, resetAll } from '../test/renderApp';
import { USER } from '../test/users';

beforeEach(resetAll);

type PublicProfile = components['schemas']['PublicProfile'];
type ArbRow = components['schemas']['ArbitrationPage']['items'][number];

const OTHER_ID = '01HZ8K3M5Q7R9T1V3X5Z7B9Q01';
const OWN_PATH = `/users/${USER.id}`;
const ARBS = 'GET /api/v1/arbitrations';
const MY_CLAIMS = 'GET /api/v1/me/claims';

function profile(over: Partial<PublicProfile> = {}): PublicProfile {
  return {
    id: USER.id,
    nickname: USER.nickname,
    reputation: [],
    claims_count: 0,
    evidences_count: 0,
    certifications: [],
    ...over,
  };
}

function arb(n: number, over: Partial<ArbRow> = {}): ArbRow {
  return {
    id: `01HZ8K3M5Q7R9T1V3X5Z7B9A${String(n).padStart(2, '0')}`,
    kind: 'bounty',
    bounty_id: '01HZ8K3M5Q7R9T1V3X5Z7B9B01',
    claim_id: null,
    title: `仲裁的说法 ${n}`,
    status: 'awaiting_statements',
    my_role: 'poster',
    pending: false,
    due_at: '2026-12-30T04:00:00Z',
    created_at: '2026-12-27T08:00:00Z',
    ...over,
  };
}

/** `ArbitrationPage` has `total`, no `has_more`. */
const arbPage = (items: ArbRow[], p = 1, total = items.length) => ({ items, page: p, page_size: 20, total });

/** One row for the probe of the 仲裁 entry (`page_size=1`), the list otherwise. */
function arbHandler(byRole: Partial<Record<'arbitrator' | 'party', ArbRow[]>>): Handler {
  return (c) => {
    const rows = byRole[c.query.get('role') as 'arbitrator' | 'party'] ?? [];
    const size = Number(c.query.get('page_size'));
    return json(200, arbPage(rows.slice(0, size), 1, rows.length));
  };
}

function signedIn(handlers: Record<string, Handler | Handler[]> = {}, me: Record<string, unknown> = {}) {
  localStorage.setItem(REFRESH_TOKEN_KEY, 'refresh-1'); // gitleaks:allow
  return mockFetch({
    'POST /api/v1/auth/refresh': () => json(200, tokenPair(2)),
    'POST /api/v1/events': () => json(202, { accepted: 1 }),
    [`GET /api/v1/users/${USER.id}`]: () => json(200, profile()),
    [`GET /api/v1/users/${OTHER_ID}`]: () => json(200, profile({ id: OTHER_ID, nickname: '林同学' })),
    'GET /api/v1/me': () => json(200, { ...USER, ...me }),
    [ARBS]: arbHandler({}),
    'GET /api/v1/bounties': () => json(200, page([])),
    ...handlers,
  });
}

const entry = () => screen.findByTestId('profile-arbitration-entry');

describe('FR-AC-7', () => {
  describe('我发起的说法 (listMyClaims)', () => {
    it('rows: the title links to the claim, the verdict chip, 已折叠 for a folded one, the counts', async () => {
      const m = signedIn({
        [MY_CLAIMS]: () =>
          json(
            200,
            page([
              claim(1, {
                title: '某路段将封闭一周',
                verdict_state: 'final',
                verdict: 'refuted',
                evidence_count: 4,
              }),
              claim(2, { title: '小区电梯更换', status: 'folded' }),
            ]),
          ),
      });
      renderApp(`${OWN_PATH}?tab=created`);
      const rows = await screen.findAllByTestId('profile-claim');
      expect(rows).toHaveLength(2);
      expect(within(rows[0]!).getByRole('link', { name: '某路段将封闭一周' })).toHaveAttribute(
        'href',
        `/claims/${claim(1).id}`,
      );
      expect(rows[0]).toHaveTextContent('定论：不实');
      expect(rows[0]).toHaveTextContent('证据 4 条 · 观点 2 条');
      expect(rows[1]).toHaveTextContent('已折叠');
      expect(m.to('GET', '/api/v1/me/claims')[0]!.query.get('page_size')).toBe('20');
      expect(screen.getByRole('heading', { level: 2, name: '我发起的说法' })).toBeInTheDocument();
    });

    it('empty: one line', async () => {
      signedIn({ [MY_CLAIMS]: () => json(200, page([])) });
      renderApp(`${OWN_PATH}?tab=created`);
      expect(await screen.findByTestId('profile-my-claims-empty')).toHaveTextContent(MY_CLAIMS_EMPTY);
    });

    it('pages with ?cpage=, separate from the bounties of the same tab', async () => {
      const m = signedIn({
        [MY_CLAIMS]: (c) => {
          const p = Number(c.query.get('page'));
          return json(200, page([claim(p)], p, p === 1));
        },
      });
      renderApp(`${OWN_PATH}?tab=created`);
      const list = await screen.findByTestId('profile-my-claims');
      fireEvent.click(await within(list).findByRole('button', { name: '下一页' }));
      expect(await within(list).findByText('说法标题第 2 条')).toBeInTheDocument();
      expect(screen.getByTestId('location')).toHaveTextContent('?tab=created&cpage=2');
      expect(m.to('GET', '/api/v1/me/claims').map((c) => c.query.get('page'))).toEqual(['1', '2']);
      expect(m.to('GET', '/api/v1/bounties').every((c) => c.query.get('page') === '1')).toBe(true);
    });

    it('another user, or a guest, gets no 我发起的 tab and nothing is asked', async () => {
      const m = signedIn();
      renderApp(`/users/${OTHER_ID}?tab=created`);
      expect(await screen.findByRole('heading', { level: 1, name: '林同学' })).toBeInTheDocument();
      expect(m.to('GET', '/api/v1/me/claims')).toHaveLength(0);
    });
  });

  describe('我参与的仲裁（当事人） (listMyArbitrations, role=party)', () => {
    it('rows link to /arbitrations/{id}; 待你处理 first; kind, state, role and the deadline', async () => {
      const m = signedIn({
        [ARBS]: arbHandler({
          party: [
            arb(1, { pending: true }),
            arb(2, { kind: 'review', status: 'closed', my_role: 'dissenter', due_at: null }),
          ],
        }),
      });
      renderApp(`${OWN_PATH}?tab=records`);
      const section = await screen.findByTestId('profile-arbitrations-party');
      const rows = await within(section).findAllByTestId('profile-arbitration');
      expect(within(rows[0]!).getByRole('link', { name: '仲裁的说法 1' })).toHaveAttribute(
        'href',
        `/arbitrations/${arb(1).id}`,
      );
      expect(rows[0]).toHaveTextContent('待你处理');
      expect(rows[0]).toHaveTextContent('陈述中');
      expect(rows[0]).toHaveTextContent('悬赏仲裁 · 发起人 · 截止 ');
      expect(rows[1]).not.toHaveTextContent('待你处理');
      expect(rows[1]).toHaveTextContent('已结案');
      expect(rows[1]).toHaveTextContent('评审异议仲裁 · 异议评审员（申请人）');
      expect(rows[1]).not.toHaveTextContent('截止');
      const list = m.to('GET', '/api/v1/arbitrations').filter((c) => c.query.get('page_size') === '20');
      expect(list.map((c) => c.query.get('role'))).toEqual(['party']);
    });

    it('empty: one line', async () => {
      signedIn();
      renderApp(`${OWN_PATH}?tab=records`);
      expect(await screen.findByTestId('profile-arbitrations-party-empty')).toHaveTextContent(
        MY_ARBS_EMPTY.party,
      );
    });

    it('pages by total (the envelope has no has_more) with ?apage=', async () => {
      const rows = Array.from({ length: 21 }, (_, i) => arb(i + 1));
      const m = signedIn({
        [ARBS]: (c) => {
          const p = Number(c.query.get('page'));
          const size = Number(c.query.get('page_size'));
          if (c.query.get('role') === 'arbitrator') return json(200, arbPage([], 1, 0));
          return json(200, arbPage(rows.slice((p - 1) * size, p * size), p, rows.length));
        },
      });
      renderApp(`${OWN_PATH}?tab=records`);
      const section = await screen.findByTestId('profile-arbitrations-party');
      expect(await within(section).findAllByTestId('profile-arbitration')).toHaveLength(20);
      fireEvent.click(within(section).getByRole('button', { name: '下一页' }));
      expect(await within(section).findByText('仲裁的说法 21')).toBeInTheDocument();
      expect(within(section).getByRole('button', { name: '下一页' })).toBeDisabled();
      expect(screen.getByTestId('location')).toHaveTextContent('?tab=records&apage=2');
      // the list's own requests (the header's one-row probes have page_size=1)
      const party = m
        .to('GET', '/api/v1/arbitrations')
        .filter((c) => c.query.get('role') === 'party' && c.query.get('page_size') === '20');
      expect(party.map((c) => c.query.get('page'))).toEqual(['1', '2']);
    });
  });

  describe('the 仲裁 entry in the header', () => {
    it('an assigned arbitrator: a link that opens 我担任仲裁员的案件 (role=arbitrator)', async () => {
      const m = signedIn({
        [ARBS]: arbHandler({ arbitrator: [arb(5, { my_role: 'arbitrator', status: 'deciding' })] }),
      });
      renderApp(OWN_PATH);
      const link = await screen.findByRole('link', { name: '仲裁' });
      expect(link).toHaveAttribute('href', `/users/${USER.id}?tab=arb`);
      const probe = m.to('GET', '/api/v1/arbitrations')[0]!;
      expect([probe.query.get('role'), probe.query.get('page_size')]).toEqual(['arbitrator', '1']);
      fireEvent.click(link, { button: 0 });
      await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent('?tab=arb'));
      const section = await screen.findByTestId('profile-arbitrations-arbitrator');
      expect(await within(section).findByRole('link', { name: '仲裁的说法 5' })).toHaveAttribute(
        'href',
        `/arbitrations/${arb(5).id}`,
      );
      expect(section).toHaveTextContent('裁决中');
      expect(section).toHaveTextContent('仲裁员');
      // the view is not one of the tab buttons, so none is pressed
      expect(
        within(screen.getByTestId('profile-tabs'))
          .getAllByRole('button')
          .filter((b) => b.getAttribute('aria-pressed') === 'true'),
      ).toHaveLength(0);
    });

    it('an older server (neither pending_as_* field): pending_arbitrations > 0 puts the dot on 仲裁 only', async () => {
      signedIn(
        { [ARBS]: arbHandler({ arbitrator: [arb(5, { pending: true })] }) },
        { pending_arbitrations: 2 },
      );
      renderApp(OWN_PATH);
      await screen.findByRole('link', { name: /仲裁/ });
      expect(await screen.findByTestId('arbitration-dot')).toHaveTextContent('有待处理的仲裁');
      expect(screen.queryByTestId('records-dot')).toBeNull();
    });

    it('no dot when pending_arbitrations is absent (= 0)', async () => {
      signedIn({ [ARBS]: arbHandler({ arbitrator: [arb(5)] }) });
      renderApp(OWN_PATH);
      await screen.findByRole('link', { name: '仲裁' });
      await new Promise((r) => setTimeout(r, 50));
      expect(screen.queryByTestId('arbitration-dot')).toBeNull();
    });

    it('not an assigned arbitrator: a greyed entry that cannot be clicked, with the reason as its title', async () => {
      signedIn();
      renderApp(OWN_PATH);
      const e = await entry();
      await waitFor(() => expect(e).toHaveAttribute('aria-disabled', 'true'));
      expect(e).toHaveAttribute('title', ARB_ENTRY_OFF);
      expect(screen.queryByRole('link', { name: '仲裁' })).toBeNull();
      // focusable, with the reason as its description (a disabled button would hide it from keyboard users)
      expect(e).not.toBeDisabled();
      expect(e).toHaveAccessibleDescription(ARB_ENTRY_OFF);
      fireEvent.click(e);
      expect(screen.getByTestId('location')).toHaveTextContent(OWN_PATH);
      expect(screen.getByTestId('location')).not.toHaveTextContent('tab=arb');
    });

    it('CI-C-017 (5) pending_as_party > 0: the dot is on 我的记录, not on 仲裁; no party list is read for it', async () => {
      const m = signedIn(
        { [ARBS]: arbHandler({ arbitrator: [arb(5)], party: [arb(1, { pending: true })] }) },
        { pending_arbitrations: 1, pending_as_arbitrator: 0, pending_as_party: 1 },
      );
      renderApp(OWN_PATH);
      await screen.findByRole('link', { name: '仲裁' });
      const tab = screen.getByRole('button', { name: /我的记录/ });
      await waitFor(() => expect(within(tab).getByTestId('records-dot')).toBeInTheDocument());
      expect(screen.queryByTestId('arbitration-dot')).toBeNull();
      // only the one-row probe of the entry (role=arbitrator) is read; no list read places a dot
      expect(m.to('GET', '/api/v1/arbitrations').map((c) => c.query.get('role'))).toEqual(['arbitrator']);
    });

    it('CI-C-017 (5) pending_as_arbitrator > 0: the dot is on 仲裁 even when the first arbitrator row is not pending', async () => {
      signedIn(
        { [ARBS]: arbHandler({ arbitrator: [arb(5, { pending: false })] }) },
        { pending_arbitrations: 1, pending_as_arbitrator: 1, pending_as_party: 0 },
      );
      renderApp(OWN_PATH);
      await screen.findByRole('link', { name: /仲裁/ });
      expect(await screen.findByTestId('arbitration-dot')).toHaveTextContent('有待处理的仲裁');
      expect(screen.queryByTestId('records-dot')).toBeNull();
    });

    it('CI-C-017 (5) both counts > 0: both dots', async () => {
      signedIn(
        { [ARBS]: arbHandler({ arbitrator: [arb(5)] }) },
        { pending_arbitrations: 3, pending_as_arbitrator: 1, pending_as_party: 2 },
      );
      renderApp(OWN_PATH);
      expect(await screen.findByTestId('arbitration-dot')).toBeInTheDocument();
      expect(await screen.findByTestId('records-dot')).toBeInTheDocument();
    });

    it('arbitrationDots: the split wins; pending_arbitrations only while both new fields are absent, and only on 仲裁', () => {
      const me = { ...USER } as components['schemas']['UserMe'];
      expect(arbitrationDots(undefined)).toEqual({ entryDot: false, recordsDot: false });
      expect(arbitrationDots(me)).toEqual({ entryDot: false, recordsDot: false });
      expect(arbitrationDots({ ...me, pending_arbitrations: 2 })).toEqual({
        entryDot: true,
        recordsDot: false,
      });
      expect(arbitrationDots({ ...me, pending_arbitrations: 2, pending_as_party: 2 })).toEqual({
        entryDot: false,
        recordsDot: true,
      });
      expect(arbitrationDots({ ...me, pending_arbitrations: 2, pending_as_arbitrator: 0 })).toEqual({
        entryDot: false,
        recordsDot: false,
      });
    });

    it('another user’s page asks nothing for the entry and shows none; ?tab=arb is ignored there', async () => {
      const m = signedIn();
      renderApp(`/users/${OTHER_ID}?tab=arb`);
      expect(await screen.findByRole('heading', { level: 1, name: '林同学' })).toBeInTheDocument();
      expect(screen.queryByTestId('profile-arbitration-entry')).toBeNull();
      expect(screen.getByTestId('profile-tab-pub')).toBeInTheDocument();
      expect(m.to('GET', '/api/v1/arbitrations')).toHaveLength(0);
      // getMe is the header's (the notification dot, FR-AC-5), asked once; the entry adds nothing
      expect(m.to('GET', '/api/v1/me').length).toBeLessThanOrEqual(1);
    });

    it('a guest gets no entry and nothing is asked', async () => {
      const m = mockFetch({
        'POST /api/v1/events': () => json(202, { accepted: 1 }),
        [`GET /api/v1/users/${USER.id}`]: () => json(200, profile()),
      });
      renderApp(OWN_PATH);
      expect(await screen.findByRole('heading', { level: 1, name: USER.nickname })).toBeInTheDocument();
      expect(screen.queryByTestId('profile-arbitration-entry')).toBeNull();
      expect(m.to('GET', '/api/v1/arbitrations')).toHaveLength(0);
    });
  });

  describe('认证 in the header (certification_details, CI-B-025 (2))', () => {
    it('shows each approved certification, a domain one with its domain', async () => {
      signedIn({
        [`GET /api/v1/users/${OTHER_ID}`]: () =>
          json(
            200,
            profile({
              id: OTHER_ID,
              nickname: '林同学',
              certifications: ['real_name', 'domain'],
              certification_details: [
                { type: 'real_name', domain: null },
                { type: 'domain', domain: 'health' },
                { type: 'domain', domain: 'livelihood' },
              ],
            }),
          ),
      });
      renderApp(`/users/${OTHER_ID}`);
      expect(await screen.findByTestId('profile-certifications')).toHaveTextContent(
        '认证：实名认证 · 领域认证：健康 · 领域认证：民生',
      );
    });

    it('certificationText: details win; the deprecated list only without them; none is 暂无', () => {
      expect(
        certificationText({
          certifications: ['real_name'],
          certification_details: [{ type: 'media', domain: null }],
        }),
      ).toBe('认证：媒体从业认证');
      expect(certificationText({ certifications: ['real_name', 'domain'] })).toBe(
        '认证：实名认证 · 领域认证',
      );
      expect(certificationText({ certifications: [], certification_details: [] })).toBe('认证：暂无');
      expect(
        certificationText({
          certifications: [],
          certification_details: [{ type: 'other_kind', domain: null }],
        }),
      ).toBe('认证：other_kind');
    });
  });

  it('helpers: tabParam keeps arb for the owner only; hasMore uses has_more, else total', () => {
    expect(tabParam('arb', true)).toBe('arb');
    expect(tabParam('arb', false)).toBe('pub');
    expect(hasMore({ has_more: true, total: 0 }, 1)).toBe(true);
    expect(hasMore({ total: 21, page_size: 20 }, 1)).toBe(true);
    expect(hasMore({ total: 20, page_size: 20 }, 1)).toBe(false);
    expect(hasMore({ total: null }, 1)).toBe(false);
  });
});

describe('FR-CL-7', () => {
  it('我的收藏 rows carry title: one request for the list, none per row', async () => {
    const m = signedIn({
      'GET /api/v1/favourites': () =>
        json(
          200,
          page([
            {
              id: '01HZ8K3M5Q7R9T1V3X5Z7B9F01',
              target_type: 'claim',
              target_id: claim(1).id,
              title: '有标题的收藏',
              created_at: '2026-12-27T08:00:00Z',
            },
          ]),
        ),
    });
    renderApp(`${OWN_PATH}?tab=favs`);
    expect(await screen.findByRole('link', { name: '有标题的收藏' })).toBeInTheDocument();
    expect(m.calls.filter((c) => c.path.startsWith('/api/v1/claims/'))).toHaveLength(0);
  });
});
