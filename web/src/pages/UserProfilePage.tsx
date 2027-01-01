import type { MouseEvent, ReactNode } from 'react';
import { Badge, Button, Col, Row, Space, Spin, Typography, theme } from 'antd';
import { useQuery } from '@tanstack/react-query';
import { Link, useHref, useNavigate, useParams, useSearchParams } from 'react-router-dom';
import { api } from '../api/client';
import { asUiError, unwrap } from '../api/query';
import type { components } from '../api/schema';
import { useSession } from '../auth/useSession';
import { FavouriteLists } from '../components/FavouriteLists';
import { ArbitrationEntry, MyArbitrations, MyClaims } from '../components/profile/ProfileLists';
import { ARB_PENDING, useArbitrationEntry } from '../lib/myLists';
import { QueryError, RefetchError } from '../components/QueryError';
import { PendingRatings } from '../components/profile/PendingRatings';
import { ShopPanel } from '../components/shop/ShopPanel';
import { serviceRatingText } from '../lib/ratingRules';
import { BOUNTY_STATUS_LABEL, cardTitle } from '../lib/bountyLabels';
import { DOMAIN_LABEL } from '../lib/claimLabels';
import { pageParam } from '../lib/claimRules';
import {
  ARB_VIEW,
  BUILT_TABS,
  PROFILE_FLOW,
  PROFILE_FLOW_TEXT,
  PROFILE_TABS,
  SOON_TEXT,
  certificationText,
  progressFill,
  scoredDomains,
  tabParam,
  type ProfileTab,
} from '../lib/profileLabels';
import NotFoundPage from './NotFoundPage';
import { NotificationCenter } from './NotificationsPage';

type PublicProfile = components['schemas']['PublicProfile'];
type BountySummary = components['schemas']['BountySummary'];

const PAGE_SIZE = 20;
/** The ideographic space (U+3000) between the state and the reward in the prototype's 「当前：…」 line. */
const WIDE_SPACE = '\u3000';
/** Bar heights drawn in the prototype; the theme has no token for a bar's thickness. */
const REPUTATION_BAR_PX = 10;
const PROGRESS_STEP_PX = 8;

/** The plain line under 去充值 (prototype `Profile.dc.html`, the same rule as the register page). */
export const POINTS_RULE_TEXT = '积分不可提现，信誉分不能购买。';

/** A vertical stack whose gap is a theme token. */
function column(gap: number) {
  return { display: 'flex', flexDirection: 'column', gap } as const;
}

/** A section heading (h2, so a screen reader can jump between sections), at the prototype's 16 px weight. */
function SectionTitle({ children }: { children: ReactNode }) {
  const { token } = theme.useToken();
  return (
    <Typography.Title level={2} style={{ margin: 0, fontSize: token.fontSizeLG }}>
      {children}
    </Typography.Title>
  );
}

/** A section that is not built yet: its heading and one line, so the layout is final (CI-O-004). */
function Soon({ title, testId }: { title?: string; testId: string }) {
  const { token } = theme.useToken();
  return (
    <section data-testid={testId} style={column(token.marginXS)}>
      {title && <SectionTitle>{title}</SectionTitle>}
      <Typography.Text type="secondary">{SOON_TEXT}</Typography.Text>
    </section>
  );
}

/**
 * 服务评价 (FR-BT-8, CI-O-008): 「服务评价 4.6 / 5（12 单）」 and the line that it is separate from reputation, as the
 * prototype draws it, when `service_rating.count` is above 0; otherwise (or from a server without the field)
 * 「还没有服务评价」.
 */
function ServiceRating({ p }: { p: PublicProfile }) {
  const text = serviceRatingText(p.service_rating);
  return (
    <div data-testid="profile-service-rating" style={{ marginTop: 8 }}>
      <div>
        <Typography.Text strong>服务评价</Typography.Text>
        {`${WIDE_SPACE}${text ?? '还没有服务评价'}`}
      </div>
      <Typography.Text type="secondary">服务评价与核实信誉分开计算。</Typography.Text>
    </div>
  );
}

/** 分领域核实信誉 bars (scores are 0 to 100), the counts of the profile, 服务评价. */
function PublicTab({ p }: { p: PublicProfile }) {
  const { token } = theme.useToken();
  const domains = scoredDomains(p.reputation);
  return (
    <Row gutter={[48, 22]}>
      <Col xs={24} lg={10}>
        <section data-testid="profile-reputation" style={column(token.marginSM)}>
          <SectionTitle>分领域核实信誉</SectionTitle>
          {domains.length === 0 ? (
            <Typography.Text type="secondary">还没有领域信誉</Typography.Text>
          ) : (
            domains.map((r) => (
              <div key={r.domain} data-testid="reputation-row">
                <div style={{ display: 'flex', justifyContent: 'space-between' }}>
                  <span>{DOMAIN_LABEL[r.domain] ?? r.domain}</span>
                  <Typography.Text strong>{r.score}</Typography.Text>
                </div>
                {/* The bar is the prototype's 10 px track; its length is the score in %. */}
                <div
                  aria-hidden="true"
                  style={{
                    height: REPUTATION_BAR_PX,
                    borderRadius: token.borderRadiusSM,
                    background: token.colorFillSecondary,
                  }}
                >
                  <div
                    style={{
                      height: REPUTATION_BAR_PX,
                      borderRadius: token.borderRadiusSM,
                      background: token.colorPrimary,
                      width: `${Math.min(100, Math.max(0, r.score))}%`,
                    }}
                  />
                </div>
              </div>
            ))
          )}
          <Typography.Text data-testid="profile-counts">
            {`发起说法 ${p.claims_count} 条 · 提交证据 ${p.evidences_count} 条`}
          </Typography.Text>
          <ServiceRating p={p} />
        </section>
      </Col>
      <Col xs={24} lg={14}>
        <Soon title="历史贡献" testId="soon-history" />
      </Col>
    </Row>
  );
}

/**
 * One bounty row (prototype `Profile.dc.html`): the claim title as the link to the bounty, the five-step bar,
 * the flow line (我发起的悬赏 only, as drawn), and 「当前：<state>」, a wide space and 「N 积分」, with the state names of the hall.
 */
function BountyRow({ b, flowLine }: { b: BountySummary; flowLine: boolean }) {
  const { token } = theme.useToken();
  const { filled, muted } = progressFill(b.status);
  const on = muted ? token.colorTextQuaternary : token.colorPrimary;
  return (
    <article
      data-testid="profile-bounty"
      style={{
        border: `${token.lineWidth}px ${token.lineType} ${token.colorBorder}`,
        borderRadius: token.borderRadiusLG,
        padding: token.padding,
        ...column(token.marginXS),
      }}
    >
      <Link to={`/bounties/${b.id}`} title={b.claim.title} style={{ fontWeight: 700 }}>
        {cardTitle(b.claim.title)}
      </Link>
      {/* The prototype's five 8 px steps; muted when the bounty ended without 已完成. */}
      <div
        aria-hidden="true"
        data-testid="bounty-progress"
        data-muted={muted}
        style={{ display: 'flex', gap: token.marginXXS }}
      >
        {PROFILE_FLOW.map((s, i) => (
          <div
            key={s}
            data-filled={i < filled}
            style={{
              flex: 1,
              height: PROGRESS_STEP_PX,
              borderRadius: token.borderRadiusXS,
              background: i < filled ? on : token.colorFillSecondary,
            }}
          />
        ))}
      </div>
      {flowLine && <Typography.Text type="secondary">{PROFILE_FLOW_TEXT}</Typography.Text>}
      <div data-testid="bounty-now">
        当前：<Typography.Text strong>{BOUNTY_STATUS_LABEL[b.status]}</Typography.Text>
        {`${WIDE_SPACE}${b.reward} 积分`}
      </div>
    </article>
  );
}

/**
 * 我发起的悬赏 (`mine=posted`) or 我的悬赏接单 (`mine=taken`), 20 per page, newest first, paged as the hall
 * (`?page=`). The key carries the user id, so another account never sees a cached page of the previous one.
 */
function MyBounties({
  mine,
  userId,
  page,
  onPage,
}: {
  mine: 'posted' | 'taken';
  userId: string;
  page: number;
  onPage: (page: number) => void;
}) {
  const q = useQuery({
    queryKey: ['bounties', 'mine', userId, mine, page],
    queryFn: () =>
      unwrap(api.GET('/api/v1/bounties', { params: { query: { mine, page, page_size: PAGE_SIZE } } })),
  });
  const { token } = theme.useToken();
  const title = mine === 'posted' ? '我发起的悬赏' : '我的悬赏接单';
  let body: ReactNode;
  if (q.isPending) body = <Spin />;
  else if (q.isLoadingError) body = <QueryError error={q.error} onRetry={() => void q.refetch()} />;
  else if (q.data.items.length === 0 && page === 1)
    body = (
      <Typography.Text type="secondary" data-testid="profile-bounties-empty">
        {mine === 'posted' ? '还没有发起过悬赏。' : '还没有接过悬赏。'}
      </Typography.Text>
    );
  else
    body = (
      <>
        {q.data.items.map((b) => (
          <BountyRow key={b.id} b={b} flowLine={mine === 'posted'} />
        ))}
        <Space>
          <Button disabled={page <= 1} onClick={() => onPage(page - 1)}>
            上一页
          </Button>
          <Typography.Text type="secondary">第 {page} 页</Typography.Text>
          <Button disabled={!q.data.has_more} onClick={() => onPage(page + 1)}>
            下一页
          </Button>
        </Space>
      </>
    );
  return (
    <section data-testid={`profile-${mine}`} style={column(token.marginSM)}>
      <SectionTitle>{title}</SectionTitle>
      <RefetchError query={q} />
      {body}
    </section>
  );
}

/** 我的账户: the balance, 去充值 and the rule line; the entries stay on the wallet page (no second list). */
function AccountTab() {
  const { token } = theme.useToken();
  const navigate = useNavigate();
  const wallet = useQuery({
    queryKey: ['wallet'],
    queryFn: () => unwrap(api.GET('/api/v1/wallet')),
  });
  return (
    <Row gutter={[48, 22]}>
      <Col xs={24} lg={10}>
        <section
          data-testid="profile-account"
          style={{
            background: token.colorFillAlter,
            borderRadius: token.borderRadiusLG,
            padding: token.paddingLG,
            ...column(token.marginXS),
          }}
        >
          {wallet.isPending ? (
            <Spin />
          ) : wallet.isLoadingError ? (
            <QueryError error={wallet.error} onRetry={() => void wallet.refetch()} />
          ) : (
            <>
              <RefetchError query={wallet} />
              <div>
                可用积分{' '}
                <Typography.Text strong style={{ fontSize: 26 }} data-testid="profile-available">
                  {wallet.data.available}
                </Typography.Text>
              </div>
              <div data-testid="profile-frozen">{`冻结中 ${wallet.data.frozen}`}</div>
            </>
          )}
          <Button
            type="primary"
            size="large"
            onClick={() => navigate('/wallet/topup')}
            style={{ fontWeight: 700 }}
          >
            去充值
          </Button>
          <Typography.Text type="secondary">{POINTS_RULE_TEXT}</Typography.Text>
        </section>
      </Col>
      <Col xs={24} lg={14}>
        <section style={column(token.marginSM)}>
          <SectionTitle>积分流水</SectionTitle>
          <Link to="/wallet">在我的积分页查看积分流水</Link>
          <Typography.Text type="secondary">我发起的悬赏在「我发起的」标签页查看。</Typography.Text>
        </section>
      </Col>
    </Row>
  );
}

/** The existing settings route that 「设置」 opens. */
const SETTINGS_PATH = '/settings';

/**
 * 「设置」 in the header, right of the name, as the prototype draws it (an outlined link at button height). A real
 * link (`<a href>`), so it can be opened in a new tab; a plain click stays inside the app. Own page only.
 */
function SettingsLink() {
  const navigate = useNavigate();
  const href = useHref(SETTINGS_PATH);
  const { token } = theme.useToken();
  const onClick = (e: MouseEvent<HTMLElement>) => {
    if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    navigate(SETTINGS_PATH);
  };
  return (
    <Button
      size="large"
      href={href}
      onClick={onClick}
      autoInsertSpace={false}
      data-testid="profile-settings"
      style={{ fontWeight: token.fontWeightStrong }}
    >
      设置
    </Button>
  );
}

/**
 * Route `/users/:userId`, 个人主页 (FR-AC-7; guests may read it, FR-AC-8), laid out as the prototype
 * `docs/prototype/Profile.dc.html` (CI-O-004). The header (nickname, 「认证：……」 from `certification_details`) and
 * the tab row; the tab and the page of each list live in the address (`?tab=`, `?page=`, `?cpage=`, `?apage=`).
 * Another user's page, and every page for a guest, shows only 「公开主页」. Built: 公开主页 (reputation per domain,
 * counts), 我发起的说法, 我发起的悬赏, 我参与的仲裁（当事人）, 我的悬赏接单, 我的收藏, 通知, 我的账户, 积分商城 (FR-AC-4,
 * `?page=` pages 兑换记录), and the view
 * `?tab=arb` (我担任仲裁员的案件) that 「仲裁」 opens. Every other tab or section shows 「即将开放」; what each needs
 * from the contract is in CI-D-010. A user who does not exist: the 404 page. Of the prototype's header links
 * 「设置」 and 「仲裁」 are built, on the own page; 认证申请 is in the user menu and 联系审核团队 comes with its feature.
 */
export default function UserProfilePage() {
  const { userId = '' } = useParams();
  const [params, setParams] = useSearchParams();
  const session = useSession();
  const { token } = theme.useToken();
  const q = useQuery({
    queryKey: ['users', userId, 'profile'],
    queryFn: () => unwrap(api.GET('/api/v1/users/{user_id}', { params: { path: { user_id: userId } } })),
  });
  // 仲裁 entry and its dot: the own page only (the address names the signed-in user).
  const arb = useArbitrationEntry(userId, session.status === 'user' && session.user.id === userId);

  if (q.isPending || session.status === 'loading') return <Spin />;
  if (q.isError && asUiError(q.error).status === 404) return <NotFoundPage />;
  // CI-C-020: the whole-page box only when there is nothing to show; otherwise the bar above the header.
  if (q.isLoadingError) return <QueryError error={q.error} onRetry={() => void q.refetch()} />;

  const p = q.data;
  const own = session.status === 'user' && session.user.id === p.id;
  const tab = tabParam(params.get('tab'), own);
  const page = pageParam(params.get('page'));
  const tabs = own ? PROFILE_TABS : PROFILE_TABS.filter((t) => t.id === 'pub');
  const pick = (id: ProfileTab) => {
    const next = new URLSearchParams();
    if (id !== 'pub') next.set('tab', id);
    setParams(next);
  };
  // Two paged lists share a tab, so each has its own key: `page` (bounties, favourites, the arbitrator's cases),
  // `cpage` (我发起的说法), `apage` (我参与的仲裁).
  const pageOf = (key: string) => (n: number) => {
    const next = new URLSearchParams(params);
    if (n <= 1) next.delete(key);
    else next.set(key, String(n));
    setParams(next);
  };
  const onPage = pageOf('page');

  let content: ReactNode;
  if (tab === 'pub') content = <PublicTab p={p} />;
  else if (tab === 'created')
    content = (
      <Row gutter={[48, 22]}>
        <Col xs={24} lg={10}>
          <MyClaims userId={p.id} page={pageParam(params.get('cpage'))} onPage={pageOf('cpage')} />
        </Col>
        <Col xs={24} lg={14}>
          <Space direction="vertical" size={22} style={{ width: '100%' }}>
            <MyBounties mine="posted" userId={p.id} page={page} onPage={onPage} />
            <PendingRatings userId={p.id} />
          </Space>
        </Col>
      </Row>
    );
  else if (tab === 'records')
    content = (
      <Row gutter={[48, 22]}>
        <Col xs={24} lg={10}>
          <Space direction="vertical" size={22} style={{ width: '100%' }}>
            <Soon title="我的评论" testId="soon-my-comments" />
            <MyArbitrations
              userId={p.id}
              role="party"
              page={pageParam(params.get('apage'))}
              onPage={pageOf('apage')}
            />
          </Space>
        </Col>
        <Col xs={24} lg={14}>
          <MyBounties mine="taken" userId={p.id} page={page} onPage={onPage} />
        </Col>
      </Row>
    );
  else if (tab === 'favs') content = <FavouriteLists userId={p.id} page={page} onPage={onPage} />;
  else if (tab === 'mine') content = <AccountTab />;
  else if (tab === 'notice') content = <NotificationCenter embedded />;
  else if (tab === 'shop') content = <ShopPanel userId={p.id} page={page} onPage={onPage} />;
  else if (tab === ARB_VIEW)
    content = <MyArbitrations userId={p.id} role="arbitrator" page={page} onPage={onPage} />;
  else content = <Soon testId={`soon-tab-${tab}`} />;

  return (
    <Space direction="vertical" size={22} style={{ width: '100%' }}>
      <RefetchError query={q} />
      <div
        style={{ display: 'flex', alignItems: 'center', gap: token.marginSM }}
        data-testid="profile-header"
      >
        <div style={{ flex: 1, minWidth: 0 }}>
          <Typography.Title level={1} style={{ margin: 0, fontSize: 28 }}>
            {p.nickname}
          </Typography.Title>
          <Typography.Text type="secondary" data-testid="profile-certifications">
            {certificationText(p)}
          </Typography.Text>
        </div>
        {own && <SettingsLink />}
        {own && <ArbitrationEntry userId={p.id} assigned={arb.assigned} dot={arb.entryDot} />}
      </div>
      <div style={{ display: 'flex', gap: token.marginXS, flexWrap: 'wrap' }} data-testid="profile-tabs">
        {tabs.map((t) => (
          <Button
            key={t.id}
            type={tab === t.id ? 'primary' : 'default'}
            aria-pressed={tab === t.id}
            size="large"
            onClick={() => pick(t.id)}
          >
            {t.label}
            {t.id === 'records' && arb.recordsDot && (
              <Badge dot data-testid="records-dot" offset={[4, -8]}>
                <span style={{ position: 'absolute', left: -9999 }}>{ARB_PENDING}</span>
              </Badge>
            )}
          </Button>
        ))}
      </div>
      <div data-testid={`profile-tab-${tab}`} data-built={BUILT_TABS.includes(tab)}>
        {content}
      </div>
    </Space>
  );
}
