import type { Page } from '@playwright/test';
import { describe, expect, it } from 'vitest';
import { describePage, expectOnPage, pathShape } from './support';

/**
 * The parts of the failure description that need no browser (owner brief 2027-01-01, item 1). The browser parts run
 * on the host with the specs.
 */
describe('e2e page description', () => {
  it('pathShape replaces ULIDs and numbers and drops the query', () => {
    expect(pathShape('https://localhost:8443/api/v1/bounties/01JF000000000000000000000A/ratings?x=1')).toBe(
      '/api/v1/bounties/:id/ratings',
    );
    expect(pathShape('https://localhost:8443/claims/01JF000000000000000000000B')).toBe('/claims/:id');
    expect(pathShape('https://localhost:8443/?q=some+keyword')).toBe('/');
    expect(pathShape('https://localhost:8443/api/v1/notifications/42')).toBe('/api/v1/notifications/:n');
    expect(pathShape('about:blank')).toBe('blank');
    expect(pathShape('not a url')).toBe('(not a URL)');
  });

  // A page whose every probe fails (closed, crashed): the description says so and never throws.
  const broken = (() => {
    const fail = () => Promise.reject(new Error('Target page, context or browser has been closed'));
    const locator = {
      first: () => locator,
      nth: () => locator,
      isVisible: fail,
      count: fail,
      innerText: fail,
    };
    return {
      url: () => 'https://localhost:8443/bounties/01JF000000000000000000000A?tab=x',
      getByTestId: () => locator,
      context: () => ({ cookies: fail }),
      evaluate: fail,
    } as unknown as Page;
  })();

  it('describePage of a page that cannot be read says what it could not read', async () => {
    const d = await describePage(broken);
    expect(d).toContain('url /bounties/:id');
    expect(d).not.toContain('tab=x');
    expect(d).toContain('header unknown (Target page, context or browser has been closed)');
    expect(d).toContain('query-error unknown');
    expect(d).toContain('failed API requests: not watched');
    expect(d).toContain('yt_rt cookie unknown');
    expect(d).toContain('page not readable');
  });

  it('expectOnPage keeps the assertion message and adds what the page showed', async () => {
    const check = () => Promise.reject(new Error('expect(locator).toHaveText(expected) failed'));
    const err = await expectOnPage(broken, check).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(Error);
    const message = (err as Error).message;
    expect(message.startsWith('expect(locator).toHaveText(expected) failed')).toBe(true);
    expect(message).toContain('What the page showed: url /bounties/:id');
    expect((err as Error).cause).toBeInstanceOf(Error);
  });

  it('expectOnPage passes through when the check holds', async () => {
    await expect(expectOnPage(broken, () => Promise.resolve())).resolves.toBeUndefined();
  });
});
