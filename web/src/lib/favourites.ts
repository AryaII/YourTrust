import type { components } from '../api/schema';

export type FavouriteRow = components['schemas']['FavouritePage']['items'][number];
export type FavouriteTarget = FavouriteRow['target_type'];

/** Query key prefix of 我的收藏 (FR-CL-7); the user id is part of the key, so another account never sees a cached page. */
export const FAVOURITES_KEY = ['favourites'] as const;
export const favouritesKey = (userId: string, page: number) => [...FAVOURITES_KEY, userId, page] as const;

/** The note next to the button after a save (prototype `Claim.dc.html` and `Detail.dc.html`). */
export const FAV_NOTE: Record<FavouriteTarget, string> = {
  claim: '已收藏，可在个人主页查看进展',
  bounty: '已收藏，可在个人主页查看进度',
};

export const FAV_EMPTY: Record<FavouriteTarget, string> = {
  claim: '还没有收藏的说法',
  bounty: '还没有收藏的悬赏',
};

/** A row without `title` (a server older than CI-B-023 (4)): the link reads as the kind of target. */
export const FAV_UNTITLED: Record<FavouriteTarget, string> = {
  claim: '（未取到标题的说法）',
  bounty: '（未取到标题的悬赏）',
};

export const favouriteHref = (r: Pick<FavouriteRow, 'target_type' | 'target_id'>) =>
  r.target_type === 'claim' ? `/claims/${r.target_id}` : `/bounties/${r.target_id}`;
