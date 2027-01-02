// The report-only load scenarios S6 (steady), S7 (one middleware stopped) and S8 (spike) (architecture 13.3;
// CI-O-016, owner brief 2027-01-02 (3) item 2): their timeline, their tags and their text. Never part of
// NFR-PERF's judgement: every threshold these scenarios declare is an always-true expression that only makes k6 keep
// a submetric (a tagged submetric reaches handleSummary only through a threshold), and every comparison with a
// target is printed as an observation. No k6 import here: `node perf/observe_check.mjs` checks it without k6.

const num = (v, digits = 1) => (v === undefined || v === null || Number.isNaN(v) ? '-' : v.toFixed(digits));

// ── timeline ─────────────────────────────────────────────────────────────────────────────────────────────────────

// windowPhases cuts a run of `seconds` into phases w1, w2, … of windowS seconds (S6: P99 per 5 minutes). The first
// window starts after skipS (the ramp), so a cold start does not skew the drift line; it is that much shorter.
export function windowPhases(seconds, windowS, skipS = 0) {
  const out = [];
  for (let end = windowS, k = 1; end - windowS < seconds; end += windowS, k += 1) {
    const from = Math.max(end - windowS, skipS);
    if (from < Math.min(end, seconds)) out.push({ name: `w${k}`, from_s: from, to_s: Math.min(end, seconds) });
  }
  return out;
}

// recoveryLimits: the bar a bucket must meet to count as recovered, from the run's own "before" phase, so that a
// mixed load (writes have the 500 ms target) or a slow baseline does not read as "not recovered": P99 at most the
// larger of 1.5 × before's P99 and the read target; error rate under the larger of the target and 2 × before's.
export function recoveryLimits(before, targets) {
  const p99 = before && before.p99 !== undefined ? before.p99 : 0;
  const rate = before && before.rate !== undefined ? before.rate : 0;
  return { p99Ms: Math.max(1.5 * p99, targets.read_p99_ms), maxErrorRate: Math.max(targets.max_error_rate, 2 * rate) };
}

// phaseAt is the name of the phase that holds second s of the scenario, or 'outside' (the warm-up before the
// first phase, for example). Phases are [from_s, to_s).
export function phaseAt(phases, s) {
  for (const p of phases) if (s >= p.from_s && s < p.to_s) return p.name;
  return 'outside';
}

// bucketAt names the bucket of second s: b000 for [0, bucketS), b001 for [bucketS, 2·bucketS), …
export function bucketAt(s, bucketS) {
  return `b${String(Math.max(0, Math.floor(s / bucketS))).padStart(3, '0')}`;
}

export function bucketNames(seconds, bucketS) {
  const out = [];
  for (let i = 0; i * bucketS < seconds; i += 1) out.push(bucketAt(i * bucketS, bucketS));
  return out;
}

// checkTimeline throws when a profile's phases, cues or recovery point do not fit its run (a broken config stops the
// script: that is the one case where these scenarios exit non-zero).
export function checkTimeline(profile, seconds) {
  let prev = 0;
  for (const p of profile.phases || []) {
    if (!(p.from_s >= prev && p.to_s > p.from_s && p.to_s <= seconds)) {
      throw new Error(`phase ${p.name}: [${p.from_s}, ${p.to_s}) is not inside the run of ${seconds} s in order`);
    }
    prev = p.to_s;
  }
  for (const c of profile.cues || []) {
    if (!(c.at_s > 10 && c.at_s < seconds)) throw new Error(`cue at ${c.at_s} s is not inside the run of ${seconds} s (and after second 10)`);
  }
  if (profile.recover_from_s !== undefined && !(profile.recover_from_s > 0 && profile.recover_from_s < seconds)) {
    throw new Error(`recover_from_s ${profile.recover_from_s} is not inside the run of ${seconds} s`);
  }
}

// ── the server probe (/metrics) ──────────────────────────────────────────────────────────────────────────────────

// PROBE: the k6 metric of each server gauge the probe samples (platform/metrics: the Go and process collectors and
// db_pool_connections). The pool's waiting count is not exported (CI-D-024): srv_pool_at_limit counts the samples in
// which every connection was in use, the closest reading there is.
export const PROBE = [
  { metric: 'srv_rss_mb', key: 'rss_mb' },
  { metric: 'srv_heap_mb', key: 'heap_mb' },
  { metric: 'srv_goroutines', key: 'goroutines' },
  { metric: 'srv_pool_acquired', key: 'pool_acquired' },
];

// parseServerGauges reads the gauges of one /metrics answer (Prometheus text format); a missing family is undefined.
export function parseServerGauges(text) {
  const out = {};
  for (const raw of String(text).split('\n')) {
    const line = raw.trim();
    if (line === '' || line.startsWith('#')) continue;
    const m = line.match(/^([a-zA-Z_:][a-zA-Z0-9_:]*)(\{[^}]*\})?\s+(\S+)/);
    if (!m) continue;
    const [, name, labels, value] = m;
    const v = Number(value);
    if (!Number.isFinite(v)) continue;
    if (name === 'process_resident_memory_bytes') out.rss_mb = v / 1048576;
    else if (name === 'go_memstats_heap_inuse_bytes') out.heap_mb = v / 1048576;
    else if (name === 'go_goroutines') out.goroutines = v;
    else if (name === 'db_pool_connections' && labels) {
      if (/state="acquired"/.test(labels)) out.pool_acquired = v;
      else if (/state="max"/.test(labels)) out.pool_max = v;
    }
  }
  return out;
}

// ── thresholds that only keep submetrics ─────────────────────────────────────────────────────────────────────────

// observationThresholds: per route (P99 over the run), per phase (P50/P99, errors, probe gauges), per bucket (P99,
// errors), per route and phase when perRoutePhase. Every expression is true for any value, so no run fails on them.
export function observationThresholds({ routes, phases, buckets = [], perRoutePhase = false }) {
  const t = {};
  const keep = (k, expr) => { t[k] = [expr]; };
  for (const r of routes) keep(`http_req_duration{route:${r}}`, 'p(99)>=0');
  for (const p of phases) {
    keep(`http_req_duration{phase:${p.name}}`, 'p(99)>=0');
    keep(`http_req_failed{phase:${p.name}}`, 'rate>=0');
    for (const g of PROBE) keep(`${g.metric}{phase:${p.name}}`, 'max>=0');
    keep(`srv_pool_max{phase:${p.name}}`, 'max>=0');
    keep(`srv_samples{phase:${p.name}}`, 'count>=0');
    keep(`srv_pool_at_limit{phase:${p.name}}`, 'count>=0');
    if (perRoutePhase) for (const r of routes) keep(`http_req_duration{route:${r},phase:${p.name}}`, 'p(99)>=0');
  }
  for (const b of buckets) {
    keep(`http_req_duration{bucket:${b}}`, 'p(99)>=0');
    keep(`http_req_failed{bucket:${b}}`, 'rate>=0');
  }
  return t;
}

// ── reading the summary data ─────────────────────────────────────────────────────────────────────────────────────

const vals = (m, key) => ((m[key] || {}).values || {});

// load reads requests, errors, rate, P50, P99 of one tag (phase:… or bucket:…) from handleSummary's metrics.
function load(m, tag) {
  const f = vals(m, `http_req_failed{${tag}}`);
  const reqs = (f.passes || 0) + (f.fails || 0);
  const d = vals(m, `http_req_duration{${tag}}`);
  return { reqs, errs: f.fails || 0, rate: reqs > 0 ? (f.fails || 0) / reqs : undefined, p50: d.med, p99: d['p(99)'] };
}

// phaseRows: one row per phase with the load and the probe's maxima.
export function phaseRows(m, phases, routes, perRoutePhase = false) {
  return phases.map((p) => {
    const tag = `phase:${p.name}`;
    const row = { name: p.name, from_s: p.from_s, to_s: p.to_s, ...load(m, tag) };
    for (const g of PROBE) row[g.metric] = vals(m, `${g.metric}{${tag}}`).max;
    row.srv_pool_max = vals(m, `srv_pool_max{${tag}}`).max;
    row.samples = vals(m, `srv_samples{${tag}}`).count || 0;
    row.at_limit = vals(m, `srv_pool_at_limit{${tag}}`).count || 0;
    if (perRoutePhase) {
      row.route_p99 = {};
      for (const r of routes) row.route_p99[r] = vals(m, `http_req_duration{route:${r},${tag}}`)['p(99)'];
    }
    return row;
  });
}

export function bucketRows(m, seconds, bucketS) {
  return bucketNames(seconds, bucketS).map((b, i) => ({ name: b, from_s: i * bucketS, ...load(m, `bucket:${b}`) }));
}

// ── text ─────────────────────────────────────────────────────────────────────────────────────────────────────────

const pct = (r) => (r === undefined ? '-' : `${num(100 * r, 2)} %`);

// phaseTable prints the phase rows: the load, then the server probe. label(row) names a row (default: its name and
// its seconds). routeCols adds one P99 column per route (S6).
export function phaseTable(rows, { label, routeCols = [] } = {}) {
  const name = label || ((r) => `${r.name} ${r.from_s}–${r.to_s} s`);
  const w = Math.max(18, ...rows.map((r) => name(r).length + 1));
  const lines = [];
  lines.push(`${'phase'.padEnd(w)} requests  req/s  errors  error rate  P50 ms  P99 ms${routeCols.map((c) => ` ${c.slice(0, 11).padStart(11)}`).join('')}`);
  for (const r of rows) {
    const secs = r.to_s - r.from_s;
    lines.push(`${name(r).padEnd(w)} ${String(r.reqs).padStart(8)} ${num(secs > 0 ? r.reqs / secs : undefined).padStart(6)} ` +
      `${String(r.errs).padStart(7)} ${pct(r.rate).padStart(11)} ${num(r.p50).padStart(7)} ${num(r.p99).padStart(7)}` +
      routeCols.map((c) => ` ${num(r.route_p99 && r.route_p99[c]).padStart(11)}`).join(''));
  }
  lines.push(`${'server (max)'.padEnd(w)}   RSS MB  heap MB  goroutines  pool in use / limit  samples at the limit (waiting count not exported, CI-D-024)`);
  for (const r of rows) {
    lines.push(`${name(r).padEnd(w)} ${num(r.srv_rss_mb).padStart(8)} ${num(r.srv_heap_mb).padStart(8)} ` +
      `${num(r.srv_goroutines, 0).padStart(11)} ${`${num(r.srv_pool_acquired, 0)} / ${num(r.srv_pool_max, 0)}`.padStart(20)}  ` +
      `${r.at_limit} of ${r.samples}`);
  }
  return lines;
}

export function bucketTable(rows) {
  const lines = ['second   requests  errors  error rate  P99 ms'];
  for (const r of rows) {
    lines.push(`${String(r.from_s).padStart(6)} ${String(r.reqs).padStart(10)} ${String(r.errs).padStart(7)} ${pct(r.rate).padStart(11)} ${num(r.p99).padStart(7)}`);
  }
  return lines;
}

// recovery: the first bucket at or after fromS from which every later bucket answered requests with an error rate
// under maxErrorRate and a P99 at most p99Ms (recoveryLimits: from the before phase and the targets). An observation.
export function recovery(rows, fromS, { maxErrorRate, p99Ms }) {
  const after = rows.filter((r) => r.from_s >= fromS);
  const good = (r) => r.reqs > 0 && r.rate < maxErrorRate && r.p99 !== undefined && r.p99 <= p99Ms;
  let at;
  for (let i = after.length - 1; i >= 0 && good(after[i]); i -= 1) at = after[i].from_s;
  if (after.length === 0) return { recovered: false, why: 'no bucket after that second' };
  if (at === undefined) {
    const last = after[after.length - 1];
    return { recovered: false, why: `the last bucket (second ${last.from_s}) has ${last.reqs} requests, error rate ${pct(last.rate)}, P99 ${num(last.p99)} ms` };
  }
  return { recovered: true, at_s: at, after_s: at - fromS };
}

export function recoveryLine(rec, fromS, what, { maxErrorRate, p99Ms }) {
  const rule = `every later bucket with answers, error rate under ${num(100 * maxErrorRate, 2)} % and P99 at most ${num(p99Ms)} ms ` +
    '(the larger of the target and 2 × the before phase\'s error rate; of the read target and 1.5 × its P99)';
  return rec.recovered
    ? `recovered by itself (report only): yes, from second ${rec.at_s}, ${rec.after_s} s after ${what} (second ${fromS}): ${rule}`
    : `recovered by itself (report only): no, not by the end of the run: ${rec.why} (rule: ${rule})`;
}

// routeObservations compares each route's P99 over the run and the error rate with the targets: printed, never a
// verdict of the run.
export function routeObservations(m, routes, cfg) {
  const lines = [];
  for (const r of routes) {
    const target = cfg.routes[r].kind === 'write' ? cfg.targets.write_p99_ms : cfg.targets.read_p99_ms;
    const p99 = vals(m, `http_req_duration{route:${r}}`)['p(99)'];
    lines.push(`observation: ${r} P99 ${num(p99)} ms over the run, target ${target} ms: ${p99 === undefined ? 'no requests' : p99 <= target ? 'within' : 'over'}`);
  }
  const f = vals(m, 'http_req_failed');
  const reqs = (f.passes || 0) + (f.fails || 0);
  if (reqs > 0) {
    lines.push(`observation: error rate ${pct(f.fails / reqs)} over the run, target under ${num(100 * cfg.targets.max_error_rate, 2)} %: ` +
      `${f.fails / reqs < cfg.targets.max_error_rate ? 'within' : 'over'}`);
  }
  return lines;
}

// driftLine: first and last window of S6 for P99 and each probe gauge, and in how many steps the value rose.
export function driftLine(rows) {
  if (rows.length < 2) return 'drift (report only): one window only, nothing to compare';
  const parts = [];
  const series = [['P99 ms', (r) => r.p99], ['RSS MB', (r) => r.srv_rss_mb], ['heap MB', (r) => r.srv_heap_mb], ['goroutines', (r) => r.srv_goroutines]];
  for (const [label, get] of series) {
    const v = rows.map(get);
    const first = v[0];
    const last = v[v.length - 1];
    let rose = 0;
    for (let i = 1; i < v.length; i += 1) if (v[i] !== undefined && v[i - 1] !== undefined && v[i] > v[i - 1]) rose += 1;
    const change = first > 0 && last !== undefined ? ` (${last >= first ? '+' : ''}${num((100 * (last - first)) / first, 0)} %)` : '';
    parts.push(`${label} ${num(first)} → ${num(last)}${change}, rose in ${rose} of ${v.length - 1} steps`);
  }
  const atLimit = rows.reduce((s, r) => s + (r.at_limit || 0), 0);
  const samples = rows.reduce((s, r) => s + (r.samples || 0), 0);
  parts.push(`pool at its limit in ${atLimit} of ${samples} samples`);
  return `drift (report only), first window → last: ${parts.join('; ')}`;
}
