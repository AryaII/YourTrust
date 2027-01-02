// Checks observe.js without k6: `node perf/observe_check.mjs` (node 22). The k6 scripts themselves need k6.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import {
  PROBE, bucketAt, bucketNames, bucketRows, bucketTable, checkTimeline, driftLine, observationThresholds,
  parseServerGauges, phaseAt, phaseRows, phaseTable, recovery, recoveryLimits, recoveryLine, routeObservations, windowPhases,
} from './observe.js';

const cfg = JSON.parse(readFileSync(new URL('./config.json', import.meta.url), 'utf8'));
const seconds = (p) => p.stages.reduce((s, x) => s + x.duration_s, 0);

// ── timeline ──
assert.deepEqual(windowPhases(600, 300), [{ name: 'w1', from_s: 0, to_s: 300 }, { name: 'w2', from_s: 300, to_s: 600 }]);
assert.deepEqual(windowPhases(30, 20).map((p) => p.to_s), [20, 30], 'the last window is cut at the end of the run');
assert.deepEqual(windowPhases(600, 300, 10), [{ name: 'w1', from_s: 10, to_s: 300 }, { name: 'w2', from_s: 300, to_s: 600 }],
  'S6: the first window starts after the ramp');
const ph = [{ name: 'before', from_s: 30, to_s: 180 }, { name: 'stopped', from_s: 180, to_s: 300 }];
assert.equal(phaseAt(ph, 10), 'outside');
assert.equal(phaseAt(ph, 30), 'before');
assert.equal(phaseAt(ph, 179.99), 'before');
assert.equal(phaseAt(ph, 180), 'stopped');
assert.equal(phaseAt(ph, 300), 'outside');
assert.equal(bucketAt(0, 10), 'b000');
assert.equal(bucketAt(9.99, 10), 'b000');
assert.equal(bucketAt(10, 10), 'b001');
assert.equal(bucketAt(-0.01, 10), 'b000', 'a clock a hair before the start is the first bucket');
assert.deepEqual(bucketNames(25, 10), ['b000', 'b001', 'b002']);
assert.throws(() => checkTimeline({ phases: [{ name: 'a', from_s: 0, to_s: 50 }, { name: 'b', from_s: 40, to_s: 60 }] }, 100), /phase b/);
assert.throws(() => checkTimeline({ phases: [{ name: 'a', from_s: 0, to_s: 120 }] }, 100), /phase a/);
assert.throws(() => checkTimeline({ cues: [{ at_s: 5, action: 'stop' }] }, 100), /cue at 5/);
assert.throws(() => checkTimeline({ recover_from_s: 100 }, 100), /recover_from_s/);

// every profile of the three report scenarios has a timeline that fits its run
for (const name of ['s6_steady', 's7_fault', 's8_spike']) {
  const sc = cfg.scenarios[name];
  assert.ok(sc.report_only, `${name} is report only`);
  for (const [pname, p] of Object.entries(sc.profiles)) {
    const s = seconds(p);
    assert.doesNotThrow(() => checkTimeline(p, s), `${name}/${pname}`);
    assert.ok(p.probe_s > 0 && p.probe_s <= 10, `${name}/${pname} probe_s`);
    if (name === 's6_steady') assert.ok(p.window_s > 0 && s % p.window_s === 0, `${name}/${pname}: whole windows`);
    else {
      assert.ok(p.bucket_s > 0 && s % p.bucket_s === 0, `${name}/${pname}: whole buckets`);
      assert.ok(s / p.bucket_s <= 60, `${name}/${pname}: at most 60 buckets (two submetrics each)`);
      const rf = p.recover_from_s;
      assert.ok(p.phases.some((x) => x.from_s === rf), `${name}/${pname}: a phase starts at recover_from_s`);
    }
    if (name === 's7_fault') {
      assert.deepEqual(p.cues.map((c) => c.action), ['stop', 'start'], `${name}/${pname}`);
      assert.equal(p.cues[1].at_s, p.recover_from_s, `${name}/${pname}: recovery is counted from the start cue`);
      assert.deepEqual(p.phases.map((x) => x.name), ['before', 'stopped', 'restarted', 'settled']);
      assert.equal(p.phases[1].from_s, p.cues[0].at_s);
      assert.equal(p.phases[1].to_s, p.cues[1].at_s);
    }
  }
}
// S8: five times the steady rate, reached within 5 s (architecture 13.3 S8)
const s8 = cfg.scenarios.s8_spike.profiles.full.stages;
const base = s8[0].qps;
const up = s8.findIndex((x) => x.qps === 5 * base);
assert.ok(up > 0 && s8[up].duration_s <= 5, 'S8: 5× the base within 5 s');

// ── the probe ──
const metrics = `# HELP go_goroutines Number of goroutines that currently exist.
# TYPE go_goroutines gauge
go_goroutines 57
go_memstats_heap_inuse_bytes 2.4117248e+07
process_resident_memory_bytes 6.2914560e+07
db_pool_connections{state="acquired"} 3
db_pool_connections{state="idle"} 5
db_pool_connections{state="constructing"} 0
db_pool_connections{state="max"} 24
cache_requests_total{cache="claim_page",result="hit"} 10
`;
const g = parseServerGauges(metrics);
assert.equal(g.goroutines, 57);
assert.equal(g.pool_acquired, 3);
assert.equal(g.pool_max, 24);
assert.equal(g.rss_mb.toFixed(1), '60.0');
assert.equal(g.heap_mb.toFixed(1), '23.0');
assert.deepEqual(parseServerGauges('garbage\n# only comments'), {});
for (const p of PROBE) assert.ok(p.key in g, `probe key ${p.key} is parsed`);

// ── thresholds never judge ──
const th = observationThresholds({ routes: ['getClaim'], phases: ph, buckets: ['b000'], perRoutePhase: true });
for (const [k, exprs] of Object.entries(th)) {
  for (const e of exprs) assert.match(e, /^(p\(99\)|rate|max|count)>=0$/, `${k}: ${e} is always true`);
}
assert.ok('http_req_duration{route:getClaim,phase:before}' in th);
assert.ok('http_req_failed{bucket:b000}' in th);
assert.ok('srv_pool_at_limit{phase:stopped}' in th);

// ── summary data → rows and text ──
const rate = (passes, fails) => ({ values: { rate: fails / (passes + fails), passes, fails } });
const trend = (med, p99, max) => ({ values: { med, 'p(99)': p99, max } });
const m = {
  'http_req_failed{phase:before}': rate(60000, 0),
  'http_req_duration{phase:before}': trend(4, 12, 80),
  'http_req_failed{phase:stopped}': rate(40000, 8000),
  'http_req_duration{phase:stopped}': trend(30, 2000, 5000),
  'srv_rss_mb{phase:before}': { values: { max: 80.5 } },
  'srv_goroutines{phase:before}': { values: { max: 60 } },
  'srv_pool_acquired{phase:stopped}': { values: { max: 24 } },
  'srv_pool_max{phase:stopped}': { values: { max: 24 } },
  'srv_samples{phase:stopped}': { values: { count: 24 } },
  'srv_pool_at_limit{phase:stopped}': { values: { count: 3 } },
  'http_req_duration{route:getClaim}': trend(3, 150, 300),
  'http_req_duration{route:castVote}': trend(9, 700, 900),
  http_req_failed: rate(99990, 10),
};
const rows = phaseRows(m, ph, ['getClaim']);
assert.equal(rows[0].reqs, 60000);
assert.equal(rows[0].errs, 0);
assert.equal(rows[1].rate, 8000 / 48000);
assert.equal(rows[1].at_limit, 3);
const table = phaseTable(rows).join('\n');
assert.match(table, /^before 30–180 s\s+60000\s+400\.0\s+0\s+0\.00 %\s+4\.0\s+12\.0$/m);
assert.match(table, /^stopped 180–300 s\s+48000\s+400\.0\s+8000\s+16\.67 %/m);
assert.match(table, /^stopped 180–300 s\s+-\s+-\s+-\s+24 \/ 24\s+3 of 24$/m);
assert.match(table, /waiting count not exported, CI-D-024/);

const obs = routeObservations(m, ['getClaim', 'castVote'], cfg).join('\n');
assert.match(obs, /getClaim P99 150\.0 ms over the run, target 200 ms: within/);
assert.match(obs, /castVote P99 700\.0 ms over the run, target 500 ms: over/);
assert.match(obs, /error rate 0\.01 % over the run, target under 0\.10 %: within/);

// recovery: from the start cue, every later bucket with answers, few errors and P99 within the target
const bm = {};
const put = (b, passes, fails, p99) => {
  bm[`http_req_failed{bucket:${b}}`] = rate(passes, fails);
  bm[`http_req_duration{bucket:${b}}`] = trend(5, p99, p99);
};
put('b000', 4000, 0, 10);
put('b001', 1000, 3000, 3000);
put('b002', 4000, 200, 900);
put('b003', 4000, 0, 250);
put('b004', 4000, 0, 20);
put('b005', 4000, 1, 15);
const br = bucketRows(bm, 60, 10);
assert.equal(br.length, 6);
const t = { maxErrorRate: 0.001, p99Ms: 200 };
const rec = recovery(br, 20, t);
assert.deepEqual(rec, { recovered: true, at_s: 40, after_s: 20 });
assert.match(recoveryLine(rec, 20, 'the start cue', t), /yes, from second 40, 20 s after the start cue \(second 20\)/);
put('b005', 4000, 100, 15); // the last bucket fails again: not recovered by the end
const rec2 = recovery(bucketRows(bm, 60, 10), 20, t);
assert.equal(rec2.recovered, false);
assert.match(recoveryLine(rec2, 20, 'the start cue', t), /no, not by the end of the run: the last bucket \(second 50\)/);
put('b005', 0, 0, undefined); // no answers at all is not a recovery
assert.equal(recovery(bucketRows(bm, 60, 10), 20, t).recovered, false);
// the recovery bar comes from the before phase: a mixed load whose writes make P99 300 ms at rest is not "never
// recovered"; a quiet baseline keeps the targets
assert.deepEqual(recoveryLimits({ p99: 300, rate: 0.002 }, cfg.targets), { p99Ms: 450, maxErrorRate: 0.004 });
assert.deepEqual(recoveryLimits({ p99: 12, rate: 0 }, cfg.targets), { p99Ms: 200, maxErrorRate: 0.001 });
assert.deepEqual(recoveryLimits(undefined, cfg.targets), { p99Ms: 200, maxErrorRate: 0.001 });
put('b005', 4000, 0, 300);
assert.equal(recovery(bucketRows(bm, 60, 10), 20, t).recovered, false, 'P99 300 over the bar of a quiet baseline');
assert.equal(recovery(bucketRows(bm, 60, 10), 20, recoveryLimits({ p99: 300, rate: 0 }, cfg.targets)).recovered, true,
  'the same bucket against a baseline of 300 ms');
assert.match(bucketTable(br).join('\n'), /^\s+10\s+4000\s+3000\s+75\.00 %\s+3000\.0$/m);

// drift over S6's windows
const w = [
  { p99: 10, srv_rss_mb: 80, srv_heap_mb: 20, srv_goroutines: 50, at_limit: 0, samples: 30 },
  { p99: 11, srv_rss_mb: 85, srv_heap_mb: 21, srv_goroutines: 50, at_limit: 1, samples: 30 },
  { p99: 10.5, srv_rss_mb: 88, srv_heap_mb: 22, srv_goroutines: 49, at_limit: 0, samples: 30 },
];
const d = driftLine(w);
assert.match(d, /P99 ms 10\.0 → 10\.5 \(\+5 %\), rose in 1 of 2 steps/);
assert.match(d, /RSS MB 80\.0 → 88\.0 \(\+10 %\), rose in 2 of 2 steps/);
assert.match(d, /goroutines 50\.0 → 49\.0 \(-2 %\), rose in 0 of 2 steps/);
assert.match(d, /pool at its limit in 1 of 90 samples/);
assert.match(driftLine(w.slice(0, 1)), /one window only/);
const s6rows = w.map((r, i) => ({ ...r, name: `w${i + 1}`, from_s: 0, to_s: 300, reqs: 1, errs: 0, segment: 1, route_p99: { getClaim: 4 } }));
assert.match(phaseTable(s6rows, { routeCols: ['getClaim'] }).join('\n'), /P99 ms\s+getClaim/);

console.log(table);
console.log(bucketTable(br).join('\n'));
console.log(d);
console.log('observe_check: all checks passed');
