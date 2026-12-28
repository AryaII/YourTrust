// NFR-PERF S1 (architecture 13.3): the read mix of config.json scenarios.s1_read (plugin lookup, claim detail as
// guest and as a user, hot list, search), ramping to targets.read_peak_qps and held; P99 of every route under
// targets.read_p99_ms, errors under targets.max_error_rate. Run: make perf SCENARIOS=s1_read [PROFILE=smoke].
import { CLAIMS, checkSeed, scenarioConfig, thresholds, arrivalRate, weighted, request, summaryFor } from './lib.js';

const { sc, profile } = scenarioConfig('s1_read');
const plan = arrivalRate(profile);
const next = weighted(sc.mix);

export const handleSummary = summaryFor('s1_read', sc.mix, plan);

export const options = {
  scenarios: { s1_read: plan.scenario },
  thresholds: { ...thresholds(sc), dropped_iterations: [`count<${plan.droppedLimit}`] },
  summaryTrendStats: ['avg', 'med', 'p(95)', 'p(99)', 'max'],
};

export function setup() {
  checkSeed(plan.seconds, 1);
  if (CLAIMS.length === 0) throw new Error('seed file has no claims: run make perf-seed');
}

export default function () {
  request(next());
}
