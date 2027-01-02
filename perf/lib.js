// NFR-PERF: shared part of the k6 scenarios (k6 0.55). Every route, mix, target and load profile comes from
// config.json; the data (users with their tokens, claims, the lookup host) from the seed file that
// `make perf-seed` writes. Nothing here hard-codes a path or a number of the PRD.
import http from 'k6/http';
import { SharedArray } from 'k6/data';
import exec from 'k6/execution';
import { Counter, Rate } from 'k6/metrics';
import { STATUSES, errMetric, reqMetric, summaryText } from './summary.js';
import { claimPicker, parseCacheCounters } from './s1_cache.js';

export const CFG = JSON.parse(open('./config.json'));
const SEED_FILE = __ENV.SEED_FILE || './.data/seed.json';
export const PROFILE = __ENV.PROFILE || 'full';

// The seed file holds 1 000+ tokens: SharedArray keeps one copy for all VUs instead of one per VU.
let seedCache = null;
function seed() {
  if (seedCache === null) {
    seedCache = JSON.parse(open(SEED_FILE));
  }
  return seedCache;
}
export const USERS = new SharedArray('users', () => seed().users);
export const CLAIMS = new SharedArray('claims', () => seed().claims);
export const META = new SharedArray('meta', () => {
  const s = seed();
  return [{
    version: s.version, base_url: s.base_url, expires_at: s.expires_at, authors: s.authors,
    host: s.host, domain_hash: s.domain_hash, search_terms: s.search_terms,
  }];
})[0];
export const BASE = String(__ENV.BASE_URL || META.base_url).replace(/\/+$/, '');

// 200 for reads and votes, 201 for a new comment; anything else counts in http_req_failed.
http.setResponseCallback(http.expectedStatuses(200, 201));

export function scenarioConfig(name) {
  const sc = CFG.scenarios[name];
  if (!sc) throw new Error(`config.json has no scenario ${name}`);
  const profile = sc.profiles[PROFILE];
  if (!profile) throw new Error(`scenario ${name} has no profile ${PROFILE} (full or smoke)`);
  return { sc, profile };
}

export function rand(n) {
  return Math.floor(Math.random() * n);
}

export function pick(list) {
  return list[rand(list.length)];
}

// A random user who did not create any claim: never a vote on one's own claim.
export function voter() {
  return USERS[META.authors + rand(USERS.length - META.authors)];
}

export function randomClaim() {
  return CLAIMS[rand(CLAIMS.length)];
}

// The pick of getClaim and lookupClaims/hit (CI-D-021, s1_cache.js): uniform until a scenario calls useClaimPick;
// s1_read.js calls it with scenarios.s1_read.claim_pick, so S2 and S3 keep the uniform pick.
let claimPick = null;
export function useClaimPick(pick) {
  claimPick = claimPicker(pick, CLAIMS.length, CFG.seed.claims, __ENV.CLAIM_PICK);
  return claimPick;
}
export function pickedClaim() {
  return claimPick === null ? randomClaim() : CLAIMS[claimPick.index(Math.random(), Math.random())];
}

// readCacheCounters reads {hits, misses} of one cache from the API server's /metrics (METRICS_URL, set by make perf;
// the port is inside the compose network only), or {error}. responseCallback null: this request is not counted in
// http_req_failed, so a server without metrics cannot fail the error-rate threshold; it has no route tag either.
export function readCacheCounters(cache) {
  const r = metricsText();
  return r.error ? r : parseCacheCounters(r.text, cache);
}

// metricsText is one GET of the API server's /metrics: {text} or {error}. Not counted in http_req_failed and in no
// route (responseCallback null, no route tag); S1's cache check and the probe of S6/S7/S8 (observed.js) use it.
export function metricsText(timeout = '10s') {
  const url = __ENV.METRICS_URL;
  if (!url) return { error: 'METRICS_URL is not set (make perf sets it)' };
  let res;
  try {
    res = http.get(url, { responseCallback: null, tags: { name: 'metrics' }, timeout });
  } catch (e) {
    return { error: `GET ${url}: ${e}` };
  }
  if (res.status !== 200) {
    return { error: `GET ${url} answered ${res.status === 0 ? 'nothing' : res.status}${res.error ? ` (${res.error})` : ''}` };
  }
  return { text: res.body };
}

// Idempotency-Key: 8–64 of [A-Za-z0-9_-], new for each user action (docs/conventions.md §6).
export function newKey() {
  return `k6-${exec.vu.idInTest}-${exec.vu.iterationInScenario}-${Date.now().toString(36)}-${rand(1e9).toString(36)}`;
}

export function path(route, params) {
  let p = CFG.routes[route].path;
  for (const [k, v] of Object.entries(params || {})) p = p.replace(`{${k}}`, v);
  return p;
}

// Report only (CI-D-014 (2)): the share of successful writes, all write routes of the scenario together, answered
// within targets.write_p99_report_ms. Their combined P99 is at most that number exactly when this rate is at least
// 99 %; per route numbers come from the Go driver. No threshold, so k6 prints it in the summary and it never fails a
// run; the pass target stays targets.write_p99_ms.
export const REPORT_MS = CFG.targets.write_p99_report_ms;
const writeWithinReport = new Rate(`report_write_within_${REPORT_MS}ms`);

// Per route: the requests and the failed ones by status (CI-O-006 (3)), printed by handleSummary (summary.js).
const reqCount = {};
const errCount = {};
for (const route of Object.keys(CFG.routes)) {
  reqCount[route] = new Counter(reqMetric(route));
  for (const s of [...STATUSES, 'other']) errCount[errMetric(route, s)] = new Counter(errMetric(route, s));
}

// handleSummary replaces k6's text summary with the table of summary.js (routes, achieved rate, errors by status,
// percentiles, every threshold with its verdict); `--summary-export` of `make perf` still writes the JSON. A
// scenario script re-exports it with the routes of its mix: export const handleSummary = summaryFor(name, mix, plan).
// after (optional) returns more lines for the end of the text, for example S1's judged cache line.
export function summaryFor(scenario, mix, plan, after) {
  const routes = [...new Set(mix.map((e) => e.route))];
  return (data) => {
    let text = summaryText(data, { scenario, routes, plannedPerSecond: plan && plan.seconds ? plan.planned / plan.seconds : undefined });
    if (after) text += `${after(data).join('\n')}\n`;
    return { stdout: text };
  };
}

// send makes one request of route with the given variant tag, as a guest when token is empty.
export function send(route, variant, { params, query, body, token, key }) {
  const r = CFG.routes[route];
  const headers = { 'Content-Type': 'application/json' };
  if (token) headers.Authorization = `Bearer ${token}`;
  if (key) headers['Idempotency-Key'] = key;
  const url = BASE + path(route, params) + (query ? `?${query}` : '');
  const res = http.request(r.method, url, body === undefined ? null : JSON.stringify(body), {
    headers,
    tags: { name: route, route, variant },
  });
  reqCount[route].add(1);
  if (res.status !== 200 && res.status !== 201) {
    const s = STATUSES.includes(res.status) ? res.status : 'other';
    errCount[errMetric(route, s)].add(1);
  }
  // answered writes only: a failed request (fast on a refused connection) says nothing about latency
  if (r.kind === 'write' && res.status >= 200 && res.status < 300) {
    writeWithinReport.add(res.timings.duration <= REPORT_MS, { route });
  }
  return res;
}

// One request of the mix entry {route, variant}. The request shapes follow api/openapi.yaml.
export function request(entry) {
  const { route, variant } = entry;
  switch (`${route}/${variant}`) {
    case 'lookupClaims/hit': { // exact match on a bound page
      const c = pickedClaim();
      return send(route, variant, { body: { url: c.url, domain_hash: META.domain_hash, title: c.title } });
    }
    case 'lookupClaims/miss': { // an unbound page whose title resembles a claim: the pg_trgm "可能相关" path
      const c = randomClaim();
      const url = `https://${META.host}/miss/${exec.vu.idInTest}-${exec.vu.iterationInScenario}`;
      return send(route, variant, { body: { url, domain_hash: META.domain_hash, title: c.topic } });
    }
    case 'getClaim/guest':
      return send(route, variant, { params: { claim_id: pickedClaim().id } });
    case 'getClaim/user':
      return send(route, variant, { params: { claim_id: pickedClaim().id }, token: voter().token });
    case 'getHotClaims/guest':
      return send(route, variant, { query: `page=${1 + rand(5)}` });
    case 'searchClaims/guest':
      return send(route, variant, { query: `q=${encodeURIComponent(pick(META.search_terms))}&page=1` });
    case 'castVote/like':
      return send(route, variant, {
        params: { claim_id: randomClaim().id }, token: voter().token, key: newKey(),
        body: { kind: 'like', value: pick(['like', 'dislike']) },
      });
    case 'castVote/credibility':
      return send(route, variant, {
        params: { claim_id: randomClaim().id }, token: voter().token, key: newKey(),
        body: { kind: 'credibility', value: pick(['credible', 'partly_credible', 'not_credible']) },
      });
    case 'createComment/user':
      return send(route, variant, {
        params: { claim_id: randomClaim().id }, token: voter().token, key: newKey(),
        body: { body: `压测评论 ${newKey()}` },
      });
    default:
      throw new Error(`no request for ${route}/${variant}`);
  }
}

// weighted returns a function that picks a mix entry by weight.
export function weighted(mix) {
  const total = mix.reduce((s, e) => s + e.weight, 0);
  return () => {
    let x = Math.random() * total;
    for (const e of mix) {
      x -= e.weight;
      if (x < 0) return e;
    }
    return mix[mix.length - 1];
  };
}

// thresholds: P99 of every route of the mix under the target of the scenario's kind, and the error rate.
export function thresholds(sc) {
  const t = CFG.targets;
  const p99 = sc.kind === 'read' ? t.read_p99_ms : t.write_p99_ms;
  const out = { http_req_failed: [`rate<${t.max_error_rate}`] };
  for (const route of new Set(sc.mix.map((e) => e.route))) {
    out[`http_req_duration{route:${route}}`] = [`p(99)<=${p99}`]; // PRD: P99 at most the target
  }
  return out;
}

// arrivalRate is the ramping-arrival-rate scenario of a profile with stages [{duration_s, qps}]. Requests that k6
// could not start for lack of VUs are dropped_iterations: more than 0.1 % of the plan fails the run, because then
// the target rate was not offered.
export function arrivalRate(profile) {
  let planned = 0;
  let prev = 0;
  for (const s of profile.stages) {
    planned += ((prev + s.qps) / 2) * s.duration_s;
    prev = s.qps;
  }
  return {
    scenario: {
      executor: 'ramping-arrival-rate',
      startRate: 0,
      timeUnit: '1s',
      preAllocatedVUs: Math.max(1, Math.ceil(profile.max_vus / 4)),
      maxVUs: profile.max_vus,
      stages: profile.stages.map((s) => ({ duration: `${s.duration_s}s`, target: s.qps })),
    },
    planned,
    droppedLimit: Math.max(1, Math.floor(planned * 0.001)),
    seconds: profile.stages.reduce((s, x) => s + x.duration_s, 0),
  };
}

// checkSeed stops the run early when the seed is too small or its tokens expire before the run ends.
export function checkSeed(seconds, needVoters) {
  if (META.version !== 1) throw new Error('seed file version is not 1: run make perf-seed');
  const left = (Date.parse(META.expires_at) - Date.now()) / 1000;
  if (left < seconds + 60) {
    throw new Error(`seed tokens expire in ${Math.floor(left)} s, the run needs ${seconds + 60} s: run make perf-tokens`);
  }
  if (USERS.length - META.authors < needVoters) {
    throw new Error(`seed has ${USERS.length - META.authors} voters, the run needs ${needVoters}: raise seed.users and run make perf-seed`);
  }
}
