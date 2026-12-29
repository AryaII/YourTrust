// NFR-PERF S3 (architecture 13.3): one claim, N different users (profiles.<p>.concurrent_users) vote on it at the
// same moment, once each. Every vote must answer 200 (no deadlock, no lock timeout) with P99 under
// targets.write_p99_ms. Each user first reads its own vote and then sends the opposite like value, so every vote
// is a real change, also on a repeated run. Run: make perf SCENARIOS=s3_hot_vote [PROFILE=smoke] [HOT_CLAIM=<index>].
import { sleep } from 'k6';
import exec from 'k6/execution';
import { CFG, CLAIMS, META, USERS, checkSeed, scenarioConfig, send, newKey, rand, summaryFor } from './lib.js';

const { profile } = scenarioConfig('s3_hot_vote');
const N = profile.concurrent_users;

// each voter reads the claim first, then votes: both routes are in the summary; no rate, so no offered rate
export const handleSummary = summaryFor('s3_hot_vote', [{ route: 'getClaim' }, { route: 'castVote' }]);

export const options = {
  scenarios: {
    s3_hot_vote: { executor: 'per-vu-iterations', vus: N, iterations: 1, maxDuration: '3m' },
  },
  thresholds: {
    'http_req_failed{route:castVote}': ['rate==0'],
    'http_req_duration{route:castVote}': [`p(99)<=${CFG.targets.write_p99_ms}`],
    // never fails: it only brings the reads' percentiles into the summary (a submetric needs a threshold)
    'http_req_duration{route:getClaim}': ['max>=0'],
  },
  summaryTrendStats: ['avg', 'med', 'p(95)', 'p(99)', 'max'],
};

export function setup() {
  checkSeed(240, N);
  const claim = __ENV.HOT_CLAIM ? CLAIMS[Number(__ENV.HOT_CLAIM)] : CLAIMS[rand(CLAIMS.length)];
  if (!claim) throw new Error(`HOT_CLAIM ${__ENV.HOT_CLAIM} is not an index of the seed's claims`);
  console.log(`s3_hot_vote: ${N} users vote on claim ${claim.id}`);
  // every VU reads its own vote first (1000 reads take a few seconds), then all vote at this moment
  return { claimId: claim.id, startAt: Date.now() + 15000 + N * 20 };
}

export default function (data) {
  const user = USERS[META.authors + exec.vu.idInTest - 1]; // one different user per VU, never an author
  const params = { claim_id: data.claimId };
  const res = send('getClaim', 'user', { params, token: user.token });
  const mine = res.status === 200 ? res.json('my_votes') : null;
  const value = mine && mine.like ? 'dislike' : 'like';
  const wait = (data.startAt - Date.now()) / 1000;
  if (wait > 0) sleep(wait);
  send('castVote', 'like', { params, token: user.token, key: newKey(), body: { kind: 'like', value } });
}
