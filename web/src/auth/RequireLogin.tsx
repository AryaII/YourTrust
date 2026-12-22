import type { ReactNode } from 'react';
import { Spin } from 'antd';
import type { LoginTrigger } from '../lib/telemetry';
import { LoginGate } from './LoginPrompt';
import { useSession } from './useSession';

/**
 * Route guard for login-only pages (FR-AC-8). A guest sees the login prompt instead of the page, and the page
 * sends no request. While a stored session is being restored the guard waits, so a signed-in user who reloads
 * does not flash the guest view.
 */
export function RequireLogin({ trigger, children }: { trigger: LoginTrigger; children: ReactNode }) {
  const { status } = useSession();
  if (status === 'loading') return <Spin style={{ display: 'block', margin: '48px auto' }} />;
  if (status === 'guest') return <LoginGate trigger={trigger} />;
  return <>{children}</>;
}
