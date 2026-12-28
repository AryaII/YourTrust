import { Fragment, type ReactNode } from 'react';
import { Spin } from 'antd';
import type { LoginTrigger } from '../lib/telemetry';
import { LoginGate } from './LoginPrompt';
import { useSession } from './useSession';

/**
 * Route guard for login-only pages (FR-AC-8). A guest sees the login prompt instead of the page, and the page
 * sends no request. While a stored session is being restored the guard waits, so a signed-in user who reloads
 * does not flash the guest view. The page is keyed by the user: when another tab switches the account straight
 * from one user to another, the page mounts afresh, so no form, idempotency key or uploaded material of the
 * previous user is left for the next one (review of the 2026-12-28 batch, finding 2).
 */
export function RequireLogin({ trigger, children }: { trigger: LoginTrigger; children: ReactNode }) {
  const state = useSession();
  if (state.status === 'loading') return <Spin style={{ display: 'block', margin: '48px auto' }} />;
  if (state.status === 'guest') return <LoginGate trigger={trigger} />;
  return <Fragment key={state.user.id}>{children}</Fragment>;
}
