// Checks summary.js without k6: `node perf/summary_check.mjs` (node 22). The k6 scripts themselves need k6.
import assert from 'node:assert/strict';
import { summaryText, reqMetric, errMetric } from './summary.js';

const data = {
  state: { testRunDurationMs: 40000 },
  metrics: {
    [reqMetric('getClaim')]: { type: 'counter', values: { count: 1200, rate: 30 } },
    [reqMetric('castVote')]: { type: 'counter', values: { count: 800, rate: 20 } },
    [errMetric('castVote', 429)]: { type: 'counter', values: { count: 3 } },
    [errMetric('castVote', 0)]: { type: 'counter', values: { count: 1 } },
    [errMetric('castVote', 'other')]: { type: 'counter', values: { count: 2 } },
    'http_req_duration{route:getClaim}': {
      type: 'trend', values: { med: 4.2, 'p(95)': 12.5, 'p(99)': 30.1, max: 88 }, thresholds: { 'p(99)<=200': { ok: true } },
    },
    'http_req_duration{route:castVote}': {
      type: 'trend', values: { med: 20, 'p(95)': 50, 'p(99)': 600, max: 900 }, thresholds: { 'p(99)<=500': { ok: false } },
    },
    http_req_failed: { type: 'rate', values: { rate: 0.003 }, thresholds: { 'rate<0.001': { ok: false } } },
    dropped_iterations: { type: 'counter', values: { count: 7 } },
    report_write_within_300ms: { type: 'rate', values: { rate: 0.987 } },
  },
};
const out = summaryText(data, { scenario: 's2_write', routes: ['getClaim', 'castVote'], plannedPerSecond: 50 });
assert.match(out, /NFR-PERF s2_write: 40\.0 s run, 50\.0 requests\/s offered/);
assert.match(out, /^getClaim\s+1200\s+30\.0\s+0\s+0\.00 %\s+4\.2\s+12\.5\s+30\.1\s+88\.0\s+-$/m);
assert.match(out, /^castVote\s+800\s+20\.0\s+6\s+0\.75 %\s+20\.0\s+50\.0\s+600\.0\s+900\.0\s+no answer×1 429×3 other×2$/m);
assert.match(out, /^all\s+2000\s+50\.0\s+6\s+0\.30 %$/m);
assert.match(out, /dropped iterations \(the rate was not offered\): 7/);
assert.match(out, /report only: report_write_within_300ms 98\.70 %/);
assert.match(out, /✗ http_req_duration\{route:castVote\} p\(99\)<=500/);
assert.match(out, /✓ http_req_duration\{route:getClaim\} p\(99\)<=200/);
assert.match(out, /2 threshold\(s\) failed/);
const empty = summaryText({ metrics: {} }, { scenario: 's3_hot_vote', routes: ['castVote'] });
assert.match(empty, /every threshold passed/);
assert.doesNotMatch(empty, /requests\/s offered/);
// report-only scenarios (S6, S7, S8): another first word, no thresholds block, no verdict line
const rep = summaryText(data, { scenario: 's7_fault', routes: ['getClaim', 'castVote'], plannedPerSecond: 50, reportOnly: true });
assert.match(rep, /^REPORT s7_fault: 40\.0 s run/);
assert.doesNotMatch(rep, /^NFR-PERF |thresholds:|threshold\(s\) failed|every threshold passed|[✓✗]/m);
assert.match(rep, /^castVote\s+800\s+20\.0\s+6\s+0\.75 %/m);
assert.match(rep, /report only \(CI-O-016\): not part of NFR-PERF/);
console.log(out);
console.log('summary_check: all checks passed');
