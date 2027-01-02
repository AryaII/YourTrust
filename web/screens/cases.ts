import type { Page } from '@playwright/test';
import type { components } from '../src/api/schema';
import { CLAIM_ID, claim, comment, detail, evidence, page } from '../src/test/claims';
import {
  BOUNTY_ID,
  ORDER_ID,
  bounty,
  ledgerEntry,
  submission,
  topupOrder,
  viewOf,
} from '../src/test/bounties';
import { ARB_ID, arbitration, member } from '../src/test/arbitrations';
import { ticket, ticketPage } from '../src/test/tickets';
import { USER, tokenPair } from '../src/test/users';
import type { ChromeStubInit } from './chromeStub';
import type { Routes } from './router';

/**
 * Every page and state the screenshot script draws (`npm run screens`, `make screens`). One case = one PNG,
 * `docs/screens/<file>.png`, overwritten on every run. The data reuses the Vitest fixtures (`src/test/*`), so it has
 * the contract's shape; the pages are the production build, and only the API is answered from here.
 */
export interface ScreenCase {
  /** File name without `.png`: `web-…` for the website, `ext-…` for the side panel. */
  file: string;
  app: 'web' | 'ext';
  /** Website route, with query string. The side panel always opens `sidepanel.html`. */
  path: string;
  /** A refresh token is stored, so the page restores the session of `USER` (小明). */
  signedIn?: boolean;
  routes: Routes;
  /** Side panel only: the active tab and the stored values. */
  chrome?: Partial<ChromeStubInit>;
  /** Text that is visible once the state is drawn; the screenshot waits for it. */
  ready: string | RegExp;
  /** A click after `ready` (open a drawer or a dialog), then wait for `afterReady`. */
  act?: (page: Page) => Promise<void>;
  afterReady?: string | RegExp;
}

type Wallet = components['schemas']['Wallet'];
type Settings = components['schemas']['Settings'];

/** The fixed "now" of every screenshot (Beijing 2026-12-24 10:00), so relative dates and deadlines do not move. */
export const NOW = new Date('2026-12-24T02:00:00Z');

const REFRESH = { 'POST /api/v1/auth/refresh': { body: tokenPair(2) } };
const ALL_CLAIM_ACTIONS = ['vote', 'comment', 'add_evidence', 'create_bounty'];

/** `sources_count`, `recent_participants`, `recent_evidence` (CI-C-010 (2)(3)): the row line of the home page. */
const counts = (pages: number, people: number, fresh: number) => ({
  sources_count: pages,
  recent_participants: people,
  recent_evidence: fresh,
});
const HOT = [
  claim(1, {
    title: '喝咖啡会导致骨质疏松',
    vote_count: 128,
    evidence_count: 6,
    comment_count: 14,
    ...counts(14, 37, 3),
  }),
  claim(2, {
    title: '隔夜菜致癌，一口都不能吃',
    domain: 'health',
    verdict_state: 'final',
    verdict: 'refuted',
    ...counts(6, 12, 1),
  }),
  claim(3, { title: '某市明年起全面取消限行', domain: 'livelihood', ...counts(3, 25, 2) }),
  claim(4, { title: '手机充电到 100% 会伤电池', domain: 'technology', ...counts(2, 4, 0) }),
  claim(5, { title: '多喝热水能预防感冒', domain: 'health', ...counts(1, 0, 0) }),
];

const EVIDENCES = page(
  [
    evidence(1, {
      stance: 'support',
      author: { id: '01HZ8K3M5Q7R9T1V3X5Z7B9U03', nickname: '读者老王' },
      body: '一项针对绝经后女性的队列研究发现，每天 4 杯以上咖啡与骨密度略低相关。',
      source_url: 'https://example.com/cohort-study',
      tips_total: 30,
    }),
    evidence(2, {
      stance: 'refute',
      author: { id: '01HZ8K3M5Q7R9T1V3X5Z7B9U02', nickname: '营养师小李' },
      body: '多项荟萃分析认为，钙摄入充足时，适量饮用咖啡与骨折风险无显著关联。',
      source_url: 'https://example.org/meta-analysis',
    }),
  ],
  1,
  false,
  2,
);
const COMMENTS = page(
  [
    comment(1, {
      body: '想看看原始研究的样本量。',
      user: { id: '01HZ8K3M5Q7R9T1V3X5Z7B9U04', nickname: '路人甲' },
    }),
  ],
  1,
  false,
  1,
);

const STATS = {
  credible_count: 31,
  partly_credible_count: 12,
  not_credible_count: 19,
  like_count: 40,
  dislike_count: 8,
  participant_count: 62,
};

const claimRoutes = (d: ReturnType<typeof detail>): Routes => ({
  [`GET /api/v1/claims/${CLAIM_ID}`]: { body: d },
  [`GET /api/v1/claims/${CLAIM_ID}/evidences`]: { body: EVIDENCES },
  [`GET /api/v1/claims/${CLAIM_ID}/comments`]: { body: COMMENTS },
  // No closed review panel unless a case says otherwise (FR-RV-2): the 评审记录 section is not drawn.
  [`GET /api/v1/claims/${CLAIM_ID}/reviews`]: { body: { items: [] } },
  [`GET /api/v1/claims/${CLAIM_ID}/ai-summary`]: {
    body: {
      claim_id: CLAIM_ID,
      summary:
        '支持方引用了一项队列研究，指出大量饮用与骨密度略低相关 [1]；反驳方引用荟萃分析，认为钙摄入充足时无显著关联 [2]。',
      generated_at: '2026-12-24T01:30:00Z',
      evidence_count: 2,
      model: 'fake',
      // CI-C-008 (9): each marker points to an evidence item of EVIDENCES.
      references: [
        { n: 1, evidence_id: EVIDENCES.items[0]!.id },
        { n: 2, evidence_id: EVIDENCES.items[1]!.id },
      ],
    },
  },
});

const WALLET: Wallet = {
  available: 1234,
  frozen: 241,
  updated_at: '2026-12-24T01:00:00Z',
  bounty_fees: { publish_fee: 1, compensation_percent: 20 },
};

const BOUNTY = `GET /api/v1/bounties/${BOUNTY_ID}`;
const DEADLINE = '2026-12-27T08:00:00Z';

/** The profile page (CI-O-004): `USER` (小明) on the own page, and another user for the public one. */
const OTHER_USER_ID = '01HZ8K3M5Q7R9T1V3X5Z7B9Q01';
const PROFILE_OWN: components['schemas']['PublicProfile'] = {
  id: USER.id,
  nickname: USER.nickname,
  reputation: [
    { domain: 'livelihood', score: 82 },
    { domain: 'health', score: 56 },
  ],
  claims_count: 3,
  evidences_count: 7,
  certifications: ['real_name', 'domain'],
  certification_details: [
    { type: 'real_name', domain: null },
    { type: 'domain', domain: 'livelihood' },
  ],
};

type ArbRow = components['schemas']['ArbitrationPage']['items'][number];
const arbRow = (n: number, over: Partial<ArbRow>): ArbRow => ({
  id: `01HZ8K3M5Q7R9T1V3X5Z7B9A${String(n).padStart(2, '0')}`,
  kind: 'bounty',
  bounty_id: BOUNTY_ID,
  claim_id: null,
  title: '某品牌奶粉批次是否在召回名单内',
  status: 'awaiting_statements',
  my_role: 'poster',
  pending: false,
  due_at: '2026-12-30T04:00:00Z',
  created_at: '2026-12-27T08:00:00Z',
  ...over,
});
const ARB_PARTY = [
  arbRow(1, { pending: true }),
  arbRow(2, { title: '景区滞留人数有多少？', status: 'closed', my_role: 'taker', due_at: null }),
];
const ARB_ASSIGNED = [
  arbRow(3, { title: '喝咖啡会导致骨质疏松', status: 'deciding', my_role: 'arbitrator', pending: true }),
];

/**
 * What every own profile page reads besides its tab (FR-AC-7): getMe for the dots on 仲裁 and 我的记录 (CI-C-017 (5)) and listMyArbitrations (the
 * one-row probe of the 仲裁 entry, and the lists). The user is an assigned arbitrator with something to do.
 */
const PROFILE_OWN_ROUTES: Routes = {
  [`GET /api/v1/users/${USER.id}`]: { body: PROFILE_OWN },
  'GET /api/v1/me': {
    body: {
      ...USER,
      pending_arbitrations: 2,
      pending_as_arbitrator: 1,
      pending_as_party: 1,
      unread_notifications: 0,
    },
  },
  'GET /api/v1/arbitrations': (req) => {
    const rows = req.query.get('role') === 'arbitrator' ? ARB_ASSIGNED : ARB_PARTY;
    const size = Number(req.query.get('page_size') ?? 20);
    return { body: { items: rows.slice(0, size), page: 1, page_size: size, total: rows.length } };
  },
};

/**
 * 互评 (FR-BT-8): a completed bounty seen by its poster (小明), the window open until 2026-12-29 (NOW + 5 days) and
 * nothing rated; each case overrides the three rating fields.
 */
const RATED = (
  over: Partial<components['schemas']['BountyDetail']>,
  n = 1,
  title = '路段封闭通知是否属实？',
) => {
  const d = viewOf(
    'completed',
    'poster',
    [],
    {
      taker: { id: '01HZ8K3M5Q7R9T1V3X5Z7B9K01', nickname: '周记者' },
      hold_state: 'released',
      my_rating: null,
      their_rating: null,
      rating_closes_at: '2026-12-29T02:00:00Z',
      ...over,
    },
    { deadline: DEADLINE, poster: { id: USER.id, nickname: USER.nickname } },
  );
  return { ...d, bounty: { ...d.bounty, id: bounty(n).id, claim: { ...d.bounty.claim, title } } };
};

/** 积分商城 (FR-AC-4): the four sample items of `Profile.dc.html`, two orders, and a press that succeeds. */
const shopItem = (n: number, name: string, description: string, price: number) => ({
  id: `01HZ8K3M5Q7R9T1V3X5Z7B9S0${n}`,
  name,
  description,
  price,
});
const SHOP_ITEMS = [
  shopItem(1, 'AI 分析次数 +10', '今日 AI 分析额度增加 10 次，当天有效', 50),
  shopItem(2, '提前解锁完整报告', '解锁一份仍在 30 天保护期内的悬赏报告', 80),
  shopItem(3, '悬赏置顶 24 小时', '你发布的悬赏在悬赏广场置顶 24 小时', 40),
  shopItem(4, '领域徽章边框', '主页头像加上所在领域的徽章边框', 60),
];
const shopOrder = (n: number, item: (typeof SHOP_ITEMS)[number], at: string) => ({
  id: `01HZ8K3M5Q7R9T1V3X5Z7B9R0${n}`,
  item_id: item.id,
  item_name: item.name,
  price: item.price,
  created_at: at,
});
/**
 * 认证申请 with a submit (CI-B-030): no application yet, one material uploaded with purpose certification. The
 * signed URL has an `/api/` path so the screenshot's route answers the PUT too.
 */
const CERT_UPLOAD_ROUTES: Routes = {
  'GET /api/v1/certifications': { body: { items: [], page: 1, page_size: 20, total: 0 } },
  'POST /api/v1/uploads/presign': {
    body: {
      object_key: `certification/${USER.id}/OBJ1`,
      upload_url: 'https://minio.test/api/screens-upload/OBJ1',
      method: 'PUT',
      headers: { 'Content-Type': 'application/pdf' },
      expires_in: 900,
    },
  },
  'PUT /api/screens-upload/OBJ1': { status: 200 },
};
/** 领域专业认证, 健康, an optional explanation and one PDF, then 提交申请. */
async function submitCertification(p: Page, detail?: string) {
  await p.getByText('领域专业认证').click();
  await p.getByText('健康', { exact: true }).click();
  if (detail) await p.getByRole('textbox').fill(detail);
  await p.locator('input[type="file"]').setInputFiles({
    name: 'proof.pdf',
    mimeType: 'application/pdf',
    buffer: Buffer.from('%PDF'),
  });
  await p.getByRole('button', { name: '提交申请' }).click();
}
const SHOP_ROUTES: Routes = {
  'GET /api/v1/wallet': { body: { ...WALLET, available: 520 } },
  'GET /api/v1/shop': { body: SHOP_ITEMS },
  'GET /api/v1/shop/orders': {
    body: page([
      shopOrder(2, SHOP_ITEMS[2]!, '2026-12-23T06:30:00Z'),
      shopOrder(1, SHOP_ITEMS[0]!, '2026-12-22T01:00:00Z'),
    ]),
  },
  'POST /api/v1/shop/orders': {
    status: 201,
    body: shopOrder(3, SHOP_ITEMS[0]!, '2026-12-24T02:00:00Z'),
  },
};

type BountyStep = components['schemas']['BountyTimelineItem'];
const step = (
  reason: string,
  from_status: BountyStep['from_status'],
  to_status: BountyStep['to_status'],
  created_at: string,
  actor_type: BountyStep['actor_type'] = 'user',
): BountyStep => ({ reason, from_status, to_status, actor_type, created_at });

/** 操作记录 of a bounty that was taken, submitted, passed the precheck and was rejected. */
const BOUNTY_TIMELINE: BountyStep[] = [
  step('published', null, 'open', '2026-12-22T08:00:00Z'),
  step('taken', 'open', 'in_progress', '2026-12-22T10:00:00Z'),
  step('submitted', 'in_progress', 'ai_precheck', '2026-12-23T03:00:00Z'),
  step('precheck_passed', 'ai_precheck', 'pending_acceptance', '2026-12-23T03:05:00Z', 'system'),
  step('rejected', 'pending_acceptance', 'rejected', '2026-12-23T09:00:00Z'),
];

/** 悬赏广场 for a signed-in user: domains with a score (the prototype's 我的核实信誉) and an open bounty to take. */
const REPUTATION: components['schemas']['Reputation'][] = [
  { domain: 'livelihood', score: 82 },
  { domain: 'health', score: 56 },
  { domain: 'technology', score: 40 },
  { domain: 'finance', score: 0 },
];
const HALL_OPEN = bounty(1, {
  claim: { id: CLAIM_ID, title: '某品牌奶粉批次是否在召回名单内', domain: 'health' },
  reward: 150,
  min_reputation: 60,
  deadline: DEADLINE,
});

/** A signed-in reader who voted, with one bounty on the claim (the prototype's 悬赏核实 box). */
/** Two closed review panels (FR-RV-2): round 2 reached 不实 2:1, round 1 reached nothing (C3). */
const reviewer = (n: number, nickname: string) => ({ id: `01HZ8K3M5Q7R9T1V3X5Z7B9R0${n}`, nickname });
const REVIEW_PANELS: components['schemas']['ClaimReviewPanel'][] = [
  {
    panel_id: '01HZ8K3M5Q7R9T1V3X5Z7B9P02',
    round: 2,
    result: 'refuted',
    closed_at: '2026-12-23T11:00:00Z',
    votes: [
      {
        reviewer: reviewer(1, '评审员阿青'),
        decision: 'refuted',
        reason: '荟萃分析显示钙摄入充足时咖啡与骨折风险没有显著关联 [2]；队列研究只说明相关。',
        voted_at: '2026-12-23T09:10:00Z',
      },
      {
        reviewer: reviewer(2, '评审员老周'),
        decision: 'refuted',
        reason: '“导致”需要因果证据，现有两条证据都只到相关这一步。',
        voted_at: '2026-12-23T10:20:00Z',
      },
      {
        reviewer: reviewer(4, '评审员大海'),
        decision: 'supported',
        reason: '队列研究样本量大，每天 4 杯以上的人群骨密度确实偏低。',
        voted_at: '2026-12-23T10:55:00Z',
      },
    ],
  },
  {
    panel_id: '01HZ8K3M5Q7R9T1V3X5Z7B9P01',
    round: 1,
    result: null,
    closed_at: '2026-12-22T08:00:00Z',
    votes: [
      {
        reviewer: reviewer(1, '评审员阿青'),
        decision: 'supported',
        reason: '当时只有一项队列研究，方向支持这个说法。',
        voted_at: '2026-12-21T12:00:00Z',
      },
      {
        reviewer: reviewer(2, '评审员老周'),
        decision: 'refuted',
        reason: '研究对象是绝经后女性，不能推到所有人。',
        voted_at: '2026-12-21T15:30:00Z',
      },
      {
        reviewer: reviewer(3, '评审员小林'),
        decision: 'insufficient',
        reason: '两条证据都不是一手来源，等原始论文。',
        voted_at: '2026-12-22T07:40:00Z',
      },
    ],
  },
];

const VOTED_DETAIL = detail({
  stats: STATS,
  my_votes: { like: true, dislike: false, credibility: 'partly_credible' },
  ai_summary_available: true,
  allowed_actions: ALL_CLAIM_ACTIONS,
  bounty_ids: [BOUNTY_ID],
});

/** The home page's 悬赏广场 box: the newest 3 bounties of every state. */
const HOME_BOUNTIES = {
  'GET /api/v1/bounties': {
    body: page(
      [
        bounty(1, {
          claim: { id: CLAIM_ID, title: '喝咖啡会导致骨质疏松', domain: 'health' },
          status: 'pending_acceptance',
          reward: 200,
        }),
        bounty(2, {
          claim: { id: CLAIM_ID, title: '某市明年起全面取消限行', domain: 'livelihood' },
          reward: 150,
        }),
        bounty(3, {
          claim: { id: CLAIM_ID, title: '手机充电到 100% 会伤电池', domain: 'technology' },
          status: 'in_progress',
          reward: 80,
        }),
      ],
      1,
      true,
      null,
    ),
  },
};

type ReviewTask = components['schemas']['ReviewTask'];

function reviewTask(n: number, over: Partial<ReviewTask> = {}): ReviewTask {
  return {
    id: `01HZ8K3M5Q7R9T1V3X5Z7B9V0${n}`,
    panel_id: `01HZ8K3M5Q7R9T1V3X5Z7B9P0${n}`,
    claim: claim(1, { id: CLAIM_ID, title: '喝咖啡会导致骨质疏松', evidence_count: 2 }),
    evidence_count: 2,
    due_at: '2026-12-26T02:00:00Z',
    panel_status: 'open',
    my_decision: null,
    can_request_arbitration: false,
    dissent_until: null,
    arbitration_id: null,
    ...over,
  };
}

/** The review page (`listAssignedReviews`): two open tasks, one closed; the first task's evidence is EVIDENCES. */
const REVIEW_ROUTES: Routes = {
  'GET /api/v1/reviews/assigned': (req) =>
    req.query.get('status') === 'closed'
      ? {
          body: page(
            [
              reviewTask(3, {
                panel_status: 'closed',
                due_at: null,
                my_decision: 'refuted',
                claim: claim(3, {
                  title: '隔夜菜致癌，一口都不能吃',
                  verdict_state: 'provisional',
                  verdict: 'refuted',
                }),
              }),
            ],
            1,
            false,
            1,
          ),
        }
      : {
          body: page(
            [
              reviewTask(1),
              reviewTask(2, {
                claim: claim(2, { title: '本市本周末全城停水 48 小时', domain: 'livelihood' }),
              }),
            ],
            1,
            false,
            2,
          ),
        },
  [`GET /api/v1/claims/${CLAIM_ID}/evidences`]: { body: EVIDENCES },
};

/** The account settings of the 设置 page (FR-AC-6). */
const WEB_SETTINGS: Settings = {
  full_url_lookup: true,
  auto_hint: false,
  skip_domains: ['mail.example.com', 'bank.example.com'],
  is_reviewer: false,
  is_arbitrator: false,
};

/**
 * A notification (FR-AC-5); `title`, `body` and `link` as the server writes them (CI-C-016 (4)); the payload is
 * never read.
 */
const notice = (
  n: number,
  type: string,
  readAt: string | null,
  at: string,
  over: { title?: string; body?: string; link?: { kind: string; id: string } } = {},
) => ({
  id: `01HZ8K3M5Q7R9T1V3X5Z7B9N${String(n).padStart(2, '0')}`,
  type,
  payload: {},
  read_at: readAt,
  created_at: at,
  ...over,
});

/** 我的工单 (FR-MD-3, FR-MD-5): one open report, one decision that can be appealed, one closed inquiry. */
const TICKETS = ticketPage([
  ticket(3, {
    stage: 'ai_screening',
    status: 'processing',
    summary: '举报：证据「这张截图是伪造的」',
    created_at: '2026-12-23T12:00:00Z',
    due_at: '2026-12-25T12:00:00Z',
  }),
  ticket(2, {
    stage: 'resolved',
    status: 'done',
    summary: '你的观点被举报：泄露隐私',
    result: '已折叠该观点，核实信誉 −10。',
    can_appeal: true,
  }),
  ticket(1, {
    kind: 'inquiry',
    stage: 'closed',
    status: 'done',
    summary: '咨询：折叠规则',
    result: '已回复：折叠的内容仍可由作者本人看到。',
  }),
]);

const web: ScreenCase[] = [
  {
    file: 'web-home',
    app: 'web',
    path: '/',
    routes: { 'GET /api/v1/claims/hot': { body: page(HOT, 1, false, HOT.length) }, ...HOME_BOUNTIES },
    ready: '某市明年起全面取消限行',
  },
  {
    file: 'web-home-latest',
    app: 'web',
    path: '/?sort=new',
    routes: { 'GET /api/v1/claims': { body: page([...HOT].reverse(), 1, true, null) }, ...HOME_BOUNTIES },
    ready: '最新说法（按发起时间排序）',
  },
  {
    file: 'web-home-empty',
    app: 'web',
    path: '/',
    routes: { 'GET /api/v1/claims/hot': { body: page([]) }, 'GET /api/v1/bounties': { body: page([]) } },
    ready: '暂时没有热点',
  },
  {
    file: 'web-home-filter',
    app: 'web',
    path: '/?filter=final',
    routes: {
      'GET /api/v1/claims/hot': (r) => ({
        body:
          r.query.get('verdict_filter') === 'final'
            ? page([HOT[1]!], 1, false, 1)
            : page(HOT, 1, false, HOT.length),
      }),
      ...HOME_BOUNTIES,
    },
    ready: '隔夜菜致癌，一口都不能吃',
  },
  {
    file: 'web-home-filter-empty',
    app: 'web',
    path: '/?filter=provisional',
    routes: {
      'GET /api/v1/claims/hot': (r) => ({
        body: r.query.get('verdict_filter') ? page([], 1, false, 0) : page(HOT, 1, false, HOT.length),
      }),
      ...HOME_BOUNTIES,
    },
    ready: '当前筛选下没有说法，换一个状态试试。',
  },
  {
    file: 'web-search',
    app: 'web',
    path: '/?q=%E5%92%96%E5%95%A1',
    routes: { 'GET /api/v1/claims': { body: page(HOT.slice(0, 2), 1, false, 2) }, ...HOME_BOUNTIES },
    ready: '隔夜菜致癌，一口都不能吃',
  },
  {
    file: 'web-search-none',
    app: 'web',
    path: '/?q=%E5%81%9C%E6%B0%B4',
    routes: { 'GET /api/v1/claims': { body: page([], 1, false, 0) }, ...HOME_BOUNTIES },
    ready: '没找到？发起一次核实',
  },
  {
    file: 'web-search-url-related',
    app: 'web',
    path: `/?url=${encodeURIComponent('https://news.example.com/city/water-notice')}`,
    routes: {
      'POST /api/v1/claims/lookup': {
        body: {
          result_type: 'related',
          exact: [],
          candidates: [
            { claim: HOT[2]!, similarity: 0.72, rank: 1, basis: 'title' },
            { claim: HOT[0]!, similarity: 0.41, rank: 2, basis: 'snippet' },
          ],
          can_create: true,
          url_hash: null,
        },
      },
      ...HOME_BOUNTIES,
    },
    ready: '以下是可能相关的',
  },
  {
    file: 'web-claim-guest',
    app: 'web',
    path: `/claims/${CLAIM_ID}`,
    routes: claimRoutes(detail()),
    ready: '营养师小李',
  },
  {
    // FR-RV-2: a guest reads a provisional claim with two closed panels, newest round first.
    file: 'web-claim-reviews',
    app: 'web',
    path: `/claims/${CLAIM_ID}`,
    routes: {
      ...claimRoutes(
        detail({
          claim: claim(1, {
            id: CLAIM_ID,
            title: '喝咖啡会导致骨质疏松',
            evidence_count: 2,
            comment_count: 1,
            verdict_state: 'provisional',
            verdict: 'refuted',
          }),
        }),
      ),
      [`GET /api/v1/claims/${CLAIM_ID}/reviews`]: { body: { items: REVIEW_PANELS } },
    },
    ready: '第 2 轮评审 · 结果：不实',
    afterReady: '营养师小李',
  },
  {
    // FR-RV-1 (Review.dc.html): the reviewer's open task, two tasks waiting, nothing chosen yet.
    file: 'web-reviews',
    app: 'web',
    path: '/reviews',
    signedIn: true,
    routes: REVIEW_ROUTES,
    ready: '评审标准：',
    afterReady: '营养师小李',
  },
  {
    // The same task with a choice and a reason typed, before 提交评审.
    file: 'web-reviews-filled',
    app: 'web',
    path: '/reviews',
    signedIn: true,
    routes: REVIEW_ROUTES,
    ready: '营养师小李',
    act: async (p) => {
      await p.getByTestId('review-decisions').getByRole('button', { name: '不实' }).click();
      await p
        .getByRole('textbox', { name: '评审理由' })
        .fill('营养师小李的荟萃分析显示钙摄入充足时没有关联，读者老王的研究只说明相关。');
    },
    afterReady: '你：已选择，未提交',
  },
  {
    // FR-RV-2: 最近结束, my decision and the link to the signed reasons.
    file: 'web-reviews-closed',
    app: 'web',
    path: '/reviews?tab=closed',
    signedIn: true,
    routes: REVIEW_ROUTES,
    ready: '全部理由已公开',
  },
  {
    // FR-RV-8: the claim page of the lone reviewer of a 2:1 panel, 申请异议仲裁 above 评审记录.
    file: 'web-claim-dissent',
    app: 'web',
    path: `/claims/${CLAIM_ID}`,
    signedIn: true,
    routes: {
      ...claimRoutes(
        detail({
          claim: claim(1, {
            id: CLAIM_ID,
            title: '喝咖啡会导致骨质疏松',
            evidence_count: 2,
            comment_count: 1,
            verdict_state: 'provisional',
            verdict: 'refuted',
          }),
          allowed_actions: ['vote', 'comment', 'add_evidence', 'request_review_arbitration'],
        }),
      ),
      [`GET /api/v1/claims/${CLAIM_ID}/reviews`]: { body: { items: REVIEW_PANELS } },
    },
    ready: '申请异议仲裁',
    afterReady: '第 2 轮评审 · 结果：不实',
  },
  {
    // FR-RV-8: 最近结束 with a 2:1 panel I can still dispute, and one whose dissent case is open.
    file: 'web-reviews-dissent',
    app: 'web',
    path: '/reviews?tab=closed',
    signedIn: true,
    routes: {
      'GET /api/v1/reviews/assigned': {
        body: page(
          [
            reviewTask(3, {
              panel_status: 'closed',
              due_at: null,
              my_decision: 'refuted',
              can_request_arbitration: true,
              dissent_until: '2026-12-28T02:00:00Z',
              claim: claim(3, {
                title: '隔夜菜致癌，一口都不能吃',
                verdict_state: 'provisional',
                verdict: 'supported',
              }),
            }),
            reviewTask(4, {
              panel_status: 'closed',
              due_at: null,
              my_decision: 'supported',
              arbitration_id: ARB_ID,
              claim: claim(4, { title: '本市本周末全城停水 48 小时', domain: 'livelihood' }),
            }),
          ],
          1,
          false,
          2,
        ),
      },
    },
    ready: '申请异议仲裁',
    afterReady: '查看异议仲裁',
  },
  {
    file: 'web-reviews-empty',
    app: 'web',
    path: '/reviews',
    signedIn: true,
    routes: { 'GET /api/v1/reviews/assigned': { body: page([], 1, false, 0) } },
    ready: '现在没有待你投票的评审。',
  },
  {
    file: 'web-claim-not-voted',
    app: 'web',
    path: `/claims/${CLAIM_ID}`,
    signedIn: true,
    routes: claimRoutes(
      detail({
        my_votes: { like: false, dislike: false, credibility: null },
        allowed_actions: ALL_CLAIM_ACTIONS,
      }),
    ),
    ready: '营养师小李',
  },
  {
    file: 'web-claim-voted',
    app: 'web',
    path: `/claims/${CLAIM_ID}`,
    signedIn: true,
    routes: {
      ...claimRoutes(VOTED_DETAIL),
      [BOUNTY]: { body: viewOf('open', 'other', ['take'], {}, { deadline: DEADLINE }) },
    },
    ready: '营养师小李',
    afterReady: '悬赏核实 · 100 积分',
  },
  {
    file: 'web-claim-tip',
    app: 'web',
    path: `/claims/${CLAIM_ID}`,
    signedIn: true,
    routes: {
      ...claimRoutes(VOTED_DETAIL),
      [BOUNTY]: { body: viewOf('open', 'other', ['take'], {}, { deadline: DEADLINE }) },
      'GET /api/v1/wallet': { body: WALLET },
    },
    ready: '营养师小李',
    // Open the tip row of the first evidence item (读者老王's), as the prototype's open row.
    act: (p) =>
      p
        .getByRole('button', { name: /^打\s?赏$/ })
        .first()
        .click(),
    afterReady: '可用积分 1234。',
  },
  // CI-A-016 (4): a refused tip (the author is an AI account or banned): the server's message, the row stays open.
  {
    file: 'web-claim-tip-refused',
    app: 'web',
    path: `/claims/${CLAIM_ID}`,
    signedIn: true,
    routes: {
      ...claimRoutes(VOTED_DETAIL),
      [BOUNTY]: { body: viewOf('open', 'other', ['take'], {}, { deadline: DEADLINE }) },
      'GET /api/v1/wallet': { body: WALLET },
      'POST /api/v1/evidences/{evidence_id}/tips': {
        status: 403,
        body: {
          code: 'FORBIDDEN',
          message: '该证据的作者不能接受打赏',
          details: { reason: 'author_not_tippable' },
          request_id: 'req-screens',
        },
      },
    },
    ready: '营养师小李',
    act: async (p) => {
      await p
        .getByRole('button', { name: /^打\s?赏$/ })
        .first()
        .click();
      await p.getByText('可用积分 1234。', { exact: false }).waitFor();
      await p.getByRole('button', { name: /^确认打赏/ }).click();
    },
    afterReady: '该证据的作者不能接受打赏',
  },
  {
    // A click on the summary's [2]: the page scrolls to 营养师小李's evidence and marks it for 2 seconds.
    file: 'web-claim-reference',
    app: 'web',
    path: `/claims/${CLAIM_ID}`,
    signedIn: true,
    routes: {
      ...claimRoutes(VOTED_DETAIL),
      [BOUNTY]: { body: viewOf('open', 'other', ['take'], {}, { deadline: DEADLINE }) },
    },
    ready: '营养师小李',
    act: (p) => p.getByRole('link', { name: '查看证据 [2]', exact: true }).click(),
    afterReady: '营养师小李',
  },
  {
    file: 'web-claim-opinions',
    app: 'web',
    path: `/claims/${CLAIM_ID}`,
    signedIn: true,
    routes: {
      ...claimRoutes(VOTED_DETAIL),
      [BOUNTY]: { body: viewOf('open', 'other', ['take'], {}, { deadline: DEADLINE }) },
    },
    ready: '营养师小李',
    act: (p) => p.getByRole('tab', { name: /^观点/ }).click(),
    afterReady: '想看看原始研究的样本量。',
  },
  {
    file: 'web-claim-new',
    app: 'web',
    path: '/claims/new',
    signedIn: true,
    routes: {
      'GET /api/v1/claims': { body: page([]) },
      'POST /api/v1/claims/lookup': { body: noneLookup() },
    },
    ready: '发起之后',
  },
  {
    // E30: the title is typed, the keyword search finds two claims, the button reads 仍然发起.
    file: 'web-claim-new-similar',
    app: 'web',
    path: '/claims/new',
    signedIn: true,
    routes: {
      'GET /api/v1/claims': {
        body: page([
          claim(1, {
            title: '本市本周末全城停水 48 小时',
            domain: 'livelihood',
            verdict_state: 'provisional',
            verdict: 'refuted',
          }),
          claim(2, { title: '东区两个片区周六停水 8 小时', domain: 'livelihood' }),
        ]),
      },
      'POST /api/v1/claims/lookup': { body: noneLookup() },
    },
    ready: '发起之后',
    act: async (p) => {
      await p.getByRole('textbox', { name: '说法标题' }).fill('本市本周末停水 48 小时');
      await p.getByRole('group', { name: '领域' }).getByRole('button', { name: '民生' }).click();
    },
    afterReady: '已有相似说法，先看看',
  },
  {
    file: 'web-bounties',
    app: 'web',
    path: '/bounties?status=all',
    routes: {
      'GET /api/v1/bounties': {
        body: page(
          [
            bounty(1, {
              claim: { id: CLAIM_ID, title: '喝咖啡会导致骨质疏松', domain: 'health' },
              deadline: DEADLINE,
            }),
            bounty(2, { mode: 'ai', min_reputation: 0, deadline: DEADLINE }),
            bounty(3, { status: 'in_progress', deadline: DEADLINE }),
            bounty(4, { mode: 'ai', status: 'pending_acceptance', deadline: DEADLINE }),
            bounty(5, { status: 'completed', deadline: '2026-12-22T08:00:00Z' }),
          ],
          1,
          false,
          5,
        ),
      },
    },
    ready: '喝咖啡会导致骨质疏松',
  },
  {
    file: 'web-bounties-signed-in',
    app: 'web',
    path: '/bounties',
    signedIn: true,
    routes: {
      'POST /api/v1/auth/refresh': { body: tokenPair(2, { ...USER, reputation: REPUTATION }) },
      'GET /api/v1/bounties': { body: page([HALL_OPEN, bounty(2, { deadline: DEADLINE })]) },
    },
    ready: '民生 82 · 健康 56 · 科技 40',
  },
  {
    file: 'web-bounties-taken',
    app: 'web',
    path: '/bounties?status=all',
    signedIn: true,
    routes: {
      'POST /api/v1/auth/refresh': { body: tokenPair(2, { ...USER, reputation: REPUTATION }) },
      'GET /api/v1/bounties': { body: page([HALL_OPEN, bounty(2, { deadline: DEADLINE })]) },
      [`POST /api/v1/bounties/${HALL_OPEN.id}/take`]: {
        body: { bounty_id: HALL_OPEN.id, status: 'in_progress', version: 2 },
      },
    },
    ready: '民生 82 · 健康 56 · 科技 40',
    act: async (p) => {
      await p
        .getByRole('button', { name: /^接\s?单$/ })
        .first()
        .click();
      await p
        .getByRole('tooltip')
        .getByRole('button', { name: /^确\s?定$/ })
        .click();
    },
    afterReady: '已接单，请在截止前提交证据',
  },
  {
    file: 'web-bounties-filter-empty',
    app: 'web',
    path: '/bounties?status=arbitrating&domain=finance',
    routes: { 'GET /api/v1/bounties': { body: page([]) } },
    ready: '没有符合条件的悬赏。换一个状态、领域或核实方式试试。',
  },
  {
    // CI-C-011 (1)(2): 真人核实 pressed, 排序：赏金从高到低 (the mock returns the rows highest reward first).
    file: 'web-bounties-mode-sort',
    app: 'web',
    path: '/bounties?mode=human&sort=reward_desc',
    routes: {
      'GET /api/v1/bounties': {
        body: page([
          bounty(2, { reward: 300, deadline: DEADLINE }),
          HALL_OPEN,
          bounty(3, { reward: 60, min_reputation: 0, deadline: DEADLINE }),
        ]),
      },
    },
    // A row title: the sort button is drawn before the list arrives.
    ready: '某品牌奶粉批次是否在召回名单内',
  },
  {
    // CI-C-011: nothing under a 核实方式.
    file: 'web-bounties-mode-empty',
    app: 'web',
    path: '/bounties?mode=ai&sort=deadline_asc',
    routes: { 'GET /api/v1/bounties': { body: page([]) } },
    ready: '没有符合条件的悬赏。换一个状态、领域或核实方式试试。',
  },
  {
    file: 'web-bounty-new',
    app: 'web',
    path: `/bounties/new?claim_id=${CLAIM_ID}`,
    signedIn: true,
    routes: {
      'GET /api/v1/wallet': { body: WALLET },
      [`GET /api/v1/claims/${CLAIM_ID}`]: { body: detail({ allowed_actions: ALL_CLAIM_ACTIONS }) },
      'GET /api/v1/claims': { body: page(HOT.slice(0, 3)) },
    },
    ready: '发布之后',
  },
  ...(['filled', 'refused'] as const).map(
    (state): ScreenCase => ({
      file: `web-bounty-new-${state}`,
      app: 'web',
      path: `/bounties/new?claim_id=${CLAIM_ID}`,
      signedIn: true,
      routes: {
        'GET /api/v1/wallet': { body: WALLET },
        [`GET /api/v1/claims/${CLAIM_ID}`]: { body: detail({ allowed_actions: ALL_CLAIM_ACTIONS }) },
      },
      ready: '发布之后',
      act: async (p) => {
        const form = p.getByTestId('publish-form');
        if (state === 'filled') {
          await form
            .getByRole('textbox', { name: '验收标准' })
            .fill('需要原始研究的链接，写明样本量和研究对象；只引用二手报道的不算。');
          await form.getByLabel('悬赏积分').fill('200');
          await form.getByRole('checkbox', { name: /不涉及人肉搜索/ }).check();
          return;
        }
        // Pressed with nothing filled in: each field says what is missing, and nothing is sent.
        await form.getByRole('button', { name: /并发布/ }).click();
      },
      afterReady:
        state === 'filled'
          ? '冻结 240 积分并发布（另收 1 积分发布费）'
          : '请先勾选：不涉及人肉搜索或他人隐私',
    }),
  ),
  {
    file: 'web-bounty-visitor-open',
    app: 'web',
    path: `/bounties/${BOUNTY_ID}`,
    signedIn: true,
    routes: { [BOUNTY]: { body: viewOf('open', 'other', ['take'], {}, { deadline: DEADLINE }) } },
    ready: '验收标准',
  },
  // 接单条件 before taking (CI-D-007 (4)): 小明 has 健康 56, the threshold is 60, so 不满足.
  {
    file: 'web-bounty-visitor-condition',
    app: 'web',
    path: `/bounties/${BOUNTY_ID}`,
    signedIn: true,
    routes: {
      'POST /api/v1/auth/refresh': {
        body: tokenPair(2, { ...USER, reputation: [{ domain: 'health', score: 56 }] }),
      },
      [BOUNTY]: {
        body: viewOf('open', 'other', ['take'], {}, { deadline: DEADLINE, min_reputation: 60 }),
      },
    },
    ready: '接单条件：健康领域信誉 56，门槛 60，不满足',
  },
  // FR-BT-11: a UTrust AI submission with its 「AI 核实过程」; the dropped URLs are plain text (CI-D-015 (6)).
  {
    file: 'web-bounty-poster-ai-process',
    app: 'web',
    path: `/bounties/${BOUNTY_ID}`,
    signedIn: true,
    routes: {
      [BOUNTY]: {
        body: viewOf(
          'pending_acceptance',
          'poster',
          ['accept'],
          {
            taker: { id: '01HZ8K3M5Q7R9T1V3X5Z7B9A11', nickname: 'UTrust AI' },
            due_at: '2026-12-25T02:00:00Z',
            submission_count: 1,
            submissions: [
              submission(1, {
                precheck_status: 'skipped',
                ai_process: {
                  steps: 9,
                  searches: 3,
                  sources_read: 6,
                  sources_used: 2,
                  sources_dropped: [
                    { url: 'https://example.com/old-news', reason: 'irrelevant' },
                    { url: 'https://example.com/forum/123', reason: 'not_grounded' },
                    { url: 'https://example.com/gone', reason: 'unreachable' },
                    { url: 'https://example.com/copy', reason: 'duplicate' },
                  ],
                  stopped_by: 'finished',
                  duration_ms: 125_400,
                },
              }),
            ],
          },
          { mode: 'ai', deadline: DEADLINE },
        ),
      },
    },
    ready: 'AI 核实过程',
  },
  {
    file: 'web-bounty-poster-open',
    app: 'web',
    path: `/bounties/${BOUNTY_ID}`,
    signedIn: true,
    routes: { [BOUNTY]: { body: viewOf('open', 'poster', ['cancel'], {}, { deadline: DEADLINE }) } },
    ready: '验收标准',
  },
  {
    file: 'web-bounty-taker-in-progress',
    app: 'web',
    path: `/bounties/${BOUNTY_ID}`,
    signedIn: true,
    routes: {
      [BOUNTY]: {
        body: viewOf(
          'in_progress',
          'taker',
          ['submit'],
          { due_at: '2026-12-25T02:00:00Z' },
          { deadline: DEADLINE },
        ),
      },
    },
    ready: '验收标准',
  },
  {
    file: 'web-bounty-poster-pending-acceptance',
    app: 'web',
    path: `/bounties/${BOUNTY_ID}`,
    signedIn: true,
    routes: {
      [BOUNTY]: {
        body: viewOf(
          'pending_acceptance',
          'poster',
          ['accept', 'reject'],
          { submissions: [submission(1, { precheck_status: 'pass' })], submission_count: 1 },
          { deadline: DEADLINE },
        ),
      },
    },
    ready: '验收标准',
  },
  // Detail.dc.html / DetailTaker.dc.html: waiting for the other side, a rejection, an ended bounty with 操作记录.
  {
    file: 'web-bounty-poster-ai-precheck',
    app: 'web',
    path: `/bounties/${BOUNTY_ID}`,
    signedIn: true,
    routes: {
      [BOUNTY]: {
        body: viewOf(
          'ai_precheck',
          'poster',
          [],
          { submissions: [submission(1)], submission_count: 1, timeline: BOUNTY_TIMELINE.slice(0, 3) },
          { deadline: DEADLINE },
        ),
      },
    },
    ready: '现在轮到系统，你暂时没有可执行的动作',
  },
  {
    file: 'web-bounty-taker-rejected',
    app: 'web',
    path: `/bounties/${BOUNTY_ID}`,
    signedIn: true,
    routes: {
      [BOUNTY]: {
        body: viewOf(
          'rejected',
          'taker',
          ['accept_result', 'request_arbitration'],
          {
            submissions: [submission(1, { precheck_status: 'pass' })],
            submission_count: 1,
            reject_reason: '证据没有写明样本量，不满足验收标准。',
            due_at: '2026-12-26T02:00:00Z',
            timeline: BOUNTY_TIMELINE,
          },
          { deadline: DEADLINE },
        ),
      },
    },
    ready: '发起人不通过的原因',
  },
  {
    file: 'web-bounty-poster-refunded',
    app: 'web',
    path: `/bounties/${BOUNTY_ID}`,
    signedIn: true,
    routes: {
      [BOUNTY]: {
        body: viewOf(
          'refunded',
          'poster',
          [],
          {
            submissions: [submission(1, { precheck_status: 'pass' })],
            submission_count: 1,
            reject_reason: '证据没有写明样本量，不满足验收标准。',
            hold_state: 'released',
            timeline: [
              ...BOUNTY_TIMELINE,
              step('result_accepted', 'rejected', 'refunded', '2026-12-24T01:00:00Z'),
            ],
          },
          { deadline: DEADLINE },
        ),
      },
    },
    ready: '接单人接受了验收结果，赏金已退还。',
  },
  // 互评 (FR-BT-8) on the bounty page: may rate, both rated, window closed.
  {
    file: 'web-bounty-rating-open',
    app: 'web',
    path: `/bounties/${BOUNTY_ID}`,
    signedIn: true,
    routes: { [BOUNTY]: { body: RATED({}) } },
    ready: '验收后评价回访',
    act: async (p) => {
      await p.getByRole('button', { name: '4 星' }).click();
      await p.getByRole('textbox', { name: '补充评价' }).fill('证据充分，来源可靠。');
    },
    afterReady: '证据充分，来源可靠。',
  },
  {
    file: 'web-bounty-rating-both',
    app: 'web',
    path: `/bounties/${BOUNTY_ID}`,
    signedIn: true,
    routes: {
      [BOUNTY]: {
        body: RATED({
          my_rating: { stars: 4, comment: '证据充分，来源可靠。', created_at: '2026-12-23T02:00:00Z' },
          their_rating: { stars: 5, comment: '验收标准写得清楚。', created_at: '2026-12-23T06:00:00Z' },
        }),
      },
    },
    ready: '对方的评价：5 星：验收标准写得清楚。',
  },
  {
    file: 'web-bounty-rating-closed',
    app: 'web',
    path: `/bounties/${BOUNTY_ID}`,
    signedIn: true,
    routes: { [BOUNTY]: { body: RATED({ rating_closes_at: '2026-12-23T02:00:00Z' }) } },
    ready: '你没有评价。',
  },
  // FR-BT-9 (CI-A-031): a reader who is not a party, before and after the public date of the result.
  {
    file: 'web-bounty-visitor-completed-private',
    app: 'web',
    path: `/bounties/${BOUNTY_ID}`,
    signedIn: true,
    routes: { [BOUNTY]: { body: viewOf('completed', 'other', [], { submission_count: 2 }) } },
    ready: '提交记录和验收结果只有发起人和接单人能看到。',
  },
  {
    file: 'web-bounty-visitor-public-result',
    app: 'web',
    path: `/bounties/${BOUNTY_ID}`,
    signedIn: true,
    routes: {
      [BOUNTY]: {
        body: viewOf('completed', 'other', [], {
          submission_count: 2,
          submissions: [
            submission(2, {
              precheck_status: 'pass',
              note: '两条来源都核对过原文。',
              evidence: [
                {
                  stance: 'refute',
                  body: '原始论文的样本只有 20 人，并未得出“每天喝咖啡能长寿”的结论。',
                  source_url: 'https://example.com/paper',
                },
                {
                  stance: 'refute',
                  body: '世界卫生组织的说明里没有这条建议。',
                  source_url: 'https://example.com/who',
                },
              ],
            }),
          ],
        }),
      },
    },
    ready: '公开的核实结果',
  },
  {
    file: 'web-wallet',
    app: 'web',
    path: '/wallet',
    signedIn: true,
    routes: {
      'GET /api/v1/wallet': { body: WALLET },
      'GET /api/v1/wallet/ledger': {
        body: page(
          [
            ledgerEntry(1, { description: '充值', amount: 1000 }),
            ledgerEntry(2, {
              biz_type: 'bounty_publish',
              description: '发布悬赏：扣发布费',
              direction: 'debit',
              amount: 1,
            }),
            ledgerEntry(3, {
              biz_type: 'bounty_publish',
              description: '发布悬赏：冻结赏金',
              direction: 'debit',
              amount: 200,
            }),
          ],
          1,
          false,
          3,
        ),
      },
    },
    ready: '发布悬赏：冻结赏金',
  },
  {
    file: 'web-topup',
    app: 'web',
    path: '/wallet/topup',
    signedIn: true,
    routes: { 'GET /api/v1/wallet': { body: WALLET } },
    ready: '支付后余额',
  },
  // TopUp.dc.html: another amount typed in (订单摘要 follows it), and the page while an order waits for payment.
  {
    file: 'web-topup-other',
    app: 'web',
    path: '/wallet/topup',
    signedIn: true,
    routes: { 'GET /api/v1/wallet': { body: WALLET } },
    ready: '支付后余额',
    act: async (p) => {
      await p.getByText('其他金额').click();
      await p.getByLabel('充值金额（元）').fill('2000');
    },
    afterReady: '充值 ¥2000，获得 20000 积分',
  },
  {
    file: 'web-topup-pending',
    app: 'web',
    path: `/wallet/topup?order=${ORDER_ID}`,
    signedIn: true,
    routes: {
      [`GET /api/v1/topup/${ORDER_ID}`]: { body: topupOrder({ expires_at: '2026-12-24T02:30:00Z' }) },
    },
    ready: '等待支付结果',
  },
  { file: 'web-login', app: 'web', path: '/login', routes: {}, ready: '邮箱或手机号' },
  {
    file: 'web-register',
    app: 'web',
    path: '/register',
    routes: {},
    ready: '积分不可提现，信誉分不能购买。',
  },
  // Profile.dc.html (CI-O-004): the own page on its three built tabs with lists, and another user's public page.
  {
    file: 'web-profile-created',
    app: 'web',
    path: `/users/${USER.id}?tab=created`,
    signedIn: true,
    routes: {
      ...PROFILE_OWN_ROUTES,
      // 验收后评价回访 (FR-BT-8) reads the completed ones: one to rate, one rated and waiting for the other side.
      'GET /api/v1/bounties': (req) => ({
        body:
          req.query.get('status') === 'completed'
            ? page([
                bounty(3, { status: 'completed', reward: 100, deadline: DEADLINE }),
                bounty(4, { status: 'completed', reward: 60, deadline: DEADLINE }),
              ])
            : page([
                bounty(1, { status: 'pending_acceptance', reward: 200, deadline: DEADLINE }),
                bounty(2, { status: 'in_progress', reward: 60, deadline: DEADLINE }),
                bounty(3, { status: 'completed', reward: 100, deadline: DEADLINE }),
              ]),
      }),
      [`GET /api/v1/bounties/${bounty(3).id}`]: { body: RATED({}, 3) },
      [`GET /api/v1/bounties/${bounty(4).id}`]: {
        body: RATED(
          { my_rating: { stars: 5, created_at: '2026-12-23T02:00:00Z' } },
          4,
          '小区电梯更换文件是否真实？',
        ),
      },
      // 我发起的说法 (FR-AC-7, listMyClaims): one under review, one final, one folded.
      'GET /api/v1/me/claims': {
        body: page([
          claim(1, { title: '小区电梯更换', evidence_count: 1, comment_count: 0 }),
          claim(2, { title: '某路段将封闭一周', verdict_state: 'final', verdict: 'refuted' }),
          claim(3, { title: '某超市将全部关门', status: 'folded' }),
        ]),
      },
    },
    ready: '我发起的悬赏',
    afterReady: '证据 1 条',
  },
  // The 仲裁 entry (FR-AC-7) opens 我担任仲裁员的案件.
  {
    file: 'web-profile-arbitrator',
    app: 'web',
    path: `/users/${USER.id}?tab=arb`,
    signedIn: true,
    routes: PROFILE_OWN_ROUTES,
    ready: '我担任仲裁员的案件',
    afterReady: '待你处理',
  },
  {
    file: 'web-profile-records',
    app: 'web',
    path: `/users/${USER.id}?tab=records`,
    signedIn: true,
    routes: {
      ...PROFILE_OWN_ROUTES,
      'GET /api/v1/bounties': {
        body: page([
          bounty(4, { status: 'completed', reward: 80, poster: { id: OTHER_USER_ID, nickname: '林同学' } }),
          bounty(5, { status: 'in_progress', reward: 90, poster: { id: OTHER_USER_ID, nickname: '林同学' } }),
        ]),
      },
    },
    ready: '我的悬赏接单',
    afterReady: '待你处理',
  },
  // 我的收藏 (FR-CL-7): two saved claims (one row without a title) and one saved bounty.
  {
    file: 'web-profile-favourites',
    app: 'web',
    path: `/users/${USER.id}?tab=favs`,
    signedIn: true,
    routes: {
      ...PROFILE_OWN_ROUTES,
      'GET /api/v1/favourites': {
        body: page([
          {
            id: '01HZ8K3M5Q7R9T1V3X5Z7B9F01',
            target_type: 'claim',
            target_id: CLAIM_ID,
            title: '喝咖啡会导致骨质疏松',
            created_at: '2026-12-27T08:00:00Z',
          },
          {
            id: '01HZ8K3M5Q7R9T1V3X5Z7B9F02',
            target_type: 'bounty',
            target_id: BOUNTY_ID,
            title: '某品牌奶粉批次是否在召回名单内',
            created_at: '2026-12-26T08:00:00Z',
          },
          {
            id: '01HZ8K3M5Q7R9T1V3X5Z7B9F03',
            target_type: 'claim',
            target_id: '01HZ8K3M5Q7R9T1V3X5Z7B9C09',
            title: '手机充电到 100% 会伤电池',
            created_at: '2026-12-25T08:00:00Z',
          },
        ]),
      },
    },
    ready: '收藏的悬赏',
    afterReady: '取消收藏',
  },
  {
    file: 'web-profile-favourites-empty',
    app: 'web',
    path: '/favourites',
    signedIn: true,
    routes: { 'GET /api/v1/favourites': { body: page([]) } },
    ready: '还没有收藏的悬赏',
  },
  // The claim page of a reader who saved it (FR-CL-7): 已收藏 filled, right of the verdict.
  {
    file: 'web-claim-favourite',
    app: 'web',
    path: `/claims/${CLAIM_ID}`,
    signedIn: true,
    routes: claimRoutes(detail({ my_favourite_id: '01HZ8K3M5Q7R9T1V3X5Z7B9F01' })),
    ready: '已收藏',
  },
  {
    file: 'web-profile-account',
    app: 'web',
    path: `/users/${USER.id}?tab=mine`,
    signedIn: true,
    routes: {
      ...PROFILE_OWN_ROUTES,
      'GET /api/v1/wallet': { body: WALLET },
    },
    ready: '去充值',
  },
  {
    file: 'web-profile-public',
    app: 'web',
    path: `/users/${OTHER_USER_ID}`,
    routes: {
      [`GET /api/v1/users/${OTHER_USER_ID}`]: {
        body: {
          id: OTHER_USER_ID,
          nickname: '林同学',
          reputation: [
            { domain: 'livelihood', score: 82 },
            { domain: 'health', score: 56 },
            { domain: 'technology', score: 40 },
          ],
          claims_count: 12,
          evidences_count: 31,
          service_rating: { count: 12, average: 4.6 },
          certifications: ['实名已认证'],
        },
      },
    },
    ready: '分领域核实信誉',
  },
  // Login.dc.html: the error under the 登录 button, and the field errors of 注册 before anything is sent (E39).
  {
    file: 'web-login-error',
    app: 'web',
    path: '/login',
    routes: {
      'POST /api/v1/auth/login': {
        status: 401,
        body: { code: 'INVALID_CREDENTIALS', message: '账号或密码错误', request_id: 'req-screens' },
      },
    },
    ready: '先看证据，再下判断',
    act: async (p) => {
      await p.getByLabel('邮箱或手机号').fill('a@example.com');
      await p.getByLabel('密码', { exact: true }).fill('wrong-pass1'); // gitleaks:allow
      await p
        .getByRole('button', { name: /^登\s*录$/ })
        .last()
        .click();
    },
    afterReady: '账号或密码错误',
  },
  {
    file: 'web-register-errors',
    app: 'web',
    path: '/register',
    routes: {},
    ready: '先看证据，再下判断',
    act: (p) =>
      p
        .getByRole('button', { name: /^注\s*册$/ })
        .last()
        .click(),
    afterReady: '请输入昵称',
  },
  // The arbitration page (Arbitration.dc.html): the taker writing a statement, the poster in mediation round 2, an
  // arbitrator before voting, and a closed case with each member's signed vote.
  ...(
    [
      ['statement', arbitration({ allowed_actions: ['statement'] }), '提交陈述'],
      [
        'mediation',
        arbitration({
          status: 'mediating',
          round: 2,
          my_role: 'poster',
          due_at: '2026-12-25T14:00:00Z',
          rounds: [
            {
              n: 1,
              ratio: 70,
              my_response: 'reject',
              other_response: 'reject',
              deadline: '2026-12-23T14:00:00Z',
            },
            {
              n: 2,
              ratio: 60,
              my_response: null,
              other_response: 'reject',
              deadline: '2026-12-25T14:00:00Z',
            },
          ],
          applicant_statement: '我提交了供水公司公告截图，写明了东区两个片区和停水时间。',
          respondent_statement: '公告没有写明具体到小时的时间段，不满足验收标准。',
          allowed_actions: ['mediation_accept', 'mediation_reject'],
        }),
        '接受调解',
      ],
      [
        'vote',
        arbitration({
          status: 'deciding',
          round: 3,
          my_role: 'arbitrator',
          applicant_statement: '我提交了供水公司公告截图，写明了东区两个片区和停水时间。',
          respondent_statement: '公告没有写明具体到小时的时间段，不满足验收标准。',
          members: [member('小明'), member('仲裁员乙', { voted: true }), member('仲裁员丙')],
          allowed_actions: ['vote', 'recuse'],
        }),
        '提交裁决',
      ],
      [
        'closed',
        arbitration({
          status: 'closed',
          due_at: null,
          outcome: 'taker',
          closed_by: 'vote',
          compensation: 40,
          applicant_statement: '我提交了供水公司公告截图，写明了东区两个片区和停水时间。',
          respondent_statement: '公告没有写明具体到小时的时间段，不满足验收标准。',
          members: [
            member('仲裁员甲', {
              voted: true,
              vote: 'taker',
              reason: '公告写明了范围和时间（8:00–20:00），满足验收标准。',
            }),
            member('仲裁员乙', { voted: true, vote: 'taker', reason: '验收标准没有要求具体到小时以下。' }),
            member('仲裁员丙', {
              voted: true,
              vote: 'poster',
              reason: '公告的时间段只写了白天，没有写夜间是否供水。',
            }),
          ],
        }),
        '裁决结果',
      ],
    ] as const
  ).map(
    ([state, view, ready]): ScreenCase => ({
      file: `web-arbitration-${state}`,
      app: 'web',
      path: `/arbitrations/${ARB_ID}`,
      signedIn: true,
      routes: {
        [`GET /api/v1/arbitrations/${ARB_ID}`]: { body: view },
        [BOUNTY]: { body: viewOf('arbitrating', 'other', []) },
      },
      ready,
    }),
  ),
  // 设置 (FR-AC-6, Settings.dc.html): both tabs; the conditions with ✓/✗ (CI-O-005); and, without that read, a
  // refused switch with the server's gap message.
  {
    file: 'web-settings-roles',
    app: 'web',
    path: '/settings',
    signedIn: true,
    routes: {
      'GET /api/v1/settings': { body: { ...WEB_SETTINGS, is_reviewer: true } },
      'GET /api/v1/settings/eligibility': {
        body: {
          reviewer: {
            eligible: true,
            conditions: [
              { requirement: 'reputation', met: true, required: 60, current: 70, domain: 'health' },
            ],
          },
          arbitrator: {
            eligible: false,
            conditions: [
              { requirement: 'reviewer', met: true },
              { requirement: 'reputation', met: false, required: 80, current: 70, domain: 'health' },
              { requirement: 'reviews', met: false, required: 5, current: 2 },
            ],
          },
        },
      },
    },
    ready: '暂不满足',
  },
  {
    file: 'web-settings-roles-refused',
    app: 'web',
    path: '/settings',
    signedIn: true,
    routes: {
      'GET /api/v1/settings': { body: { ...WEB_SETTINGS, is_reviewer: true } },
      // The conditions cannot be read (a server before CI-O-005): the PRD conditions stay and the button works.
      // A 4xx, so the query does not retry; the switch reads them again after the 403.
      'GET /api/v1/settings/eligibility': {
        status: 404,
        body: { code: 'NOT_FOUND', message: '内容不存在', request_id: 'r0' },
      },
      'POST /api/v1/settings/arbitrator': {
        status: 403,
        body: {
          code: 'FORBIDDEN',
          message:
            '暂不满足仲裁员资格：需要至少一个领域信誉达到 80，目前最高 70，还差 10；需要完成 5 次评审，目前 2 次，还差 3 次',
          request_id: 'r1',
        },
      },
    },
    ready: '共同规则',
    act: (p) => p.getByTestId('role-arbitrator').getByRole('button', { name: '申请开通' }).click(),
    afterReady: '暂不满足仲裁员资格',
  },
  {
    file: 'web-settings-privacy',
    app: 'web',
    path: '/settings?tab=privacy',
    signedIn: true,
    routes: { 'GET /api/v1/settings': { body: WEB_SETTINGS } },
    ready: '浏览器插件：隐私与偏好',
  },
  // 通知中心 (FR-AC-5, Notice.dc.html): unread rows with the header's red dot, and the empty list.
  {
    file: 'web-notifications',
    app: 'web',
    path: '/notifications',
    signedIn: true,
    routes: {
      'GET /api/v1/me': { body: { ...USER, unread_notifications: 2 } },
      'GET /api/v1/notifications': {
        body: page([
          notice(1, 'arbitration.assigned', null, '2026-12-24T01:30:00Z', {
            title: '你被选为仲裁员',
            body: '案件「喝咖啡会导致骨质疏松」请在 72 小时内投票。',
            link: { kind: 'arbitration', id: '01HZ8K3M5Q7R9T1V3X5Z7B9A01' },
          }),
          notice(2, 'bounty.status_changed', null, '2026-12-24T00:40:00Z', {
            title: '悬赏待验收',
            body: '你的悬赏有新的提交，请在 48 小时内验收。',
            link: { kind: 'bounty', id: BOUNTY_ID },
          }),
          notice(3, 'certification.result', '2026-12-23T08:00:00Z', '2026-12-23T07:30:00Z', {
            title: '认证申请需要补充材料',
            link: { kind: 'certification', id: '01HZ8K3M5Q7R9T1V3X5Z7B9R01' },
          }),
          // a row written before CI-C-016: no title, the category label
          notice(4, 'claim.verdict', '2026-12-23T08:00:00Z', '2026-12-10T02:00:00Z'),
        ]),
      },
    },
    ready: '2 条未读',
  },
  {
    file: 'web-notifications-empty',
    app: 'web',
    path: '/notifications',
    signedIn: true,
    routes: {},
    ready: '还没有通知',
  },
  // 认证申请 (FR-AC-2, Certify.dc.html): the empty form, and 我的申请 (listMyCertifications, CI-C-016 (6)).
  {
    file: 'web-certification',
    app: 'web',
    path: '/certifications/new',
    signedIn: true,
    routes: {
      'GET /api/v1/certifications': {
        body: {
          items: [
            {
              id: '01HZ8K3M5Q7R9T1V3X5Z7B9R02',
              type: 'domain',
              domain: 'health',
              status: 'pending',
              created_at: '2026-12-24T02:00:00Z',
            },
            {
              id: '01HZ8K3M5Q7R9T1V3X5Z7B9R01',
              type: 'real_name',
              domain: null,
              status: 'approved',
              created_at: '2026-12-20T02:00:00Z',
            },
          ],
          page: 1,
          page_size: 20,
          total: 2,
        },
      },
    },
    ready: '领域专业认证（健康）',
  },
  // CI-B-030 (4): 409 CERTIFICATION_EXISTS beside the form, what was typed stays; a 400 on the field it names.
  {
    file: 'web-certification-exists',
    app: 'web',
    path: '/certifications/new',
    signedIn: true,
    routes: {
      ...CERT_UPLOAD_ROUTES,
      'POST /api/v1/certifications': {
        status: 409,
        body: {
          code: 'CERTIFICATION_EXISTS',
          message: '你已有相同的认证申请或认证',
          request_id: 'req-screens',
        },
      },
    },
    ready: '还没有提交过申请',
    act: (p) => submitCertification(p, '执业医师，证书编号见材料'),
    afterReady: '你已有相同的认证申请或认证',
  },
  {
    file: 'web-certification-field-error',
    app: 'web',
    path: '/certifications/new',
    signedIn: true,
    routes: {
      ...CERT_UPLOAD_ROUTES,
      'POST /api/v1/certifications': {
        status: 400,
        body: {
          code: 'VALIDATION_FAILED',
          message: '填写的内容不符合要求',
          request_id: 'req-screens',
          details: { fields: [{ field: 'domain', message: '该领域暂不受理认证' }] },
        },
      },
    },
    ready: '还没有提交过申请',
    act: (p) => submitCertification(p),
    afterReady: '该领域暂不受理认证',
  },
  // 积分商城 (FR-AC-4), the profile tab as `Profile.dc.html` draws it: balance, four items, 兑换记录.
  {
    file: 'web-profile-shop',
    app: 'web',
    path: `/users/${USER.id}?tab=shop`,
    signedIn: true,
    routes: { ...PROFILE_OWN_ROUTES, ...SHOP_ROUTES },
    ready: '兑换记录',
    afterReady: '悬赏置顶 24 小时',
  },
  // After a press: the success line; after a press with too few points: the server's message and 去充值.
  {
    file: 'web-shop-ordered',
    app: 'web',
    path: '/shop',
    signedIn: true,
    routes: SHOP_ROUTES,
    ready: '领域徽章边框',
    act: async (p) => {
      await p.getByRole('button', { name: '兑换「AI 分析次数 +10」' }).click();
    },
    afterReady: '已兑换「AI 分析次数 +10」，扣除 50 积分',
  },
  {
    file: 'web-shop-insufficient',
    app: 'web',
    path: '/shop',
    signedIn: true,
    routes: {
      ...SHOP_ROUTES,
      'POST /api/v1/shop/orders': {
        status: 409,
        body: { code: 'INSUFFICIENT_BALANCE', message: '积分不足', request_id: 'req-screens' },
      },
    },
    ready: '领域徽章边框',
    act: async (p) => {
      await p.getByRole('button', { name: '兑换「提前解锁完整报告」' }).click();
    },
    afterReady: '去充值',
  },
  // 社区规则 (Rules.dc.html): a guest at the top, and the page opened at chapter 8 from its anchor.
  { file: 'web-rules', app: 'web', path: '/rules', routes: {}, ready: '共 13 章 52 条' },
  {
    file: 'web-rules-chapter',
    app: 'web',
    path: '/rules#ch8',
    routes: {},
    ready: '验收后双方可以互评，评价计入服务评分。',
  },
  {
    file: 'web-report',
    app: 'web',
    path: `/reports/new?type=claim&id=${CLAIM_ID}`,
    signedIn: true,
    routes: {},
    ready: '违反了什么规章',
  },
  {
    file: 'web-tickets',
    app: 'web',
    path: '/tickets',
    signedIn: true,
    routes: { 'GET /api/v1/tickets/mine': { body: { ...TICKETS, has_more: false } } },
    ready: '处理结果：已折叠该观点，核实信誉 −10。',
  },
  {
    file: 'web-tickets-appeal',
    app: 'web',
    path: `/tickets?appeal=${TICKETS.items[1]!.id}`,
    signedIn: true,
    routes: { 'GET /api/v1/tickets/mine': { body: TICKETS } },
    ready: '申诉理由',
  },
  { file: 'web-login-prompt', app: 'web', path: '/wallet', routes: {}, ready: '完整功能请登录' },
  { file: 'web-not-found', app: 'web', path: '/no-such-page', routes: {}, ready: '页面不存在' },
];

function noneLookup(over: Partial<components['schemas']['LookupResponse']> = {}) {
  return { result_type: 'none', exact: [], candidates: [], can_create: true, url_hash: null, ...over };
}

const LOOKUP = 'POST /api/v1/claims/lookup';
const EXT_EXACT = [HOT[0]!, { ...HOT[2]!, id: '01HZ8K3M5Q7R9T1V3X5Z7B9C33' }];
const extEvidences: Routes = {
  'GET /api/v1/claims/{id}/evidences': {
    body: page(
      [
        ...EVIDENCES.items,
        evidence(3, {
          stance: 'support',
          body: '国家卫健委发布的膳食指南建议成年人每日咖啡因摄入不超过 400 毫克。',
          source_url: 'https://example.gov/guide',
        }),
      ],
      1,
      false,
      3,
    ),
  },
};
const SETTINGS: Settings = {
  full_url_lookup: true,
  auto_hint: true,
  skip_domains: [],
  is_reviewer: false,
  is_arbitrator: false,
};

const ext: ScreenCase[] = [
  {
    file: 'ext-exact-guest',
    app: 'ext',
    path: '/sidepanel.html',
    routes: { [LOOKUP]: { body: noneLookup({ result_type: 'exact', exact: EXT_EXACT }) }, ...extEvidences },
    ready: '已匹配说法',
    afterReady: '营养师小李',
  },
  {
    // The prototype's 已匹配 after the vote: the AI summary, its [n] linked to the evidence items below.
    file: 'ext-exact-voted',
    app: 'ext',
    path: '/sidepanel.html',
    signedIn: true,
    routes: {
      [LOOKUP]: { body: noneLookup({ result_type: 'exact', exact: EXT_EXACT }) },
      ...extEvidences,
      [`GET /api/v1/claims/${CLAIM_ID}`]: {
        body: detail({
          my_votes: { like: true, dislike: false, credibility: 'partly_credible' },
          ai_summary_available: true,
          allowed_actions: ALL_CLAIM_ACTIONS,
        }),
      },
      [`GET /api/v1/claims/${CLAIM_ID}/ai-summary`]:
        claimRoutes(VOTED_DETAIL)[`GET /api/v1/claims/${CLAIM_ID}/ai-summary`]!,
      'GET /api/v1/settings': { body: SETTINGS },
    },
    ready: 'AI 总结（只整理证据，不下结论）',
    afterReady: '营养师小李',
  },
  // The evidence form in the card (CI-C-009 (4)): empty, then filled before 「提交证据」.
  ...(['empty', 'filled'] as const).map(
    (state): ScreenCase => ({
      file: `ext-evidence-form-${state}`,
      app: 'ext',
      path: '/sidepanel.html',
      signedIn: true,
      routes: {
        [LOOKUP]: { body: noneLookup({ result_type: 'exact', exact: EXT_EXACT }) },
        ...extEvidences,
        [`GET /api/v1/claims/${CLAIM_ID}`]: {
          body: detail({
            my_votes: { like: false, dislike: false, credibility: null },
            allowed_actions: ALL_CLAIM_ACTIONS,
          }),
        },
        'GET /api/v1/settings': { body: SETTINGS },
      },
      ready: '要上传图片或文件，请到',
      act: async (p) => {
        const form = p.getByTestId('evidence-form');
        await form.locator('button:not([disabled])', { hasText: /提交证据$/ }).waitFor();
        if (state === 'empty') return;
        await form.getByRole('button', { name: /^反\s?驳$/ }).click();
        await form.getByLabel('证据说明').fill('疾控中心的科普文章说明，适量喝咖啡与骨质疏松没有直接关系。');
        await form.getByLabel('证据链接').fill('https://www.example.org/coffee-bone');
      },
      afterReady: '营养师小李',
    }),
  ),
  {
    file: 'ext-exact-signed-in',
    app: 'ext',
    path: '/sidepanel.html',
    signedIn: true,
    routes: {
      [LOOKUP]: { body: noneLookup({ result_type: 'exact', exact: EXT_EXACT }) },
      ...extEvidences,
      [`GET /api/v1/claims/${CLAIM_ID}`]: {
        body: detail({
          my_votes: { like: false, dislike: false, credibility: null },
          allowed_actions: ['vote'],
        }),
      },
      'GET /api/v1/settings': { body: SETTINGS },
    },
    ready: '你觉得它是真的吗？',
    // The row shows while the session restores, buttons disabled: wait for an enabled 可信, then for the evidence.
    act: (p) =>
      p
        .locator('button:not([disabled])', { hasText: /^可\s?信$/ })
        .first()
        .waitFor(),
    afterReady: '营养师小李',
  },
  {
    file: 'ext-related',
    app: 'ext',
    path: '/sidepanel.html',
    routes: {
      [LOOKUP]: {
        body: noneLookup({
          result_type: 'related',
          candidates: [
            { claim: HOT[0]!, similarity: 0.91, rank: 1, basis: 'title' },
            { claim: HOT[4]!, similarity: 0.83, rank: 2, basis: 'snippet' },
          ],
        }),
      },
    },
    ready: /可能相关的说法/,
  },
  {
    // FR-PL-6: signed in, after 「AI 帮我判断」 — the hint 「可能是第 2 条」 and the AI's reason; nothing bound yet.
    file: 'ext-related-judged',
    app: 'ext',
    path: '/sidepanel.html',
    signedIn: true,
    routes: {
      [LOOKUP]: {
        body: noneLookup({
          result_type: 'related',
          candidates: [
            { claim: HOT[0]!, similarity: 0.91, rank: 1, basis: 'title' },
            { claim: HOT[4]!, similarity: 0.83, rank: 2, basis: 'snippet' },
          ],
        }),
      },
      'POST /api/v1/claims/lookup/judge': {
        body: {
          result: 'ok',
          verdict: 'same',
          same_claim_id: HOT[4]!.id,
          reason: '网页和第 2 条说的是同一件事：同一时间、同一地点的同一条传言。',
        },
      },
      'GET /api/v1/settings': { body: SETTINGS },
    },
    ready: /可能相关的说法/,
    act: async (p) => {
      const ask = p.locator('button:not([disabled])', { hasText: 'AI 帮我判断' });
      await p.getByText('小明').waitFor();
      await ask.click();
    },
    afterReady: '可能是第 2 条',
  },
  {
    file: 'ext-none',
    app: 'ext',
    path: '/sidepanel.html',
    routes: { [LOOKUP]: { body: noneLookup() } },
    ready: '暂无说法',
  },
  {
    // 「发起核实」 inside the panel, signed in: after the click the form becomes 「已创建说法」.
    file: 'ext-none-created',
    app: 'ext',
    path: '/sidepanel.html',
    signedIn: true,
    routes: {
      [LOOKUP]: { body: noneLookup() },
      'POST /api/v1/claims': { status: 201, body: detail({ my_votes: { like: false, credibility: null } }) },
      'GET /api/v1/settings': { body: SETTINGS },
    },
    ready: '要核实的说法',
    act: (p) => p.getByRole('button', { name: '发起核实', exact: true }).click(),
    afterReady: '已创建说法',
  },
  {
    file: 'ext-unverifiable',
    app: 'ext',
    path: '/sidepanel.html',
    routes: { [LOOKUP]: { body: noneLookup({ result_type: 'unverifiable', can_create: false }) } },
    ready: '这个页面暂不核实',
  },
  {
    file: 'ext-unsupported',
    app: 'ext',
    path: '/sidepanel.html',
    chrome: { tab: { id: 7, url: 'chrome://newtab/', title: '新标签页' } },
    routes: {},
    ready: '当前页面不支持查询',
  },
  {
    file: 'ext-skipped',
    app: 'ext',
    path: '/sidepanel.html',
    chrome: {
      local: {
        'yt.settings': JSON.stringify({
          full_url_lookup: true,
          auto_hint: true,
          skip_domains: ['example.com'],
        }),
      },
    },
    routes: {},
    ready: '这个网站在你的不查询名单里',
  },
  {
    file: 'ext-error',
    app: 'ext',
    path: '/sidepanel.html',
    routes: {
      [LOOKUP]: {
        status: 500,
        body: { code: 'INTERNAL', message: '服务器开小差了', request_id: 'req-screens' },
      },
    },
    ready: '暂时无法查询，请稍后重试',
  },
  {
    file: 'ext-settings',
    app: 'ext',
    path: '/sidepanel.html',
    routes: { [LOOKUP]: { body: noneLookup() } },
    ready: '暂无说法',
    // A bordered button now (prototype): Ant Design puts a space between its two characters.
    act: (p) => p.getByRole('button', { name: /^设\s?置$/ }).click(),
    afterReady: '隐私设置',
  },
  {
    file: 'ext-login',
    app: 'ext',
    path: '/sidepanel.html',
    routes: { [LOOKUP]: { body: noneLookup() } },
    ready: '暂无说法',
    act: (p) => p.getByRole('button', { name: /^登\s?录$/ }).click(),
    afterReady: '邮箱或手机号',
  },
];

export const CASES: ScreenCase[] = [...web, ...ext];

/** The session a signed-in case restores: the refresh answer, merged under the case's own routes. */
export function routesOf(c: ScreenCase): Routes {
  return c.signedIn ? { ...REFRESH, ...c.routes } : c.routes;
}
