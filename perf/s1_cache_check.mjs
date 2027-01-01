// Checks s1_cache.js without k6: `node perf/s1_cache_check.mjs` (node 22). NFR-PERF, CI-D-021.
import assert from 'node:assert/strict';
import { claimPicker, parseCacheCounters, cacheDelta, cacheLine } from './s1_cache.js';

const PICK = { hot: 'default', hot_share: 0.95 };

// The skewed pick on the large seed: 500 default claims first, 100 000 after them.
{
  const p = claimPicker(PICK, 100500, 500, '');
  assert.equal(p.mode, 'skewed');
  assert.equal(p.judged, true);
  assert.equal(p.describe, 'skewed: 95 % on the 500 default claims, the rest uniform over the other 100000');
  // the edges of both ranges
  assert.equal(p.index(0, 0), 0);
  assert.equal(p.index(0.9499, 0.999999), 499);
  assert.equal(p.index(0.95, 0), 500);
  assert.equal(p.index(0.999, 0.999999999), 100499);
  // a seeded run: the hot share is 95 % within noise, and both sets are covered
  let s = 1;
  const rnd = () => { s = (s * 16807) % 2147483647; return (s - 1) / 2147483646; };
  let hot = 0;
  const seenHot = new Set();
  const n = 200000;
  for (let i = 0; i < n; i += 1) {
    const k = p.index(rnd(), rnd());
    assert.ok(k >= 0 && k < 100500);
    if (k < 500) { hot += 1; seenHot.add(k); }
  }
  assert.ok(Math.abs(hot / n - 0.95) < 0.005, `hot share ${hot / n}`);
  assert.equal(seenHot.size, 500);
}

// CLAIM_PICK=uniform: the cold-cache run, not judged.
{
  const p = claimPicker(PICK, 100500, 500, 'uniform');
  assert.equal(p.mode, 'uniform');
  assert.equal(p.judged, false);
  assert.match(p.describe, /^uniform over 100500 claims \(CLAIM_PICK=uniform/);
  assert.equal(p.index(0.999999999), 100499);
  assert.equal(p.index(0.5), 50250);
}

// The default seed only: every read on the default claims, still judged.
{
  const p = claimPicker(PICK, 500, 500, 'skewed');
  assert.equal(p.judged, true);
  assert.match(p.describe, /only the 500 default claims/);
  assert.equal(p.index(0.99, 0.5), 250);
}

// No claim_pick in the config: uniform, not judged. Wrong values fail the run at init.
assert.equal(claimPicker(undefined, 10, 5, '').judged, false);
assert.throws(() => claimPicker(PICK, 10, 5, 'zipf'), /CLAIM_PICK=zipf/);
assert.throws(() => claimPicker({ hot: 'top', hot_share: 0.95 }, 10, 5, ''), /claim_pick.hot top/);
assert.throws(() => claimPicker({ hot: 'default', hot_share: 1.5 }, 10, 5, ''), /hot_share 1.5/);
assert.throws(() => claimPicker(PICK, 0, 5, ''), /no claims/);

// The Prometheus text of platform/metrics: label order free, other caches ignored, a missing result is 0.
const text = [
  '# HELP cache_requests_total Cache reads by cache and result.',
  '# TYPE cache_requests_total counter',
  'cache_requests_total{cache="claim_page",result="hit"} 9.3e+06',
  'cache_requests_total{result="miss",cache="claim_page"} 700000',
  'cache_requests_total{cache="lookup",result="hit"} 5',
  'http_requests_total{route="getClaim"} 3',
].join('\n');
assert.deepEqual(parseCacheCounters(text, 'claim_page'), { hits: 9300000, misses: 700000 });
assert.deepEqual(parseCacheCounters('# TYPE cache_requests_total counter\n', 'claim_page'), { hits: 0, misses: 0 });
assert.match(parseCacheCounters('go_goroutines 7\n', 'claim_page').error, /no cache_requests_total/);
assert.equal(parseCacheCounters('go_goroutines 7\n', 'claim_page').absent, true);
assert.match(parseCacheCounters('cache_requests_total{cache="claim_page",result="hit"} NaN\n', 'claim_page').error, /unreadable/);

// The change over the run.
assert.deepEqual(cacheDelta({ hits: 10, misses: 5 }, { hits: 110, misses: 15 }), { hits: 100, misses: 10 });
assert.match(cacheDelta({ hits: 10, misses: 5 }, { hits: 1, misses: 15 }).error, /went down/);
assert.match(cacheDelta({ error: 'x' }, { hits: 1, misses: 1 }).error, /^before the run: x/);
// review finding 1: a freshly started server exports no family yet: zero before the run, but required after it
const fresh = parseCacheCounters('go_goroutines 7\n', 'claim_page');
assert.deepEqual(cacheDelta(fresh, { hits: 90, misses: 10 }), { hits: 90, misses: 10 });
assert.match(cacheDelta({ hits: 0, misses: 0 }, fresh).error, /^after the run: no cache_requests_total/);
assert.match(cacheDelta({ hits: 1, misses: 1 }, { error: 'y' }).error, /^after the run: y/);

// The line: starts with "cache (", carries counts, rate and verdict; strictly above 90 % passes.
const skewed = claimPicker(PICK, 100500, 500, '');
const line = (delta, pick = skewed, profile = 'full') =>
  cacheLine({ scenario: 's1_read', cache: 'claim_page', minHitRate: 0.9, pick, delta, profile });
assert.equal(line({ hits: 934, misses: 66 }),
  'cache (s1_read, claim_page, judged; pick: skewed: 95 % on the 500 default claims, the rest uniform over the other 100000): '
  + 'hits 934, misses 66, hit rate 93.40 %: passed (architecture 13.3: above 90 %)');
assert.match(line({ hits: 900, misses: 100 }), /hit rate 90\.00 %: FAILED/);
assert.match(line({ hits: 0, misses: 0 }), /no reads counted, so no verdict/);
assert.match(line({ error: 'e' }), /: not collected: e, so no verdict/);
assert.match(line(undefined), /not collected: no cache_check counters in the summary/);
// review finding 2: only the full profile is judged
const smoke = line({ hits: 500, misses: 440 }, skewed, 'smoke');
assert.match(smoke, /^cache \(s1_read, claim_page, report only; pick: skewed/);
assert.match(smoke, /not judged in the smoke profile, only full is\)$/);
assert.doesNotMatch(smoke, /passed|FAILED/);
assert.doesNotMatch(line({ error: 'e' }, skewed, 'smoke'), /so no verdict/);
const cold = line({ hits: 230, misses: 770 }, claimPicker(PICK, 100500, 500, 'uniform'));
assert.match(cold, /^cache \(s1_read, claim_page, report only; pick: uniform/);
assert.match(cold, /hit rate 23\.00 % \(architecture 13\.3: above 90 %; not judged in this run, CI-D-021 \(2\)\)$/);
assert.doesNotMatch(cold, /passed|FAILED/);

console.log('s1_cache.js: all checks passed');
