import { describe, expect, it } from 'vitest';
import { parseSeedFile } from './seedFile';

// The shape printed by printSeedLogins (server/cmd/worker/seed_reviewers.go); made-up values.
const PW1 = 'RvFakeFakeFak7e'; // gitleaks:allow
const PW2 = 'RvFakeFakeFak7f'; // gitleaks:allow
const PW3 = 'RvFakeFakeFak7g'; // gitleaks:allow
const OUTPUT = [
  '{"level":"INFO","msg":"worker starting"}',
  'seed-reviewers: 3 reviewers and arbitrators in domain technology (development only; passwords are new on every run)',
  'nickname           email                                         password         user_id                     reputation  reviews',
  `rv_technology_1    seed.reviewer1.technology@yourtrust.test      ${PW1}  01JF000000000000000000000A  85          5`,
  `rv_technology_2    seed.reviewer2.technology@yourtrust.test      ${PW2}  01JF000000000000000000000B  85          5`,
  `rv_technology_3    seed.reviewer3.technology@yourtrust.test      ${PW3}  01JF000000000000000000000C  85          5`,
  '',
].join('\n');

describe('e2e seed file (make seed-reviewers output, CI-O-011 (4))', () => {
  it('reads the domain and every user line', () => {
    const f = parseSeedFile(OUTPUT);
    expect(f.domain).toBe('technology');
    expect(f.users).toHaveLength(3);
    expect(f.users[0]).toEqual({
      id: '01JF000000000000000000000A',
      nickname: 'rv_technology_1',
      email: 'seed.reviewer1.technology@yourtrust.test',
      password: PW1,
    });
  });

  it('keeps only the last run when the file holds two', () => {
    const second = OUTPUT.replace(/technology/g, 'health');
    const f = parseSeedFile(OUTPUT + second);
    expect(f.domain).toBe('health');
    expect(f.users.map((u) => u.nickname)).toEqual(['rv_health_1', 'rv_health_2', 'rv_health_3']);
  });

  it('fails without the title line, and never quotes the file', () => {
    const noTitle = OUTPUT.split('\n').slice(2).join('\n');
    expect(() => parseSeedFile(noTitle)).toThrow(/not the output of make seed-reviewers/);
    try {
      parseSeedFile(noTitle);
    } catch (e) {
      expect(String(e)).not.toContain(PW1);
      expect(String(e)).not.toContain('rv_technology_1');
    }
  });

  it('fails when fewer users than needed are listed, and never quotes the file', () => {
    const two = OUTPUT.split('\n').slice(0, 5).join('\n');
    expect(() => parseSeedFile(two)).toThrow('lists 2 users, the spec needs at least 3');
    try {
      parseSeedFile(two);
    } catch (e) {
      expect(String(e)).not.toContain(PW1);
    }
  });

  it('ignores lines that are not user rows (wrong column count, no ULID)', () => {
    const noisy = OUTPUT.replace('rv_technology_3', 'rv_technology_3 extra').concat('a b c d e f\n');
    expect(parseSeedFile(noisy, 2).users).toHaveLength(2);
  });
});
