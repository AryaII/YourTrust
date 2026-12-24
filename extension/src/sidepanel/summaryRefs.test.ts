import { describe, expect, it } from 'vitest';
import { numbersByEvidence, splitSummary } from './summaryRefs';

const A = '01HZ8K3M5Q7R9T1V3X5Z7B9E01';
const B = '01HZ8K3M5Q7R9T1V3X5Z7B9E02';

describe('FR-PL-3 summary references (CI-C-008 (9))', () => {
  it('splits the summary at markers that have an entry', () => {
    const refs = [
      { n: 1, evidence_id: A },
      { n: 2, evidence_id: B },
    ];
    expect(splitSummary('停水仅涉及东部 [1]，通知一致[2]。', refs)).toEqual([
      { text: '停水仅涉及东部 ' },
      { n: 1, evidenceId: A },
      { text: '，通知一致' },
      { n: 2, evidenceId: B },
      { text: '。' },
    ]);
  });

  it('a marker without an entry stays plain text, and so does [01]', () => {
    expect(splitSummary('甲[1]乙[3]丙[01]', [{ n: 1, evidence_id: A }])).toEqual([
      { text: '甲' },
      { n: 1, evidenceId: A },
      { text: '乙[3]丙[01]' },
    ]);
  });

  it('without references (or with an empty list) the summary is one text part', () => {
    expect(splitSummary('甲 [1] 乙', undefined)).toEqual([{ text: '甲 [1] 乙' }]);
    expect(splitSummary('甲 [1] 乙', [])).toEqual([{ text: '甲 [1] 乙' }]);
  });

  it('a summary that is only a marker, and the same marker twice', () => {
    const refs = [{ n: 1, evidence_id: A }];
    expect(splitSummary('[1]', refs)).toEqual([{ n: 1, evidenceId: A }]);
    expect(splitSummary('[1][1]', refs)).toEqual([
      { n: 1, evidenceId: A },
      { n: 1, evidenceId: A },
    ]);
  });

  it('the numbers each evidence item carries, ascending, without duplicates', () => {
    const m = numbersByEvidence([
      { n: 3, evidence_id: A },
      { n: 2, evidence_id: B },
      { n: 1, evidence_id: A },
      { n: 1, evidence_id: A },
    ]);
    expect(m.get(A)).toEqual([1, 3]);
    expect(m.get(B)).toEqual([2]);
    expect(numbersByEvidence(undefined).size).toBe(0);
  });

  it('one n with two entries (against the contract): the last counts, in the link and in the list', () => {
    const refs = [
      { n: 1, evidence_id: A },
      { n: 1, evidence_id: B },
    ];
    expect(splitSummary('[1]', refs)).toEqual([{ n: 1, evidenceId: B }]);
    const m = numbersByEvidence(refs);
    expect(m.get(A)).toBeUndefined();
    expect(m.get(B)).toEqual([1]);
  });
});
