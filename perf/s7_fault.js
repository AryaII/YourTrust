// S7, report only (architecture 13.3; CI-O-016, owner brief 2027-01-02 (3) item 2 (b)): the mixed load of S6 at a
// steady rate while the owner stops one middleware and starts it again. The script never stops a container: it
// prints `CUE in 10 s …` and `CUE NOW (second N): docker compose stop|start <service>` at the seconds of the
// profile's cues, and the owner runs that command in a second terminal. It reports the error rate and P99 per phase
// (before, stopped, the first minute after the start, the rest), the same per bucket of bucket_s seconds, whether the
// server recovered by itself, and the server's gauges. Exit code 0 unless the script itself breaks.
// Run: make perf-fault MIDDLEWARE=redis|elasticsearch|kafka [PROFILE=smoke]; one middleware per run.
import { CFG, PROFILE } from './lib.js';
import { summaryText } from './summary.js';
import { bucketNames, bucketRows, bucketTable, observationThresholds, phaseRows, phaseTable, recovery, recoveryLimits, recoveryLine, routeObservations } from './observe.js';
import { cueStep, loadStep, probeStep, reportConfig, reportOptions, reportSetup } from './observed.js';

const NAME = 's7_fault';
const cfg = reportConfig(NAME);
const { profile, plan, routes } = cfg;
const MIDDLEWARE = __ENV.MIDDLEWARE || '';
const SERVICE = cfg.sc.services[MIDDLEWARE];
if (!SERVICE) {
  throw new Error(`MIDDLEWARE=${MIDDLEWARE || '(empty)'}: one of ${Object.keys(cfg.sc.services).join(', ')} (make perf-fault MIDDLEWARE=…)`);
}
const phases = profile.phases;

export const options = reportOptions(plan, observationThresholds({
  routes, phases, buckets: bucketNames(plan.seconds, profile.bucket_s),
}), true);

export function setup() {
  reportSetup(plan);
  const at = profile.cues.map((c) => `${c.action} at second ${c.at_s}`).join(', ');
  console.warn(`s7_fault: ${MIDDLEWARE} (compose service ${SERVICE}); run the commands the CUE lines print: ${at}`);
}

export function load() {
  loadStep(cfg, phases, profile.bucket_s);
}

export function probe() {
  probeStep(phases, profile.probe_s);
}

export function cue() {
  cueStep(profile.cues, SERVICE);
}

export function handleSummary(data) {
  const m = data.metrics || {};
  const byPhase = phaseRows(m, phases, routes);
  const t = recoveryLimits(byPhase.find((r) => r.name === 'before'), CFG.targets);
  const buckets = bucketRows(m, plan.seconds, profile.bucket_s);
  const firstErr = buckets.find((b) => b.errs > 0);
  const lines = [
    `middleware: ${MIDDLEWARE} (compose service ${SERVICE}), profile ${PROFILE}; cues: ` +
      `${profile.cues.map((c) => `${c.action} at second ${c.at_s}`).join(', ')}. The phases assume the commands ran on ` +
      'their cue; the buckets show when errors really began and ended.',
    ...routeObservations(m, routes, CFG),
    ...phaseTable(byPhase),
    `first bucket with errors: ${firstErr ? `second ${firstErr.from_s}` : 'none'}`,
    ...bucketTable(buckets),
    recoveryLine(recovery(buckets, profile.recover_from_s, t), profile.recover_from_s, 'the start cue', t),
  ];
  const text = summaryText(data, { scenario: NAME, routes, plannedPerSecond: plan.planned / plan.seconds, reportOnly: true });
  return { stdout: `${text}${lines.join('\n')}\nend of REPORT ${NAME}\n` };
}
