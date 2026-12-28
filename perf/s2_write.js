// NFR-PERF S2 (architecture 13.3): the write mix of config.json scenarios.s2_write (likes, credibility votes,
// comments) by many users, ramping to targets.write_peak_qps and held; P99 of every route under
// targets.write_p99_ms. The voters stay far under ratelimit.vote_per_user_per_minute (30) and
// comment_per_user_per_minute (10): a 429 counts as an error, because limits are not what this scenario measures.
// Run: make perf SCENARIOS=s2_write [PROFILE=smoke].
import { checkSeed, scenarioConfig, thresholds, arrivalRate, weighted, request, summaryFor } from './lib.js';

const { sc, profile } = scenarioConfig('s2_write');
const plan = arrivalRate(profile);
const next = weighted(sc.mix);

export const handleSummary = summaryFor('s2_write', sc.mix, plan);

export const options = {
  scenarios: { s2_write: plan.scenario },
  thresholds: { ...thresholds(sc), dropped_iterations: [`count<${plan.droppedLimit}`] },
  summaryTrendStats: ['avg', 'med', 'p(95)', 'p(99)', 'max'],
};

export function setup() {
  // the peak rate spread over the voters stays at 10 writes per user per minute or less on average
  const peak = Math.max(...profile.stages.map((s) => s.qps));
  checkSeed(plan.seconds, Math.ceil((peak * 60) / 10));
}

export default function () {
  request(next());
}
