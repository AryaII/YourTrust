import type { components } from '../api/schema';

type TicketView = components['schemas']['TicketView'];

export const TICKET_ID = '01HZ8K3M5Q7R9T1V3X5Z7B9T01';

/** A ticket as `TicketView` has it; `n` makes the id unique. */
export function ticket(n: number, over: Partial<TicketView> = {}): TicketView {
  return {
    id: `01HZ8K3M5Q7R9T1V3X5Z7B9T${String(n).padStart(2, '0')}`,
    kind: 'report',
    stage: 'submitted',
    status: 'pending',
    summary: `举报：观点 ${n}`,
    result: null,
    created_at: '2026-12-21T09:00:00Z',
    due_at: '2026-12-23T09:00:00Z',
    can_appeal: false,
    ...over,
  };
}

export function ticketPage(items: TicketView[], p = 1, hasMore = false) {
  return { items, page: p, page_size: 20, total: null, has_more: hasMore };
}
