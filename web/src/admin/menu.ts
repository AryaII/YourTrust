import { routes } from '../routes';

/**
 * The console's navigation from `AdminMe.menus` (CI-A-038: the default Ant Design admin layout, menu from the
 * answer). The contract does not list the values of `menus` (CI-C-022): the console reads each value as the key of a
 * page, the first path segment after `/admin/` (`tickets`, `content`, `approvals`, `arbitrations`, `users`, `ledger`,
 * `config`, `ai`, `audit-logs`). Unknown values are ignored. Hiding a page is cosmetic: the server checks every call.
 */
export interface AdminMenuItem {
  key: string;
  path: string;
  title: string;
}

/** `/admin/tickets/01H…` → `tickets`; `/admin`, `/admin/login` → null. */
export function menuKeyOf(pathname: string): string | null {
  const m = /^\/admin\/([^/]+)/.exec(pathname);
  if (!m || m[1] === 'login') return null;
  return m[1]!;
}

/** Every page the menu can show, in the order of `routes`: admin routes without a path parameter. */
export const ADMIN_PAGES: AdminMenuItem[] = routes
  .filter((r) => r.area === 'admin' && !r.path.includes(':') && menuKeyOf(r.path) !== null)
  .map((r) => ({ key: menuKeyOf(r.path)!, path: r.path, title: r.title }));

export function adminMenu(menus: readonly string[]): AdminMenuItem[] {
  const allowed = new Set(menus);
  return ADMIN_PAGES.filter((p) => allowed.has(p.key));
}

/** Where to go after sign-in: only a console page (never the login page or another site). */
export function safeAdminRedirect(raw: string | null | undefined): string {
  // eslint-disable-next-line no-control-regex
  if (!raw || !/^\/admin(\/|$)/.test(raw) || /[\u0000-\u001f\u007f\\]/.test(raw)) return '/admin';
  if (menuKeyOf(raw) === null && (raw.split(/[?#]/)[0] ?? '') !== '/admin') return '/admin';
  return raw;
}

export const ROLE_LABEL: Record<string, string> = {
  superadmin: '超管',
  moderator: '审核员',
  finance: '财务',
  ops: '运营',
};
