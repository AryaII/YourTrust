// S6, report only (architecture 13.3; CI-O-016, owner brief 2027-01-02 (3) item 2 (a)): a long run of the mixed
// load (70 % reads, 20 % votes, 10 % comments) at a moderate steady rate, reporting P99 per window of window_s
// seconds (5 minutes), the server's memory and goroutines, and the pool, to show drift or none.
//
// The seed's tokens live 15 minutes (account.MaxAccessTTL) and k6 cannot reload them during a run, so a long run is
// SEGMENTS runs of this script, one profile each (10 minutes), with `make perf-tokens` between them: make
// perf-steady does that. The server keeps running across segments; the load pauses for the few seconds a segment
// change takes. Each segment writes its windows to DATA_DIR/s6_steady-<RUN_ID>-seg<N>.json and reads those of
// the segments before it (same RUN_ID), so the last segment's summary prints every window of the run and the drift
// line. Exit code 0 unless the script itself breaks. Run: make perf-steady [SEGMENTS=3] [PROFILE=smoke].
import { CFG, PROFILE } from './lib.js';
import { summaryText } from './summary.js';
import { driftLine, observationThresholds, phaseRows, phaseTable, routeObservations, windowPhases } from './observe.js';
import { loadStep, probeStep, reportConfig, reportOptions, reportSetup } from './observed.js';

const NAME = 's6_steady';
const cfg = reportConfig(NAME);
const { profile, plan, routes } = cfg;
// w1 starts after the ramp (the first stage), so a cold start does not skew the drift line
const phases = windowPhases(plan.seconds, profile.window_s, profile.stages[0].duration_s);

const SEGMENT = Number(__ENV.SEGMENT || '1');
const RUN_ID = __ENV.RUN_ID || 'single';
const DATA_DIR = __ENV.DATA_DIR || '/perf/.data';
if (!Number.isInteger(SEGMENT) || SEGMENT < 1) throw new Error(`SEGMENT=${__ENV.SEGMENT}: a whole number from 1`);
if (SEGMENT > 1 && !__ENV.RUN_ID) throw new Error('SEGMENT above 1 needs the RUN_ID of segment 1 (make perf-steady sets both)');
if (!/^[A-Za-z0-9_-]{1,40}$/.test(RUN_ID)) throw new Error(`RUN_ID=${RUN_ID}: letters, digits, _ and - only`);
const segmentFile = (n) => `${DATA_DIR}/${NAME}-${RUN_ID}-seg${n}.json`;

// The windows of the earlier segments of this run (init: open() works only here). A missing or foreign file is
// named in the summary, never fatal: one failed segment must not hide the others.
const earlier = [];
const missing = [];
for (let n = 1; n < SEGMENT; n += 1) {
  try {
    const f = JSON.parse(open(segmentFile(n)));
    if (f.run_id !== RUN_ID || f.profile !== PROFILE || f.segment !== n) throw new Error('another run');
    earlier.push(...f.rows);
  } catch (e) {
    missing.push(n);
  }
}

export const options = reportOptions(plan, observationThresholds({ routes, phases, perRoutePhase: true }), false);

export function setup() {
  reportSetup(plan);
}

export function load() {
  loadStep(cfg, phases, 0);
}

export function probe() {
  probeStep(phases, profile.probe_s);
}

const minute = (row, s) => ((row.segment - 1) * plan.seconds + s) / 60;
const label = (r) => `seg ${r.segment} ${r.name} min ${minute(r, r.from_s).toFixed(0)}–${minute(r, r.to_s).toFixed(0)}`;

export function handleSummary(data) {
  const m = data.metrics || {};
  const rows = phaseRows(m, phases, routes, true).map((r) => ({ ...r, segment: SEGMENT }));
  const all = [...earlier, ...rows];
  const lines = [
    `segment ${SEGMENT} of run ${RUN_ID}, profile ${PROFILE}, ${plan.seconds} s per segment, windows of ${profile.window_s} s; ` +
      `the minutes leave out the pauses between segments${missing.length ? `; no windows from segment(s) ${missing.join(', ')}` : ''}`,
    ...routeObservations(m, routes, CFG).map((l) => `${l} (this segment)`),
    `every window of the run so far (P99 per route in ms after the P99 of all):`,
    ...phaseTable(all, { label, routeCols: routes }),
    driftLine(all),
  ];
  const text = summaryText(data, { scenario: NAME, routes, plannedPerSecond: plan.planned / plan.seconds, reportOnly: true });
  return {
    stdout: `${text}${lines.join('\n')}\nend of REPORT ${NAME} segment ${SEGMENT}\n`,
    [segmentFile(SEGMENT)]: JSON.stringify({ run_id: RUN_ID, profile: PROFILE, segment: SEGMENT, rows }),
  };
}
