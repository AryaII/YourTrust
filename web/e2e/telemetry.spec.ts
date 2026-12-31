import { expect, test } from '@playwright/test';
import { needsBackend, runToken } from './support';

interface SentEvent {
  event_id: string;
  event_name: string;
  client: string;
  anon_id?: string;
  user_id?: string;
  props: Record<string, unknown>;
}

/** The `search_submitted` event of a `postEvents` body, if the body has one. */
function searchEvent(body: unknown): SentEvent | undefined {
  const events = (body as { events?: SentEvent[] } | null)?.events;
  return Array.isArray(events) ? events.find((e) => e.event_name === 'search_submitted') : undefined;
}

/**
 * Telemetry path (NFR-EVT, spec 12.2 `search_submitted`, events/schemas/telemetry.v1.json): a visitor searches from
 * the home page; the page sends the batch to `POST /api/v1/events` and the server answers 202 with the event accepted
 * and nothing dropped (an event that breaks the schema, or that could not be handed to Kafka, is counted in `dropped`).
 * The body holds the keyword's length and the result count, never the keyword (12.4), and a guest's `anon_id`.
 * Whether the row reaches `telemetry_events` is checked by the owner on the host: the test's annotation `event_id`
 * gives the id to look for.
 */
test.describe('埋点：访客搜索一次，事件批次发出并被服务器接收', () => {
  needsBackend();

  test('访客在首页搜索，页面把 search_submitted 发到 /api/v1/events，服务器回 202 且没有丢弃', async ({
    page,
  }) => {
    // Letters only, unique to the run: usually no claim matches it (the count is checked as an integer ≥ 0).
    const keyword = `maidian${runToken()}`;

    await test.step('访客打开首页', async () => {
      await page.goto('/');
      await expect(page.getByTestId('guest-entry')).toBeVisible();
    });

    const sent = await test.step('在搜索框输入一个词，按回车；看到搜索结果（没有匹配）', async () => {
      const answer = page.waitForResponse(
        (r) =>
          r.request().method() === 'POST' &&
          new URL(r.url()).pathname === '/api/v1/events' &&
          searchEvent(r.request().postDataJSON()) !== undefined,
      );
      await page.getByLabel('按说法关键词搜索').fill(keyword);
      await page.getByLabel('按说法关键词搜索').press('Enter');
      // Usually 「没有找到…」; the database fallback of search (E36) may find a title with similar letters.
      await expect(
        page.getByRole('heading', { level: 2, name: /匹配到 \d+ 条说法|相关的说法/ }),
      ).toBeVisible();
      return answer;
    });

    await test.step('事件批次里有 search_submitted：关键词长度和结果数，没有关键词本身，带访客的 anon_id', async () => {
      const raw = sent.request().postData() ?? '';
      const event = searchEvent(sent.request().postDataJSON());
      expect(event, 'the batch has a search_submitted event').toBeDefined();
      test.info().annotations.push({ type: 'event_id', description: event!.event_id });
      expect(event!.client).toBe('web');
      expect(Object.keys(event!.props).sort()).toEqual(['keyword_length', 'result_count']);
      expect(event!.props.keyword_length).toBe(keyword.length);
      expect(Number.isInteger(event!.props.result_count)).toBe(true);
      expect(event!.props.result_count as number).toBeGreaterThanOrEqual(0);
      expect(event!.anon_id).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/);
      expect(event!.user_id).toBeUndefined();
      expect(raw, 'the keyword itself is never sent (spec 12.4)').not.toContain(keyword);
    });

    await test.step('服务器回 202：accepted ≥ 1，dropped = 0', async () => {
      expect(sent.status()).toBe(202);
      const body = (await sent.json()) as { accepted: number; dropped: number };
      expect(body.accepted).toBeGreaterThanOrEqual(1);
      expect(body.dropped).toBe(0);
    });
  });
});
