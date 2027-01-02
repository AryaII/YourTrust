// The k6 side of the report-only scenarios S6 (s6_steady.js), S7 (s7_fault.js) and S8 (s8_spike.js): their config,
// the tags that put each request into a phase and a bucket, the probe that samples the server's gauges, and the
// cues that tell the owner when to stop and start a middleware (the script never stops a container itself). The
// pure parts (timeline, thresholds, text) are in observe.js. CI-O-016, owner brief 2027-01-02 (3) item 2.
import exec from 'k6/execution';
import { sleep } from 'k6';
import { Counter, Trend } from 'k6/metrics';
import { CFG, PROFILE, CLAIMS, arrivalRate, checkSeed, metricsText, request, useClaimPick, weighted } from './lib.js';
import { PROBE, bucketAt, checkTimeline, parseServerGauges, phaseAt } from './observe.js';

// reportConfig reads scenarios.<name> of config.json: the mix (its own, or mix_from another scenario's), the
// profile, the arrival-rate plan and the routes. A broken config throws here, at init: the run stops with an error.
export function reportConfig(name) {
  const sc = CFG.scenarios[name];
  if (!sc) throw new Error(`config.json has no scenario ${name}`);
  const profile = sc.profiles[PROFILE];
  if (!profile) throw new Error(`scenario ${name} has no profile ${PROFILE} (full or smoke)`);
  const mix = sc.mix || (sc.mix_from && CFG.scenarios[sc.mix_from] && CFG.scenarios[sc.mix_from].mix);
  if (!mix || mix.length === 0) throw new Error(`scenario ${name} has no mix (mix or mix_from)`);
  const plan = arrivalRate(profile);
  checkTimeline(profile, plan.seconds);
  if (!(profile.probe_s > 0)) throw new Error(`scenario ${name}/${PROFILE}: probe_s must be above 0`);
  // the claim pick of S1 (CI-D-021): most reads on the hot set, as real traffic; the writes stay uniform (lib.js)
  const pick = useClaimPick(CFG.scenarios.s1_read.claim_pick);
  return { sc, profile, mix, plan, pick, next: weighted(mix), routes: [...new Set(mix.map((e) => e.route))] };
}

// options: the load (arrival rate), the probe (one VU), and the cue VU when there are cues. The thresholds come
// from observe.js observationThresholds: always true, they only keep the submetrics.
export function reportOptions(plan, thresholds, withCues) {
  const scenarios = {
    load: { ...plan.scenario, exec: 'load' },
    probe: { executor: 'constant-vus', vus: 1, duration: `${plan.seconds}s`, gracefulStop: '10s', exec: 'probe' },
  };
  if (withCues) {
    scenarios.cue = { executor: 'per-vu-iterations', vus: 1, iterations: 1, maxDuration: `${plan.seconds}s`, exec: 'cue' };
  }
  return { scenarios, thresholds, summaryTrendStats: ['min', 'avg', 'med', 'p(95)', 'p(99)', 'max'] };
}

export function reportSetup(plan) {
  checkSeed(plan.seconds, 1);
  if (CLAIMS.length === 0) throw new Error('seed file has no claims: run make perf-seed');
}

// elapsedS: seconds since this scenario started. load, probe and cue start together after setup, so one clock.
export function elapsedS() {
  return (Date.now() - exec.scenario.startTime) / 1000;
}

// loadStep tags the VU's next samples with the phase and the bucket of this second, then sends one request.
export function loadStep(cfg, phases, bucketS) {
  const s = elapsedS();
  const tags = exec.vu.metrics.tags;
  tags.phase = phaseAt(phases, s);
  if (bucketS) tags.bucket = bucketAt(s, bucketS);
  request(cfg.next());
}

const gauges = {};
for (const g of PROBE) gauges[g.metric] = new Trend(g.metric);
const poolMax = new Trend('srv_pool_max');
const samples = new Counter('srv_samples');
const atLimit = new Counter('srv_pool_at_limit');
const probeFailed = new Counter('srv_probe_failed');
let probeWarned = false;

// probeStep reads /metrics once, records each gauge with the phase as a tag (not a VU tag: the probe's own request
// must not count in any phase), then sleeps to the next multiple of intervalS.
export function probeStep(phases, intervalS) {
  const tags = { phase: phaseAt(phases, elapsedS()) };
  const r = metricsText('5s');
  if (r.error) {
    probeFailed.add(1);
    if (!probeWarned) console.warn(`probe: ${r.error} (the server table stays empty)`);
    probeWarned = true;
  } else {
    const g = parseServerGauges(r.text);
    samples.add(1, tags);
    for (const p of PROBE) if (g[p.key] !== undefined) gauges[p.metric].add(g[p.key], tags);
    if (g.pool_max !== undefined) poolMax.add(g.pool_max, tags);
    if (g.pool_acquired !== undefined && g.pool_max !== undefined && g.pool_acquired >= g.pool_max) atLimit.add(1, tags);
  }
  const next = (Math.floor(elapsedS() / intervalS) + 1) * intervalS;
  sleep(Math.max(0, next - elapsedS()));
}

function waitUntil(s) {
  const d = s - elapsedS();
  if (d > 0) sleep(d);
}

// cueStep prints each command for the owner 10 s ahead and at its second, on stderr (console.warn) so it stands out
// from k6's progress lines. cues: [{at_s, action}], action 'stop' or 'start'.
export function cueStep(cues, service) {
  for (const c of [...cues].sort((a, b) => a.at_s - b.at_s)) {
    const cmd = `docker compose ${c.action} ${service}`;
    waitUntil(c.at_s - 10);
    console.warn(`CUE in 10 s (at second ${c.at_s}): ${cmd}`);
    waitUntil(c.at_s);
    console.warn(`CUE NOW (second ${c.at_s}): ${cmd}`);
  }
}
