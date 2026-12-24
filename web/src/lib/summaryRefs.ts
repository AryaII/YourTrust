import type { components } from '../api/schema';

export type SummaryReference = NonNullable<components['schemas']['AiSummary']['references']>[number];

/** A piece of the summary text: plain text, or a marker `[n]` that has an entry in `references`. */
export type SummaryPart = { text: string } | { n: number; evidenceId: string };

const MARKER = /\[(\d+)\]/g;

/**
 * Splits the summary at its markers `[n]` (CI-C-008 (9)). A marker becomes a reference part only when
 * `references` has an entry with the same n (written exactly as that number, so `[01]` is not `[1]`); a marker
 * without an entry stays plain text. Without `references` the whole summary is one text part, as before.
 */
export function splitSummary(summary: string, references: SummaryReference[] | undefined): SummaryPart[] {
  const byN = new Map((references ?? []).map((r) => [r.n, r.evidence_id]));
  const parts: SummaryPart[] = [];
  let text = '';
  let last = 0;
  for (const m of summary.matchAll(MARKER)) {
    const digits = m[1]!;
    const n = Number(digits);
    const evidenceId = String(n) === digits ? byN.get(n) : undefined;
    if (evidenceId === undefined) continue;
    text += summary.slice(last, m.index);
    if (text) parts.push({ text });
    text = '';
    parts.push({ n, evidenceId });
    last = m.index + m[0].length;
  }
  text += summary.slice(last);
  if (text) parts.push({ text });
  return parts;
}

/**
 * The numbers each evidence item carries in the list: every n that points to it, ascending. Should one n have two
 * entries (the contract forbids it), the last one counts, as in `splitSummary`, so the link and the list agree.
 */
export function numbersByEvidence(references: SummaryReference[] | undefined): Map<string, number[]> {
  const byN = new Map((references ?? []).map((r) => [r.n, r.evidence_id]));
  const out = new Map<string, number[]>();
  for (const [n, id] of [...byN].sort((a, b) => a[0] - b[0])) {
    out.set(id, [...(out.get(id) ?? []), n]);
  }
  return out;
}

/** The DOM id of an evidence item on the claim page, the target of a marker. */
export const evidenceAnchor = (evidenceId: string) => `evidence-${evidenceId}`;
