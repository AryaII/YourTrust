import { lazy } from 'react';
import type { ComponentType, LazyExoticComponent } from 'react';
import type { LoginTrigger } from './lib/telemetry';

export interface AppRoute {
  path: string;
  name: string;
  title: string;
  area: 'site' | 'admin';
  /**
   * Site pages only. `public`: a guest can read it (FR-AC-8: hot list, search, claim detail, bounty hall, public
   * profile, login, register). `user`: a guest sees the login prompt, recorded as `login_prompted` with `trigger`.
   */
  access?: 'public' | 'user';
  trigger?: LoginTrigger;
  component: LazyExoticComponent<ComponentType>;
}

/** Every page of the website and the admin console. Route names are stable: links and tests use them. */
export const routes: AppRoute[] = [
  {
    path: '/',
    name: 'HomePage',
    title: '热点',
    area: 'site',
    access: 'public',
    component: lazy(() => import('./pages/HomePage')),
  },
  {
    path: '/rules',
    name: 'RulesPage',
    title: '社区规则',
    area: 'site',
    access: 'public',
    component: lazy(() => import('./pages/RulesPage')),
  },
  {
    path: '/search',
    name: 'SearchPage',
    title: '搜索', // redirects to `/` with the same query: search is on the home page
    area: 'site',
    access: 'public',
    component: lazy(() => import('./pages/SearchPage')),
  },
  {
    path: '/claims/new',
    name: 'CreateClaimPage',
    title: '发起核实',
    area: 'site',
    access: 'user',
    trigger: 'create_claim',
    component: lazy(() => import('./pages/CreateClaimPage')),
  },
  {
    path: '/claims/:claimId',
    name: 'ClaimDetailPage',
    title: '说法详情',
    area: 'site',
    access: 'public',
    component: lazy(() => import('./pages/ClaimDetailPage')),
  },
  {
    path: '/bounties',
    name: 'BountyHallPage',
    title: '悬赏广场',
    area: 'site',
    access: 'public',
    component: lazy(() => import('./pages/BountyHallPage')),
  },
  {
    path: '/bounties/new',
    name: 'BountyPublishPage',
    title: '发布悬赏',
    area: 'site',
    access: 'user',
    trigger: 'bounty',
    component: lazy(() => import('./pages/BountyPublishPage')),
  },
  {
    path: '/bounties/:bountyId',
    name: 'BountyDetailPage',
    title: '悬赏详情',
    area: 'site',
    access: 'user',
    trigger: 'bounty_detail',
    component: lazy(() => import('./pages/BountyDetailPage')),
  },
  {
    path: '/arbitrations/:arbitrationId',
    name: 'ArbitrationPage',
    title: '仲裁',
    area: 'site',
    access: 'user',
    trigger: 'other',
    component: lazy(() => import('./pages/ArbitrationPage')),
  },
  {
    path: '/reviews',
    name: 'ReviewsPage',
    title: '我的评审',
    area: 'site',
    access: 'user',
    trigger: 'other',
    component: lazy(() => import('./pages/ReviewsPage')),
  },
  {
    path: '/wallet',
    name: 'WalletPage',
    title: '钱包',
    area: 'site',
    access: 'user',
    trigger: 'other',
    component: lazy(() => import('./pages/WalletPage')),
  },
  {
    path: '/wallet/topup',
    name: 'TopupPage',
    title: '充值',
    area: 'site',
    access: 'user',
    trigger: 'other',
    component: lazy(() => import('./pages/TopupPage')),
  },
  {
    path: '/shop',
    name: 'ShopPage',
    title: '积分商城',
    area: 'site',
    access: 'user',
    trigger: 'other',
    component: lazy(() => import('./pages/ShopPage')),
  },
  {
    path: '/notifications',
    name: 'NotificationsPage',
    title: '通知',
    area: 'site',
    access: 'user',
    trigger: 'other',
    component: lazy(() => import('./pages/NotificationsPage')),
  },
  {
    path: '/favourites',
    name: 'FavouritesPage',
    title: '收藏',
    area: 'site',
    access: 'user',
    trigger: 'other',
    component: lazy(() => import('./pages/FavouritesPage')),
  },
  {
    path: '/tickets',
    name: 'TicketsPage',
    title: '审核中心', // FR-MD-6: 我的工单, 联系审核团队, 提交申诉, 申请仲裁
    area: 'site',
    access: 'user',
    trigger: 'other',
    component: lazy(() => import('./pages/TicketsPage')),
  },
  {
    path: '/reports/new',
    name: 'ReportPage',
    title: '举报',
    area: 'site',
    access: 'user',
    trigger: 'other',
    component: lazy(() => import('./pages/ReportPage')),
  },
  {
    path: '/settings',
    name: 'SettingsPage',
    title: '设置',
    area: 'site',
    access: 'user',
    trigger: 'profile',
    component: lazy(() => import('./pages/SettingsPage')),
  },
  {
    path: '/certifications/new',
    name: 'CertificationPage',
    title: '认证申请',
    area: 'site',
    access: 'user',
    trigger: 'profile',
    component: lazy(() => import('./pages/CertificationPage')),
  },
  {
    path: '/users/:userId',
    name: 'UserProfilePage',
    title: '用户主页',
    area: 'site',
    access: 'public',
    component: lazy(() => import('./pages/UserProfilePage')),
  },
  {
    path: '/login',
    name: 'LoginPage',
    title: '登录',
    area: 'site',
    access: 'public',
    component: lazy(() => import('./pages/LoginPage')),
  },
  {
    path: '/register',
    name: 'RegisterPage',
    title: '注册',
    area: 'site',
    access: 'public',
    component: lazy(() => import('./pages/RegisterPage')),
  },
  {
    path: '/admin/login',
    name: 'AdminLoginPage',
    title: '后台登录',
    area: 'admin',
    component: lazy(() => import('./pages/admin/AdminLoginPage')),
  },
  {
    path: '/admin/tickets',
    name: 'AdminTicketsPage',
    title: '工单',
    area: 'admin',
    component: lazy(() => import('./pages/admin/AdminTicketsPage')),
  },
  {
    path: '/admin/tickets/:ticketId',
    name: 'AdminTicketDetailPage',
    title: '工单详情',
    area: 'admin',
    component: lazy(() => import('./pages/admin/AdminTicketDetailPage')),
  },
  {
    path: '/admin/content',
    name: 'AdminContentPage',
    title: '内容管理',
    area: 'admin',
    component: lazy(() => import('./pages/admin/AdminContentPage')),
  },
  {
    path: '/admin/approvals',
    name: 'AdminApprovalsPage',
    title: '二人审批',
    area: 'admin',
    component: lazy(() => import('./pages/admin/AdminApprovalsPage')),
  },
  {
    path: '/admin/arbitrations',
    name: 'AdminArbitrationsPage',
    title: '仲裁调度',
    area: 'admin',
    component: lazy(() => import('./pages/admin/AdminArbitrationsPage')),
  },
  {
    path: '/admin/users',
    name: 'AdminUsersPage',
    title: '用户与处罚',
    area: 'admin',
    component: lazy(() => import('./pages/admin/AdminUsersPage')),
  },
  {
    path: '/admin/ledger',
    name: 'AdminLedgerPage',
    title: '对账与调账',
    area: 'admin',
    component: lazy(() => import('./pages/admin/AdminLedgerPage')),
  },
  {
    path: '/admin/config',
    name: 'AdminConfigPage',
    title: '规则参数',
    area: 'admin',
    component: lazy(() => import('./pages/admin/AdminConfigPage')),
  },
  {
    path: '/admin/ai',
    name: 'AdminAiPage',
    title: 'AI 监控',
    area: 'admin',
    component: lazy(() => import('./pages/admin/AdminAiPage')),
  },
  {
    path: '/admin/audit-logs',
    name: 'AdminAuditLogsPage',
    title: '审计日志',
    area: 'admin',
    component: lazy(() => import('./pages/admin/AdminAuditLogsPage')),
  },
];

/** Opt in to the react-router v7 behaviour now, so the later upgrade changes nothing. */
export const routerFuture = { v7_startTransition: true, v7_relativeSplatPath: true } as const;
