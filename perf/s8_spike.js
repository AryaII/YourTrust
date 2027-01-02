// S8, report only (architecture 13.3; CI-O-016, owner brief 2027-01-02 (3) item 2 (c)): the mixed load of S6 at a
// steady rate, then within 5 s five times that rate, held briefly, and back. k6 calls the API server directly, as
// every scenario here does, so this measures the server under the spike, not the edge's rate limit (architecture S8's
// Nginx part needs load from many addresses). It reports the error rate and P99 per phase (before, spike, after),
// per bucket of bucket_s seconds, whether P99 and errors came back by themselves after the spike, and the server's
// gauges. Exit code 0 unless the script itself breaks. Run: make perf-spike [PROFILE=smoke].
import { CFG, PROFILE } from './lib.js';
import { summaryText } from './summary.js';
import { bucketNames, bucketRows, bucketTable, observationThresholds, phaseRows, phaseTable, recovery, recoveryLimits, recoveryLine, routeObservations } from './observe.js';
import { loadStep, probeStep, reportConfig, reportOptions, reportSetup } from './observed.js';

const NAME = 's8_spike';
const cfg = reportConfig(NAME);
const { profile, plan, routes } = cfg;
const phases = profile.phases;

export const options = reportOptions(plan, observationThresholds({
  routes, phases, buckets: bucketNames(plan.seconds, profile.bucket_s),
}), false);

export function setup() {
  reportSetup(plan);
}

export function load() {
  loadStep(cfg, phases, profile.bucket_s);
}

export function probe() {
  probeStep(phases, profile.probe_s);
}

export function handleSummary(data) {
  const m = data.metrics || {};
  const byPhase = phaseRows(m, phases, routes);
  const t = recoveryLimits(byPhase.find((r) => r.name === 'before'), CFG.targets);
  const buckets = bucketRows(m, plan.seconds, profile.bucket_s);
  const stages = profile.stages.map((s) => `${s.duration_s} s to ${s.qps}/s`).join(', ');
  const lines = [
    `profile ${PROFILE}: ${stages}`,
    ...routeObservations(m, routes, CFG),
    ...phaseTable(byPhase),
    ...bucketTable(buckets),
    recoveryLine(recovery(buckets, profile.recover_from_s, t), profile.recover_from_s, 'the end of the spike', t),
  ];
  const text = summaryText(data, { scenario: NAME, routes, plannedPerSecond: plan.planned / plan.seconds, reportOnly: true });
  return { stdout: `${text}${lines.join('\n')}\nend of REPORT ${NAME}\n` };
}
