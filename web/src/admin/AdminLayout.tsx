import { useEffect, useRef } from 'react';
import { Button, Layout, Menu, Result, Space, Spin, Tag, Typography } from 'antd';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Navigate, Outlet, useLocation, useNavigate } from 'react-router-dom';
import { adminApi, adminSession, useAdminSession, useAdminSessionInit } from './client';
import { ADMIN_PAGES, adminMenu, menuKeyOf, ROLE_LABEL } from './menu';

/**
 * Every console page except the login page (CI-A-038): the default Ant Design admin layout — a sider with the menu
 * from `AdminMe.menus`, a header with the admin and 退出登录, the page in the content area. A guest goes to
 * `/admin/login?redirect=<page>`. `adminMe` is read on entry so the menu follows role changes (roles are read from
 * the database on every request, CI-A-035 (3)); a 403 there means no admin role is left and signs the admin out.
 */
export function AdminLayout() {
  useAdminSessionInit();
  const state = useAdminSession();
  const location = useLocation();
  const navigate = useNavigate();
  const qc = useQueryClient();
  const adminId = state.status === 'admin' ? state.admin.id : null;

  const me = useQuery({
    queryKey: ['admin', 'me', adminId],
    enabled: adminId !== null,
    retry: false,
    queryFn: async () => {
      const { data, response } = await adminApi.GET('/admin/api/v1/me');
      if (data) return data;
      throw Object.assign(new Error('adminMe'), { status: response.status });
    },
  });

  useEffect(() => {
    if (me.data) adminSession.updateAdmin(me.data);
  }, [me.data]);

  useEffect(() => {
    // 403: no admin role left. A 401 is not handled here: a refused refresh already signed the session out, and a
    // transient one (503, 429, network) keeps the cookie, so the menu of the last answer stays (review finding 1).
    const status = (me.error as { status?: number } | null)?.status;
    if (status === 403) adminSession.signOut('forbidden');
  }, [me.error]);

  const lastAdmin = useRef<string | null>(adminId);
  useEffect(() => {
    // No data of one admin is left for the next one: a logout, or a switch to another admin in another tab.
    if (lastAdmin.current !== adminId) {
      // Everything under ['admin'] except the new admin's own adminMe, which is already being read.
      qc.removeQueries({
        queryKey: ['admin'],
        predicate: (q) => !(q.queryKey[1] === 'me' && q.queryKey[2] === adminId && adminId !== null),
      });
    }
    lastAdmin.current = adminId;
  }, [adminId, qc]);

  if (state.status === 'loading') {
    return (
      <div style={{ padding: 48, textAlign: 'center' }} data-testid="admin-loading">
        <Spin />
      </div>
    );
  }
  if (state.status === 'guest') {
    const back = `${location.pathname}${location.search}`;
    const to = back === '/admin' ? '/admin/login' : `/admin/login?redirect=${encodeURIComponent(back)}`;
    return <Navigate to={to} replace />;
  }

  const { admin } = state;
  const items = adminMenu(admin.menus);
  const current = menuKeyOf(location.pathname);
  // An unknown path falls through to 404; a known page outside the admin's menus is 403.
  const known = ADMIN_PAGES.some((p) => p.key === current);
  const allowed = !known || items.some((i) => i.key === current);

  return (
    <Layout style={{ minHeight: '100vh' }} data-testid="admin-layout">
      <Layout.Sider breakpoint="lg" collapsedWidth={0} theme="light" width={200}>
        <div style={{ padding: '16px 24px', fontWeight: 600 }}>有据 · 后台</div>
        <Menu
          mode="inline"
          data-testid="admin-menu"
          selectedKeys={current ? [current] : []}
          items={items.map((i) => ({ key: i.key, label: i.title }))}
          onClick={({ key }) => {
            const item = items.find((i) => i.key === key);
            if (item) navigate(item.path);
          }}
        />
      </Layout.Sider>
      <Layout>
        <Layout.Header
          style={{ background: '#fff', display: 'flex', justifyContent: 'flex-end', alignItems: 'center' }}
        >
          <Space data-testid="admin-header">
            <Typography.Text>{admin.nickname}</Typography.Text>
            {admin.roles.map((r) => (
              <Tag key={r}>{ROLE_LABEL[r] ?? r}</Tag>
            ))}
            <Button data-testid="admin-logout" onClick={() => void adminSession.logout()}>
              退出登录
            </Button>
          </Space>
        </Layout.Header>
        <Layout.Content style={{ margin: 24 }}>
          {allowed ? (
            <Outlet />
          ) : (
            <div data-testid="admin-no-access">
              <Result status="403" title="没有权限" subTitle="你的角色不能使用这个页面" />
            </div>
          )}
        </Layout.Content>
      </Layout>
    </Layout>
  );
}

/** Route `/admin`: the first page of the menu, or a note when the account has none. */
export function AdminHome() {
  const state = useAdminSession();
  if (state.status !== 'admin') return null;
  const first = adminMenu(state.admin.menus)[0];
  if (first) return <Navigate to={first.path} replace />;
  return (
    <div data-testid="admin-empty">
      <Result status="info" title="暂无可用的后台页面" subTitle="请联系超管分配角色" />
    </div>
  );
}
