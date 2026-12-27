import { Suspense } from 'react';
import { Badge, Button, Dropdown, Layout, Menu, Space, Spin, Typography } from 'antd';
import { useQuery } from '@tanstack/react-query';
import { Outlet, useLocation, useNavigate } from 'react-router-dom';
import { api, session } from '../api/client';
import { unwrap } from '../api/query';
import { authHref } from '../auth/redirect';
import { useLoginPrompt, useSession } from '../auth/useSession';
import { guestShortId } from '../lib/anonId';
import { NOTIFICATIONS_KEY, NOTIFICATIONS_PAGE_SIZE, isUnread } from '../lib/notifications';
import { routes } from '../routes';

/**
 * Top navigation. Login-only targets open the login prompt for a guest instead of navigating (「发起核实」:
 * trigger `create_claim`). Search lives on the home page (prototype `Home.dc.html`), so it has no item.
 */
const NAV = ['/', '/claims/new', '/bounties', '/bounties/new'] as const;

/**
 * FR-AC-5 red dot: an unread notification among the newest page. `listNotifications` has no unread count
 * (CI-C-016 (5)), so an unread one further down shows no dot. Reading or marking on the notification page refreshes
 * it (same key prefix). Signed-in users only: a guest never sees a dot (FR-AC-8).
 */
function useUnreadDot(enabled: boolean): boolean {
  const q = useQuery({
    queryKey: [...NOTIFICATIONS_KEY, 'dot'],
    queryFn: () =>
      unwrap(
        api.GET('/api/v1/notifications', {
          params: { query: { page: 1, page_size: NOTIFICATIONS_PAGE_SIZE } },
        }),
      ),
    enabled,
    refetchInterval: 60_000,
  });
  return enabled && (q.data?.items.some(isUnread) ?? false);
}

function UserEntry() {
  const state = useSession();
  const prompt = useLoginPrompt();
  const navigate = useNavigate();
  const loc = useLocation();
  const back = `${loc.pathname}${loc.search}`;
  const dot = useUnreadDot(state.status === 'user');

  if (state.status === 'loading') return <Spin size="small" />;

  if (state.status === 'guest') {
    // FR-AC-8: 「访客」 + the first 6 characters of anon_id, with the same login prompt; no points, reputation
    // or red dot.
    return (
      <Space>
        <Button type="text" onClick={() => prompt('profile')} data-testid="guest-entry">
          访客 {guestShortId()}
        </Button>
        <Button type="link" onClick={() => navigate(authHref('login', back))}>
          登录
        </Button>
        <Button type="primary" onClick={() => navigate(authHref('register', back))}>
          注册
        </Button>
      </Space>
    );
  }

  return (
    <Dropdown
      menu={{
        items: [
          { key: '/wallet', label: '钱包' },
          {
            key: '/notifications',
            label: (
              <Badge dot={dot} offset={[6, 0]} data-testid="menu-notifications">
                通知
              </Badge>
            ),
          },
          { key: '/reviews', label: '我的评审' },
          { key: '/settings', label: '设置' },
          { key: '/certifications/new', label: '认证申请' },
          { type: 'divider' },
          { key: 'logout', label: '退出登录' },
        ],
        onClick: ({ key }) => {
          if (key === 'logout') {
            void session.logout().then(() => navigate('/'));
          } else navigate(key);
        },
      }}
    >
      <Button type="text" data-testid="user-entry">
        <Badge dot={dot} offset={[4, 0]} data-testid={dot ? 'unread-dot' : undefined}>
          {state.user.nickname}
        </Badge>
      </Button>
    </Dropdown>
  );
}

export function AppLayout() {
  const navigate = useNavigate();
  const loc = useLocation();
  const { status } = useSession();
  const prompt = useLoginPrompt();

  const items = NAV.map((path) => {
    const r = routes.find((x) => x.path === path)!;
    return { key: path, label: r.title };
  });
  const selected = NAV.find((p) => loc.pathname === p);

  return (
    <Layout style={{ minHeight: '100vh' }}>
      <Layout.Header style={{ display: 'flex', alignItems: 'center', gap: 16, background: '#fff' }}>
        <Typography.Title
          level={4}
          style={{ margin: 0, whiteSpace: 'nowrap', cursor: 'pointer' }}
          onClick={() => navigate('/')}
        >
          有据 YourTrust
        </Typography.Title>
        <Menu
          mode="horizontal"
          items={items}
          selectedKeys={selected ? [selected] : []}
          style={{ flex: 1, minWidth: 0, borderBottom: 'none' }}
          onClick={({ key }) => {
            const r = routes.find((x) => x.path === key);
            if (r?.access === 'user' && status !== 'user') prompt(r.trigger ?? 'other');
            else navigate(key);
          }}
        />
        <UserEntry />
      </Layout.Header>
      <Layout.Content style={{ padding: 24, maxWidth: 1200, width: '100%', margin: '0 auto' }}>
        <Suspense fallback={<Spin />}>
          <Outlet />
        </Suspense>
      </Layout.Content>
    </Layout>
  );
}
