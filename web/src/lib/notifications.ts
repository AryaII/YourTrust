import type { components } from '../api/schema';

export type Notification = components['schemas']['Notification'];

/** Query key of the notification list; the header's red dot reads the first page of the same list. */
export const NOTIFICATIONS_KEY = ['notifications'] as const;
export const NOTIFICATIONS_PAGE_SIZE = 20;

/**
 * The contract gives `Notification.type` as a free string (`^[a-z_.]{1,48}$`, `notification.requested`) and
 * `payload` as an untyped object (CI-C-016 (4)). Until the types are listed, a row shows only the module the type
 * starts with, as a category; nothing is read from `payload`.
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
