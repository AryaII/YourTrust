import { describe, expect, it } from 'vitest';
import { titleError } from './claimRules';

describe('FR-CL-2 titleError counts as the server does', () => {
  it('counts characters after trimming: a surrogate pair is one character', () => {
    expect(titleError('😀😀😀😀')).toBe('标题需要 5 到 120 个字');
    expect(titleError('😀😀😀😀😀')).toBeNull();
    expect(titleError('   喝咖啡  ')).toBe('标题需要 5 到 120 个字');
    expect(titleError('  喝咖啡伤骨  ')).toBeNull();
  });

  it('120 emoji pass (240 UTF-16 units); 121 do not', () => {
    expect(titleError('😀'.repeat(120))).toBeNull();
    expect(titleError('😀'.repeat(121))).toBe('标题需要 5 到 120 个字');
  });

  it('an empty or blank title asks for one', () => {
    expect(titleError('   ')).toBe('请填写说法标题');
  });
});
