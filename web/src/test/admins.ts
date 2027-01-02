import type { components } from '../api/schema';

/** The signed-in admin of tests (contract `AdminMe`). Imports nothing from vitest. */
export const ADMIN: components['schemas']['AdminMe'] = {
  id: '01HZ8K3M5Q7R9T1V3X5Z7B9A1A',
  nickname: '值班审核',
  roles: ['moderator'],
  menus: ['tickets', 'content', 'arbitrations'],
  permissions: [],
};

export function adminTokenPair(n: number, admin = ADMIN): components['schemas']['AdminTokenPair'] {
  return {
    access_token: `admin-access-${n}`, // gitleaks:allow
    refresh_token: '',
    expires_in: 900,
    device_token: '',
    admin,
  };
}

/** A signed-in admin as a reload finds it: the marker only; the refresh token is a cookie the page cannot see. */
export function rememberAdmin(admin: { id: string } = ADMIN): void {
  localStorage.setItem('yt.admin_session', admin.id);
}
