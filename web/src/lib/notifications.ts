import type { components } from '../api/schema';

export type Notification = components['schemas']['Notification'];

/** Query key prefix of the notification lists (全部 and 未读 are two entries under it). */
export const NOTIFICATIONS_KEY = ['notifications'] as const;
export const NOTIFICATIONS_PAGE_SIZE = 20;

/**
 * A row without the server's `title` (written before CI-C-016) shows the module its type starts with, as a
 * category: 「悬赏通知」. Nothing is read from `payload`.
 */
const CATEGORY: Record<string, string> = {
  bounty: '悬赏',
  arbitration: '仲裁',
  review: '评审',
  claim: '说法',
  moderation: '审核',
  certification: '认证',
};

export function notificationCategory(type: string): string {
  const head = type.split('.')[0] ?? '';
  return Object.hasOwn(CATEGORY, head) ? CATEGORY[head]! : '系统';
}

export const isUnread = (n: Notification) => n.read_at === null;

/** The row's heading: the server's `title`, else the category label (CI-C-016 (4)). */
export function notificationTitle(n: Notification): string {
  return n.title?.trim() ? n.title : `${notificationCategory(n.type)}通知`;
}

const ULID = /^[0-9A-HJKMNP-TV-Z]{26}$/;

/**
 * Where a row leads (CI-C-016 (4)): `claim` → the claim, `bounty` → the bounty, `arbitration` → its page,
 * `review` → the review page (`/reviews`, which lists the panels; it takes no id), `certification` → the
 * certification page. An unknown kind or an id that is not a ULID leads nowhere.
 */
export function notificationHref(link: Notification['link']): string | null {
  if (!link || !ULID.test(link.id)) return null;
  switch (link.kind) {
    case 'claim':
      return `/claims/${link.id}`;
    case 'bounty':
      return `/bounties/${link.id}`;
    case 'arbitration':
      return `/arbitrations/${link.id}`;
    case 'review':
      return '/reviews';
    case 'certification':
      return '/certifications/new';
    default:
      return null;
  }
}
