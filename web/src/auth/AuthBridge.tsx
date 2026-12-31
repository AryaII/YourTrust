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
    // Listen first: init itself can sign out (a refresh token left in storage by an older version) and says so.
    const off = session.onEvent((e) => {
      if (e.type !== 'signed-out') return;
      if (e.reason === 'banned') void message.error(FALLBACK_MESSAGE.ACCOUNT_BANNED);
      if (e.reason === 'expired') void message.warning(FALLBACK_MESSAGE.UNAUTHENTICATED);
      if (e.reason === 'other-tab') void message.info('你已在其他页面退出登录');
    });
    void session.init();
    const onStorage = (e: StorageEvent) => session.syncFromStorage(e.key);
    window.addEventListener('storage', onStorage);
    return () => {
      window.removeEventListener('storage', onStorage);
      off();
    };
  }, [message]);

  useEffect(() => {
    if (state.status === 'loading') return;
    if (lastUser.current !== undefined && lastUser.current !== userId) {
      // After the other effects of this commit: this bridge is an earlier sibling of the routes (App.tsx), so its
      // effect runs before the pages' effects,
      // and React Query switches a query off (`enabled: false` for a guest) only in the page's own effect. Reset
      // here directly and the own-user queries of the page still on screen (`getMe`, the arbitration probe) were
      // fetched again without a token: 401 LOGIN_REQUIRED opened the login prompt right after the user's own
      // logout (first host run of web/e2e, 2026-12-31).
      queueMicrotask(() => void queryClient.resetQueries());
    }
    lastUser.current = userId;
  }, [state.status, userId, queryClient]);

  return null;
}
