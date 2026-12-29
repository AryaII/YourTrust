import type { components } from '../api/schema';
import { formatTime } from './time';

type ShopItem = components['schemas']['ShopItem'];
type ShopOrder = components['schemas']['ShopOrder'];

/** 积分商城 (FR-AC-4): words and helpers of the shop panel (`components/shop/ShopPanel.tsx`). */

/** The line under the balance (prototype `Profile.dc.html`, tab 积分商城). */
export const SHOP_RULE_TEXT = '兑换只花积分。核实信誉分不能兑换，也不能购买。';
/** Every item is unlimited (FR-AC-4: 虚拟商品，不限量); the prototype prints it where a stock would be. */
export const UNLIMITED_TEXT = '不限量';
/** After a 5xx or a lost connection the order may exist: the next press reuses the key (conventions §6). */
export const SHOP_UNKNOWN = '结果未知，再按一次「兑换」不会重复扣分';
export const ORDERS_PAGE_SIZE = 20;
/** A row whose `item_name` is absent (older server) and whose item is no longer listed. */
const UNKNOWN_ITEM = '商品';
const MINUS = '\u2212';
const WIDE_SPACE = '\u3000';

export const shopItemsKey = ['shop', 'items'] as const;
/** The user id is in the key, so another account never sees a cached page of the previous one. */
export const shopOrdersKey = (userId: string, page: number) => ['shop', 'orders', userId, page] as const;

/** One row of 兑换记录: the time (Beijing), 兑换「name」, the price as a debit. */
export function orderLine(o: ShopOrder, items: readonly ShopItem[] | undefined): string {
  const name = o.item_name ?? items?.find((i) => i.id === o.item_id)?.name ?? UNKNOWN_ITEM;
  return `${formatTime(o.created_at)}${WIDE_SPACE}兑换「${name}」${WIDE_SPACE}${MINUS}${o.price}`;
}
