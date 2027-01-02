import { render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { AppRoutes, Providers } from './App';
import { routerFuture, routes } from './routes';
import { mockFetch } from './test/fetchMock';

afterEach(() => vi.unstubAllGlobals());

function at(path: string) {
  return render(
    <Providers>
      <MemoryRouter initialEntries={[path]} future={routerFuture}>
        <AppRoutes />
      </MemoryRouter>
    </Providers>,
  );
}

describe('routing skeleton', () => {
  it('has unique paths and names', () => {
    expect(new Set(routes.map((r) => r.path)).size).toBe(routes.length);
    expect(new Set(routes.map((r) => r.name)).size).toBe(routes.length);
  });

  it('renders the hot list at /', async () => {
    at('/');
    expect(await screen.findByText('查一查，这件事核实了吗')).toBeInTheDocument();
  });

  it('renders a parameterised route', async () => {
    mockFetch({});
    at('/claims/01HZ8K3M5Q7R9T1V3X5Z7B9D2F');
    expect(await screen.findByText('说法不存在')).toBeInTheDocument();
  });

  it('an admin route sends a guest to the admin login', async () => {
    localStorage.removeItem('yt.admin_session');
    at('/admin/tickets');
    expect(await screen.findByText('有据 · 后台登录')).toBeInTheDocument();
  });

  it('renders 404 for unknown paths', async () => {
    at('/no/such/page');
    expect(await screen.findByText('页面不存在')).toBeInTheDocument();
  });
});
