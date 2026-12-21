import { useEffect, useRef } from 'react';
import { App } from 'antd';
import { useQueryClient } from '@tanstack/react-query';
import { session } from '../api/client';
import { FALLBACK_MESSAGE } from '../api/errors';
import { useSession } from './useSession';

/**
 * Connects the session to the page: restores it on load, follows logout in other tabs, tells the user why
 * they were signed out, and drops cached server data when the user changes (no data of one account is shown
 * to the next one or to a guest).
 */
export function AuthBridge() {
  const { message } = App.useApp();
  const queryClient = useQueryClient();
  const state = useSession();
  const userId = state.status === 'user' ? state.user.id : null;
  const lastUser = useRef<string | null | undefined>(undefined);

  useEffect(() => {
    void session.init();
    const onStorage = (e: StorageEvent) => session.syncFromStorage(e.key);
    window.addEventListener('storage', onStorage);
    const off = session.onEvent((e) => {
      if (e.type !== 'signed-out') return;
      if (e.reason === 'banned') void message.error(FALLBACK_MESSAGE.ACCOUNT_BANNED);
      if (e.reason === 'expired') void message.warning(FALLBACK_MESSAGE.UNAUTHENTICATED);
      if (e.reason === 'other-tab') void message.info('你已在其他页面退出登录');
    });
    return () => {
      window.removeEventListener('storage', onStorage);
      off();
    };
  }, [message]);

  useEffect(() => {
    if (state.status === 'loading') return;
    if (lastUser.current !== undefined && lastUser.current !== userId) void queryClient.resetQueries();
    lastUser.current = userId;
  }, [state.status, userId, queryClient]);

  return null;
}
