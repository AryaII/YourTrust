/**
 * Where to go after login or register (spec 13.3: "注册成功自动登录，并回到注册前的页面").
 * Only a same-site path is accepted, so `?redirect=` cannot send the user to another site (open redirect).
 */
const AUTH_PAGES = ['/login', '/register'];

export function safeRedirect(raw: string | null | undefined): string {
  if (!raw || !raw.startsWith('/') || raw.startsWith('//') || raw.startsWith('/\\')) return '/';
  // eslint-disable-next-line no-control-regex
  if (/[\u0000-\u001f\u007f]/.test(raw)) return '/';
  const path = raw.split(/[?#]/)[0] ?? '/';
  if (AUTH_PAGES.includes(path)) return '/';
  return raw;
}

/** `/login?redirect=<current page>` */
export function authHref(page: 'login' | 'register', back: string): string {
  const target = safeRedirect(back);
  return target === '/' ? `/${page}` : `/${page}?redirect=${encodeURIComponent(target)}`;
}
