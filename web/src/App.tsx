import { Suspense, useState } from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { App as AntApp, ConfigProvider, Spin } from 'antd';
import zhCN from 'antd/locale/zh_CN';
import { BrowserRouter, Route, Routes } from 'react-router-dom';
import type { ReactNode } from 'react';
import { routerFuture, routes } from './routes';
import { theme } from './theme';
import NotFoundPage from './pages/NotFoundPage';
import { AppLayout } from './components/AppLayout';
import { AuthBridge } from './auth/AuthBridge';
import { LoginPromptProvider } from './auth/LoginPrompt';
import { RequireLogin } from './auth/RequireLogin';
import { AdminHome, AdminLayout } from './admin/AdminLayout';

/**
 * Queries retry once, but never a 4xx: a 401 LOGIN_REQUIRED or 404 will not change on retry, and a retried 401
 * would record a second login_prompted. Query functions throw the `UiError` from `toUiError` (has `status`).
 */
function retryOnce(failures: number, error: unknown): boolean {
  const status = (error as { status?: unknown } | null)?.status;
  if (typeof status === 'number' && status >= 400 && status < 500) return false;
  return failures < 1;
}

export function Providers({ children }: { children: ReactNode }) {
  const [queryClient] = useState(
    () =>
      new QueryClient({
        defaultOptions: { queries: { retry: retryOnce, staleTime: 30_000 } },
      }),
  );
  return (
    <ConfigProvider theme={theme} locale={zhCN}>
      <AntApp>
        <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
      </AntApp>
    </ConfigProvider>
  );
}

/** Must be rendered inside a router (BrowserRouter in the app, MemoryRouter in tests). */
export function AppRoutes() {
  const site = routes.filter((r) => r.area === 'site');
  const admin = routes.filter((r) => r.area === 'admin');
  return (
    <LoginPromptProvider>
      <AuthBridge />
      <Suspense fallback={<Spin />}>
        <Routes>
          <Route element={<AppLayout />}>
            {site.map((r) => (
              <Route
                key={r.name}
                path={r.path}
                element={
                  r.access === 'user' ? (
                    <RequireLogin trigger={r.trigger ?? 'other'}>
                      <r.component />
                    </RequireLogin>
                  ) : (
                    <r.component />
                  )
                }
              />
            ))}
            <Route path="*" element={<NotFoundPage />} />
          </Route>
          {/* The admin console: its own session (aud=admin), two-step login and layout (CI-A-035, CI-A-038). */}
          {admin
            .filter((r) => r.name === 'AdminLoginPage')
            .map((r) => (
              <Route key={r.name} path={r.path} element={<r.component />} />
            ))}
          <Route element={<AdminLayout />}>
            <Route path="/admin" element={<AdminHome />} />
            {admin
              .filter((r) => r.name !== 'AdminLoginPage')
              .map((r) => (
                <Route key={r.name} path={r.path} element={<r.component />} />
              ))}
            <Route path="/admin/*" element={<NotFoundPage />} />
          </Route>
        </Routes>
      </Suspense>
    </LoginPromptProvider>
  );
}

export default function App() {
  return (
    <Providers>
      <BrowserRouter future={routerFuture}>
        <AppRoutes />
      </BrowserRouter>
    </Providers>
  );
}
