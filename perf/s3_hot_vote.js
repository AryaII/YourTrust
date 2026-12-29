// NFR-PERF S3 (architecture 13.3): one claim, N different users (profiles.<p>.concurrent_users) vote on it at the
// same moment, once each. Every vote must answer 200 (no deadlock, no lock timeout) with P99 under
// targets.write_p99_ms, and afterwards the claim's like and dislike counts must be exactly what the votes imply
// (CI-O-009 (2)). Run: make perf SCENARIOS=s3_hot_vote [PROFILE=smoke] [HOT_CLAIM=<index>].
//
// VUs share no memory, so setup() decides what each one sends (s3_counts.js): it reads every voter's own vote and
// assigns the opposite like value, so every vote is a real change, also on a repeated run, and the expected counts
// are known before the first vote. The counts are ClaimStats, which getClaim returns only to a user with a
// credibility vote on the claim: a "checker" (an author of other claims, never a voter) casts one in setup.
// teardown() reads the counts until they match or settleSeconds pass, prints before / expected / after, and fails the
// run on a mismatch (threshold s3_count_mismatch, and exec.test.fail).
import http from 'k6/http';
import { sleep } from 'k6';
import exec from 'k6/execution';
import { Counter } from 'k6/metrics';
import { BASE, CFG, CLAIMS, META, USERS, checkSeed, path, scenarioConfig, send, rand, summaryFor } from './lib.js';
import { compareCounts, countsOf, expectedCounts, planVotes } from './s3_counts.js';

const { profile } = scenarioConfig('s3_hot_vote');
const N = profile.concurrent_users;
// The claim page (with its stats) is cached for 60 s ± 10 % (module claim) and every vote drops it after its commit;
// waiting a little longer than one cache life covers an entry that a read put back between a commit and its drop.
const settleSeconds = 70;

const mismatch = new Counter('s3_count_mismatch');

// the voters' reads of their own votes (in setup) and the votes: both routes are in the summary; no offered rate
export const handleSummary = summaryFor('s3_hot_vote', [{ route: 'getClaim' }, { route: 'castVote' }]);

export const options = {
  scenarios: {
    s3_hot_vote: { executor: 'per-vu-iterations', vus: N, iterations: 1, maxDuration: '3m' },
  },
  setupTimeout: '180s', // N reads of MyVotes, one after the other
  teardownTimeout: `${settleSeconds + 30}s`,
  thresholds: {
    'http_req_failed{route:castVote}': ['rate==0'],
    'http_req_duration{route:castVote}': [`p(99)<=${CFG.targets.write_p99_ms}`],
    // never fails: it only brings the reads' percentiles into the summary (a submetric needs a threshold)
    'http_req_duration{route:getClaim}': ['max>=0'],
    s3_count_mismatch: ['count==0'],
  },
  summaryTrendStats: ['avg', 'med', 'p(95)', 'p(99)', 'max'],
};

// The checker's requests are tagged route s3_check, so they count in neither castVote's nor getClaim's thresholds.
function checkerRequest(method, claimId, token, body, key) {
  const headers = { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' };
  if (key) headers['Idempotency-Key'] = key;
  const route = method === 'GET' ? 'getClaim' : 'castVote';
  return http.request(method, BASE + path(route, { claim_id: claimId }), body ? JSON.stringify(body) : null, {
    headers,
    tags: { name: 's3_check', route: 's3_check' },
  });
}

function readCounts(claimId, checker) {
  const res = checkerRequest('GET', claimId, checker.token);
  return res.status === 200 ? countsOf(res.json('stats')) : null;
}

function voterOf(i) { // one different user per VU (i = 0..N-1), never an author
  return USERS[META.authors + i];
}

export function setup() {
  // the longest run: setupTimeout + maxDuration + teardownTimeout (TestNfrPerf_RunsFitTheTokenLife keeps 460)
  checkSeed(180 + 180 + settleSeconds + 30, N);
  if (META.authors < 2) throw new Error('s3_hot_vote needs at least 2 seed authors (the checker is another author)');
  const claim = __ENV.HOT_CLAIM ? CLAIMS[Number(__ENV.HOT_CLAIM)] : CLAIMS[rand(CLAIMS.length)];
  if (!claim) throw new Error(`HOT_CLAIM ${__ENV.HOT_CLAIM} is not an index of the seed's claims`);
  console.log(`s3_hot_vote: ${N} users vote on claim ${claim.id}`);

  // The checker: an author of other claims (a credibility vote on one's own claim is refused), with a credibility
  // vote on this claim so that getClaim returns the stats. The key is fixed per claim: a repeated run replays it.
  const checker = USERS[(claim.author + 1) % META.authors];
  const cast = checkerRequest('POST', claim.id, checker.token, { kind: 'credibility', value: 'credible' }, `k6-s3-check-${claim.id}`);
  if (cast.status !== 200) throw new Error(`s3_hot_vote: the checker's credibility vote answered ${cast.status}`);
  const before = readCounts(claim.id, checker);
  if (!before) throw new Error('s3_hot_vote: the checker cannot read the claim stats before the run');

  // Every voter reads its own vote (these are the getClaim requests of the summary).
  const mine = [];
  for (let i = 0; i < N; i++) {
    const res = send('getClaim', 'user', { params: { claim_id: claim.id }, token: voterOf(i).token });
    mine.push(res.status === 200 ? res.json('my_votes') : null);
  }
  const plan = planVotes(mine);
  const expected = expectedCounts(before, plan.delta);
  console.log(`s3_hot_vote: before like ${before.like} dislike ${before.dislike}; the votes change like by ${plan.delta.like}, dislike by ${plan.delta.dislike}`);
  // every VU sleeps until this moment, then all vote at once
  return { claimId: claim.id, checkerIndex: (claim.author + 1) % META.authors, values: plan.values, before, expected, startAt: Date.now() + 10000 };
}

export default function (data) {
  const i = exec.vu.idInTest - 1;
  const wait = (data.startAt - Date.now()) / 1000;
  if (wait > 0) sleep(wait);
  send('castVote', 'like', {
    params: { claim_id: data.claimId }, token: voterOf(i).token, key: `k6-s3-${data.claimId}-${i}-${Date.now().toString(36)}`,
    body: { kind: 'like', value: data.values[i] },
  });
}

// teardown reads the counts until they are the expected ones or settleSeconds pass (the stats are counted from
// PostgreSQL and cached in the claim page in Redis; a stale page would show here as a mismatch that lasts).
export function teardown(data) {
  const checker = USERS[data.checkerIndex];
  const t0 = Date.now();
  let after = readCounts(data.claimId, checker);
  let verdict = compareCounts(data.before, data.expected, after, 0);
  while (!verdict.ok && Date.now() - t0 < settleSeconds * 1000) {
    sleep(2);
    after = readCounts(data.claimId, checker);
    verdict = compareCounts(data.before, data.expected, after, Math.round((Date.now() - t0) / 1000));
  }
  console.log(verdict.text);
  mismatch.add(verdict.ok ? 0 : 1);
  if (!verdict.ok) exec.test.fail(verdict.text);
}
