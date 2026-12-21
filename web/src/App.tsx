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

export function Providers({ children }: { children: ReactNode }) {
  const [queryClient] = useState(
    () => new QueryClient({ defaultOptions: { queries: { retry: 1, staleTime: 30_000 } } }),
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
          {/* The admin console has its own login (aud=admin, 2FA) and layout; it comes in a later PR. */}
          {admin.map((r) => (
            <Route key={r.name} path={r.path} element={<r.component />} />
          ))}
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
