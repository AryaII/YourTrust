// The end-of-run summary of the k6 scenarios (docs/conventions.md §15, CI-O-006 (3)): per route the requests, the
// achieved rate, the errors by status and P50/P95/P99/max, next to the thresholds and their verdict, so that the
// owner's k6 run fills the same table as the Go driver and `make perf-compare`. No k6 import here: node can load
// this file to check it (perf/README.md), and lib.js passes in what it needs.

// STATUSES are the error statuses counted one by one; any other failed status is counted as "other", a request
// without an answer (k6 status 0) as "0".
export const STATUSES = [0, 400, 401, 403, 404, 409, 413, 422, 429, 500, 502, 503, 504];

// metric names of the counters lib.js keeps per route (a tagged submetric reaches the summary only through a
// threshold, so the counts are metrics of their own)
export const reqMetric = (route) => `reqs_${route}`;
export const errMetric = (route, status) => `errs_${route}_${status}`;

const num = (v, digits = 1) => (v === undefined || v === null || Number.isNaN(v) ? '-' : v.toFixed(digits));

// summaryText formats k6's handleSummary data. routes: the route ids of the scenario; plannedPerSecond: the offered
// rate averaged over the run (undefined for a scenario without a rate). reportOnly (S6, S7, S8, perf/observe.js):
// the first line starts with REPORT instead of NFR-PERF (the owner's script reads the NFR-PERF block), and the
// thresholds block is left out: those scenarios declare only always-true thresholds, to keep submetrics.
export function summaryText(data, { scenario, routes, plannedPerSecond, reportOnly = false }) {
  const m = data.metrics || {};
  const seconds = ((data.state && data.state.testRunDurationMs) || 0) / 1000;
  const lines = [];
  lines.push(`${reportOnly ? 'REPORT' : 'NFR-PERF'} ${scenario}: ${num(seconds)} s run` +
    (plannedPerSecond === undefined ? '' : `, ${num(plannedPerSecond)} requests/s offered on average (ramp included)`));
  lines.push('route            requests  achieved/s  errors  rate      P50 ms   P95 ms   P99 ms   max ms  errors by status');
  let allReqs = 0;
  let allErrs = 0;
  for (const route of routes) {
    const reqs = (m[reqMetric(route)] && m[reqMetric(route)].values.count) || 0;
    const by = [];
    let errs = 0;
    for (const s of [...STATUSES, 'other']) {
      const c = m[errMetric(route, s)];
      if (c && c.values.count > 0) {
        by.push(`${s === 0 ? 'no answer' : s}×${c.values.count}`);
        errs += c.values.count;
      }
    }
    allReqs += reqs;
    allErrs += errs;
    const d = (m[`http_req_duration{route:${route}}`] || {}).values || {};
    lines.push([
      route.padEnd(16), String(reqs).padStart(8), num(seconds > 0 ? reqs / seconds : undefined).padStart(11),
      String(errs).padStart(7), `${num(reqs > 0 ? (100 * errs) / reqs : 0, 2)} %`.padStart(8),
      num(d.med).padStart(8), num(d['p(95)']).padStart(8), num(d['p(99)']).padStart(8), num(d.max).padStart(8),
      ` ${by.length ? by.join(' ') : '-'}`,
    ].join(' '));
  }
  lines.push(`${'all'.padEnd(16)} ${String(allReqs).padStart(8)} ${num(seconds > 0 ? allReqs / seconds : undefined).padStart(11)} ` +
    `${String(allErrs).padStart(7)} ${`${num(allReqs > 0 ? (100 * allErrs) / allReqs : 0, 2)} %`.padStart(8)}`);
  const dropped = m.dropped_iterations ? m.dropped_iterations.values.count : 0;
  lines.push(`dropped iterations (the rate was not offered): ${dropped}`);
  for (const [name, metric] of Object.entries(m)) {
    if (name.startsWith('report_write_within_')) {
      lines.push(`report only: ${name} ${num(100 * metric.values.rate, 2)} % (no threshold, never fails a run)`);
    }
  }
  if (reportOnly) {
    lines.push('report only (CI-O-016): not part of NFR-PERF, no threshold judges this run');
    return `${lines.join('\n')}\n`;
  }
  lines.push('thresholds:');
  let failed = 0;
  for (const name of Object.keys(m).sort()) {
    for (const [expr, t] of Object.entries(m[name].thresholds || {})) {
      if (!t.ok) failed += 1;
      lines.push(`  ${t.ok ? '✓' : '✗'} ${name} ${expr}`);
    }
  }
  lines.push(failed ? `${failed} threshold(s) failed` : 'every threshold passed');
  return `${lines.join('\n')}\n`;
}
