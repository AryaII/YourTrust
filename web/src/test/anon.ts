import { ANON_ID_KEY } from '../lib/anonId';

/**
 * A fixed guest id for tests. The header shows 「访客」 + its first 6 characters; a random one (as in the app)
 * made whole-page assertions flaky: 「no '50' anywhere on the page」 failed whenever the random id contained
 * "50" (about 2 % of runs). The shown part, 「fedcba」, has no digit, so it can never match a number in a test.
 */
export const TEST_ANON_ID = 'fedcba00-0000-4000-8000-000000000000';

/** Stores the fixed guest id (before every test from setup.ts, and again by `resetAll` after it clears storage). */
export function seedAnonId() {
  localStorage.setItem(ANON_ID_KEY, TEST_ANON_ID);
}
