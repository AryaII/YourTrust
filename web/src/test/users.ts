import type { components } from '../api/schema';

/** The signed-in user of tests and screenshots, shaped like the contract's `User`. Imports nothing from vitest. */
export const USER = {
  id: '01HZ8K3M5Q7R9T1V3X5Z7B9D2F',
  nickname: '小明',
  email_masked: 'x***@example.com',
  phone_masked: null,
  kind: 'human' as const,
  is_reviewer: false,
  is_arbitrator: false,
  reputation: [] as components['schemas']['Reputation'][],
  certifications: [],
  created_at: '2026-12-17T09:30:00Z',
};

export function tokenPair(n: number, user = USER) {
  return {
    access_token: `access-${n}`, // gitleaks:allow
    refresh_token: `refresh-${n}`, // gitleaks:allow
    expires_in: 900,
    user,
  };
}

/**
 * A signed-in user as a reload finds it (CI-O-012 (2)): the marker `yt.session_user` in local storage, while the
 * refresh token is a cookie the page cannot see. The test's refresh handler plays the cookie.
 */
export function rememberSession(user: { id: string } = USER): void {
  localStorage.setItem('yt.session_user', user.id);
}
