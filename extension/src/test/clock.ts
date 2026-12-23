import { act } from '@testing-library/react';
import { vi } from 'vitest';

/**
 * Tests of the 3-second lookup limit (E13) and the 1-second settings wait drive the clock instead of sleeping
 * (the same approach as web/src/pages/wallet.test.tsx). Timers still run with real time (shouldAdvanceTime), so
 * Testing Library's findBy* keep polling, and `tick` jumps ahead at once. `performance` is faked because the panel
 * measures the time already spent with performance.now(). Call it before `render`; restore with
 * `vi.useRealTimers()` in afterEach.
 */
export function fakeClock(): (ms: number) => Promise<void> {
  vi.useFakeTimers({
    shouldAdvanceTime: true,
    toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date', 'performance'],
  });
  // Inside act, so the state updates the timers cause are flushed like any other event (no act warnings).
  return async (ms: number) => {
    await act(() => vi.advanceTimersByTimeAsync(Math.max(0, ms)));
  };
}
