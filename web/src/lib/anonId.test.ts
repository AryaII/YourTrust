import { beforeEach, describe, expect, it } from 'vitest';
import { ANON_ID_KEY, getAnonId, isUuidV4, resetAnonId } from './anonId';

describe('anonId', () => {
  beforeEach(() => localStorage.clear());

  it('creates a UUID v4 once and keeps it', () => {
    const a = getAnonId();
    expect(isUuidV4(a)).toBe(true);
    expect(getAnonId()).toBe(a);
    expect(localStorage.getItem(ANON_ID_KEY)).toBe(a);
  });

  it('repairs a malformed stored value', () => {
    localStorage.setItem(ANON_ID_KEY, 'not-a-uuid');
    expect(isUuidV4(getAnonId())).toBe(true);
  });

  it('reset gives a different id', () => {
    const a = getAnonId();
    const b = resetAnonId();
    expect(b).not.toBe(a);
    expect(isUuidV4(b)).toBe(true);
    expect(getAnonId()).toBe(b);
  });

  it('rejects non-v4 UUIDs', () => {
    expect(isUuidV4('01HZ8K3M5Q7R9T1V3X5Z7B9D2F')).toBe(false);
    expect(isUuidV4('123e4567-e89b-12d3-a456-426614174000')).toBe(false);
  });
});
