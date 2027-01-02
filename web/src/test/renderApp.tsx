/* eslint-disable react-refresh/only-export-components -- test helper, never hot-reloaded */
import { render } from '@testing-library/react';
import { MemoryRouter, useLocation, useNavigate } from 'react-router-dom';
import { vi } from 'vitest';
import { AppRoutes, Providers } from '../App';
import { session } from '../api/client';
import { adminSession } from '../admin/client';
import { routerFuture } from '../routes';
import { seedAnonId } from './anon';

/** Current router location, for assertions (`screen.getByTestId('location')`). */
function LocationProbe() {
  const loc = useLocation();
  const navigate = useNavigate();
  return (
    <>
      <div data-testid="location">{`${loc.pathname}${loc.search}`}</div>
      {/* The browser's Back button, for MemoryRouter. */}
      <button type="button" data-testid="history-back" hidden onClick={() => navigate(-1)} />
    </>
  );
}

/** Fresh session and storage, then the whole site at `path`. */
export function renderApp(path: string) {
  return render(
    <Providers>
      <MemoryRouter initialEntries={[path]} future={routerFuture}>
        <AppRoutes />
        <LocationProbe />
      </MemoryRouter>
    </Providers>,
  );
}

export function resetAll() {
  vi.unstubAllGlobals();
  localStorage.clear();
  sessionStorage.clear();
  seedAnonId();
  session.resetForTests();
  adminSession.resetForTests();
}
