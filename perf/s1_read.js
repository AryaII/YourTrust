// NFR-PERF S1 (architecture 13.3): the read mix of config.json scenarios.s1_read (plugin lookup, claim detail as
// guest and as a user, hot list, search), ramping to targets.read_peak_qps and held; P99 of every route under
// targets.read_p99_ms, errors under targets.max_error_rate. Run: make perf SCENARIOS=s1_read [PROFILE=smoke].
// getClaim and lookupClaims/hit use scenarios.s1_read.claim_pick (CI-D-021); make perf CLAIM_PICK=uniform is the
// cold-cache run. After the thresholds the summary prints the claim_page cache line with its verdict (s1_cache.js).
import { Counter } from 'k6/metrics';
import { CLAIMS, PROFILE, checkSeed, scenarioConfig, thresholds, arrivalRate, weighted, request, summaryFor, useClaimPick, readCacheCounters } from './lib.js';
import { cacheDelta, cacheLine } from './s1_cache.js';

const { sc, profile } = scenarioConfig('s1_read');
const plan = arrivalRate(profile);
const next = weighted(sc.mix);
const pick = useClaimPick(sc.claim_pick);
const check = sc.cache_check;

// The teardown hands the counters' change to handleSummary through these metrics (no threshold on them).
const cacheHits = new Counter('cache_check_hits');
const cacheMisses = new Counter('cache_check_misses');
const cacheRead = new Counter('cache_check_read');
const cacheUnread = new Counter('cache_check_unread');

export const handleSummary = summaryFor('s1_read', sc.mix, plan, (data) => {
  const m = data.metrics || {};
  const count = (name) => (m[name] ? m[name].values.count : 0);
  let delta;
  if (count('cache_check_read') > 0) delta = { hits: count('cache_check_hits'), misses: count('cache_check_misses') };
  else if (count('cache_check_unread') > 0) delta = { error: 'see the warning "cache check:" in the k6 log' };
  // neither: delta stays undefined, and the line says no counters reached the summary
  return [cacheLine({ scenario: 's1_read', cache: check.cache, minHitRate: check.min_hit_rate, pick, delta, profile: PROFILE })];
});

export const options = {
  scenarios: { s1_read: plan.scenario },
  thresholds: { ...thresholds(sc), dropped_iterations: [`count<${plan.droppedLimit}`] },
  summaryTrendStats: ['avg', 'med', 'p(95)', 'p(99)', 'max'],
};

export function setup() {
  checkSeed(plan.seconds, 1);
  if (CLAIMS.length === 0) throw new Error('seed file has no claims: run make perf-seed');
  console.log(`claim pick of getClaim and lookupClaims/hit: ${pick.describe}`);
  return { cacheBefore: readCacheCounters(check.cache) };
}

export default function () {
  request(next());
}

export function teardown(data) {
  const delta = cacheDelta(data.cacheBefore, readCacheCounters(check.cache));
  if (delta.error) {
    console.warn(`cache check: ${delta.error}`);
    cacheUnread.add(1);
    return;
  }
  cacheHits.add(delta.hits);
  cacheMisses.add(delta.misses);
  cacheRead.add(1);
}
