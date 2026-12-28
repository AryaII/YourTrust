import { describe, expect, it } from 'vitest';
import { err, json, setup, tokenPair, type Call } from '../test/fakeApi';

const EVENTS = 'POST /api/v1/events';
const REFRESH = 'POST /api/v1/auth/refresh';
const sent = (calls: Call[]) => calls.filter((c) => c.path === '/api/v1/events');
const body = (c: Call) => (c.body as { events: Record<string, unknown>[] }).events;
const wait = () => new Promise((r) => setTimeout(r, 30));
const opened = { name: 'panel_opened', props: { domain_hash: '0123456789abcdef' } } as const;

describe('NFR-EVT postEvents 401 (CI-D-013 (7))', () => {
  it('a token the server refuses after the refresh: the batch is sent once more without it, unchanged', async () => {
    let refreshes = 0;
    const t = setup({
      signedIn: true,
      routes: {
        [REFRESH]: () =>
          ++refreshes === 1 ? json(200, tokenPair(2)) : err(401, 'UNAUTHENTICATED', '登录已过期'),
        [EVENTS]: (c) => (c.auth ? err(401, 'UNAUTHENTICATED', '登录已过期') : json(202, { accepted: 1 })),
      },
    });
    await t.deps.session.init();
    expect(t.deps.session.getState().status).toBe('user');
    t.deps.telemetry.track(opened);
    await expect.poll(() => sent(t.calls).filter((c) => !c.auth)).toHaveLength(1);
    await wait();
    const all = sent(t.calls);
    expect(all[0]!.auth).toBe('Bearer at2');
    const resent = all.filter((c) => !c.auth);
    expect(resent).toHaveLength(1);
    // same event_id and event_time (the server dedupes by them); no anon_id joins a signed-in event (12.4)
    expect(body(resent[0]!)).toEqual(body(all[0]!));
    expect(body(resent[0]!)[0]).not.toHaveProperty('anon_id');
  });

  it('a guest batch answered 401 is not sent again', async () => {
    const t = setup({ routes: { [EVENTS]: () => err(401, 'UNAUTHENTICATED', '') } });
    t.deps.telemetry.track(opened);
    await expect.poll(() => sent(t.calls)).toHaveLength(1);
    await wait();
    expect(sent(t.calls)).toHaveLength(1);
    expect(sent(t.calls)[0]!.auth).toBeNull();
  });

  it('a signed-in batch answered 429 is not sent again', async () => {
    const t = setup({ signedIn: true, routes: { [EVENTS]: () => err(429, 'RATE_LIMITED', '') } });
    t.deps.telemetry.track(opened);
    await expect.poll(() => sent(t.calls)).toHaveLength(1);
    await wait();
    expect(sent(t.calls)).toHaveLength(1);
    expect(sent(t.calls)[0]!.auth).toBe('Bearer at2');
  });
});
