import { useEffect, useSyncExternalStore } from 'react';
import { makeClient } from '../api/client';
import { AdminSession, type AdminSessionState } from './adminSession';

const BASE_URL = import.meta.env.VITE_API_BASE_URL ?? '';

/** The admin console's session (aud=admin), never shared with the website's. */
export const adminSession = new AdminSession({ baseUrl: BASE_URL });

/** The client of every admin page: admin access token, refresh on 401 UNAUTHENTICATED, cookie mode for auth calls. */
export const adminApi = makeClient(BASE_URL, adminSession.fetch);

export function useAdminSession(): AdminSessionState {
  return useSyncExternalStore(adminSession.subscribe, adminSession.getState);
}

/** Restores the admin session on load and follows a sign-in or logout in another tab. */
export function useAdminSessionInit(): void {
  useEffect(() => {
    void adminSession.init();
    const onStorage = (e: StorageEvent) => adminSession.syncFromStorage(e.key);
    window.addEventListener('storage', onStorage);
    return () => window.removeEventListener('storage', onStorage);
  }, []);
}
