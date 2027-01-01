// NFR-PERF S1, CI-D-021 (decided 2027-01-01): which claim a read asks for, and the judged cache line.
// No k6 import here: node can load this file to check it (`node perf/s1_cache_check.mjs`); lib.js and s1_read.js
// pass in what it needs.
//
// (1) The pick. config.json scenarios.s1_read.claim_pick = {hot, hot_share}: getClaim (both variants) and
//     lookupClaims/hit read a claim of the hot set with probability hot_share and one of the other claims of the seed
//     file otherwise, each uniformly. hot "default" is the claims of the default seed: the first seed.claims claims of
//     the seed file (make perf-seed writes them first and appends the large set after them). lookupClaims/miss and
//     the S2 writes keep the uniform pick. CLAIM_PICK=uniform (make perf CLAIM_PICK=uniform) is the cold-cache run
//     of its own: uniform over every claim, reported, not judged on the hit rate (CI-D-021 (2)).
// (2) The cache line. The hits and misses of cache_requests_total{cache="claim_page"} (platform/metrics, CI-O-010)
//     over the run, read from the API server's /metrics before and after, and the verdict against
//     scenarios.s1_read.cache_check.min_hit_rate (architecture 13.3: above 90 %; CI-D-021 (3)).

// claimPicker returns {mode, describe, judged, index(r1, r2)}: index maps two numbers of [0, 1) to a claim index of
// [0, total). pick is config.json's claim_pick (undefined: uniform), defaultCount is config.json seed.claims, env is
// the CLAIM_PICK variable ("" or "skewed": the configured pick; "uniform": the uniform run).
export function claimPicker(pick, total, defaultCount, env) {
  const uniform = (why) => ({
    mode: 'uniform',
    describe: `uniform over ${total} claims${why ? ` (${why})` : ''}`,
    judged: false,
    index: (r1) => Math.min(total - 1, Math.floor(r1 * total)),
  });
  const want = String(env || '').trim();
  if (want !== '' && want !== 'uniform' && want !== 'skewed') {
    throw new Error(`CLAIM_PICK=${want}: must be empty, skewed or uniform`);
  }
  if (total < 1) throw new Error('seed file has no claims: run make perf-seed');
  if (want === 'uniform') return uniform('CLAIM_PICK=uniform, cold cache: reported, not judged');
  if (!pick) return uniform('no claim_pick in config.json');
  if (pick.hot !== 'default') throw new Error(`claim_pick.hot ${pick.hot}: only "default" is known`);
  const share = Number(pick.hot_share);
  if (!(share > 0 && share <= 1)) throw new Error(`claim_pick.hot_share ${pick.hot_share}: must be in (0, 1]`);
  const hot = Math.min(total, Math.max(1, Math.floor(Number(defaultCount) || 0)));
  const cold = total - hot;
  return {
    mode: 'skewed',
    describe: cold === 0
      ? `skewed, but the seed file has only the ${hot} default claims: every read on them`
      : `skewed: ${num(100 * share, 0)} % on the ${hot} default claims, the rest uniform over the other ${cold}`,
    judged: true,
    index: (r1, r2) => {
      if (cold === 0 || r1 < share) return Math.min(hot - 1, Math.floor(r2 * hot));
      return hot + Math.min(cold - 1, Math.floor(r2 * cold));
    },
  };
}

// parseCacheCounters reads the hit and miss totals of one cache from a Prometheus text exposition (the label order
// does not matter). It returns {hits, misses} or {error}. A counter that was never incremented is absent, so an
// exposition with the family but without one of the two results counts that result as 0.
export function parseCacheCounters(text, cache) {
  let family = false;
  const out = { hits: 0, misses: 0 };
  for (const raw of String(text).split('\n')) {
    const line = raw.trim();
    if (line.startsWith('# TYPE cache_requests_total ')) family = true;
    if (!line.startsWith('cache_requests_total{')) continue;
    family = true;
    const close = line.indexOf('}');
    if (close < 0) continue;
    const labels = {};
    for (const m of line.slice('cache_requests_total{'.length, close).matchAll(/(\w+)="((?:[^"\\]|\\.)*)"/g)) {
      labels[m[1]] = m[2];
    }
    if (labels.cache !== cache) continue;
    const value = Number(line.slice(close + 1).trim().split(/\s+/)[0]);
    if (!Number.isFinite(value) || value < 0) return { error: `unreadable value in: ${line}` };
    if (labels.result === 'hit') { out.hits += value; }
    if (labels.result === 'miss') { out.misses += value; }
  }
  // absent: the family is not exported yet (a CounterVec with no child prints nothing, not even # TYPE): a server
  // that has read no cache since it started. Zero before the run; after the run it must be there.
  if (!family) return { error: 'no cache_requests_total in the /metrics answer', absent: true };
  return out;
}

// cacheDelta is the counters' change over the run, or {error} when they went down (the server restarted).
export function cacheDelta(before, after) {
  if (before.absent) before = { hits: 0, misses: 0 }; // review finding 1: a freshly started server
  if (before.error) return { error: `before the run: ${before.error}` };
  if (after.error) return { error: `after the run: ${after.error}` };
  const hits = after.hits - before.hits;
  const misses = after.misses - before.misses;
  if (hits < 0 || misses < 0) return { error: 'the counters went down (the API server restarted during the run)' };
  return { hits, misses };
}

// cacheLine is the line after the thresholds verdict. It starts with "cache (" like the whole-instance line of
// perf/cache_stats.sh, so the owner's script picks up both. delta: {hits, misses} or {error} or undefined (no
// cache_check counters reached the summary). Only the full profile is judged (review finding 2): a smoke run is too
// short to warm the hot set and says nothing about the 90 %.
export function cacheLine({ scenario, cache, minHitRate, pick, delta, profile }) {
  const judged = pick.judged && profile === 'full';
  const head = `cache (${scenario}, ${cache}, ${judged ? 'judged' : 'report only'}; pick: ${pick.describe})`;
  const bar = `architecture 13.3: above ${num(100 * minHitRate, 0)} %`;
  if (!delta) {
    return `${head}: not collected: no cache_check counters in the summary (the teardown did not run or its metrics did not reach the summary) (${bar})`;
  }
  if (delta.error) return `${head}: not collected: ${delta.error}${judged ? ', so no verdict' : ''} (${bar})`;
  const total = delta.hits + delta.misses;
  const rate = total > 0 ? delta.hits / total : undefined;
  const counts = `hits ${delta.hits}, misses ${delta.misses}, hit rate ${rate === undefined ? '-' : `${num(100 * rate, 2)} %`}`;
  if (!pick.judged) return `${head}: ${counts} (${bar}; not judged in this run, CI-D-021 (2))`;
  if (!judged) return `${head}: ${counts} (${bar}; not judged in the ${profile} profile, only full is)`;
  if (rate === undefined) return `${head}: ${counts}: no reads counted, so no verdict (${bar})`;
  return `${head}: ${counts}: ${rate > minHitRate ? 'passed' : 'FAILED'} (${bar})`;
}

const num = (v, digits) => v.toFixed(digits);
