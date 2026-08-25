/* global __ENV */
import http from "k6/http";
import exec from "k6/execution";
import { Counter } from "k6/metrics";

// One arm is one read path over the identical query and the identical response
// bytes. The only thing that varies is whether a cache sits in front of it and
// whether concurrent misses on one key are coalesced.
const PATHS = {
  nocache: "/read",
  cached: "/cached",
  coalesced: "/coalesced",
};

const MODE = __ENV.MODE || "sweep"; // sweep | stampede
const ARM = __ENV.ARM;
const SKEW = __ENV.SKEW || "0.0";
const RATE = Number(__ENV.RATE || 1200);
const WARM = __ENV.WARM || "8s";
const DUR = __ENV.DUR || "20s";
const VUS = Number(__ENV.VUS || 128);
const MAXVUS = Number(__ENV.MAXVUS || 1024);
const HOT = Number(__ENV.HOT || 1);
// Synthetic origin latency in front of a cache FILL, in ms. Only the stampede
// arms use it, and both of them use the same value, so it parameterises the
// comparison rather than differing between the arms.
const FILL_MS = Number(__ENV.FILL_MS || 0);
const DQ = FILL_MS > 0 ? `&d=${FILL_MS}` : "";
const BASE = `http://app:8080${PATHS[ARM]}`;

// The key stream is generated in Go with a fixed seed and replayed here, so
// both arms of a comparison see the byte-identical sequence of keys.
const KEYS =
  MODE === "sweep"
    ? JSON.parse(open(`/work/load/keys/s${SKEW.replace(".", "")}.json`))
    : null;

const hits = new Counter("cache_hits");
const misses = new Counter("cache_misses");

// A cell is a discarded warm-up phase followed by the measured phase, at the
// SAME arrival rate. The cache needs a few TTL periods to reach its steady
// state; measuring from a cold cache would report a hit ratio biased down by
// the fill, and the hit ratio is the reported quantity. The stampede cell has
// a single key and is warm after one request, so it has no warm-up phase.
const scenarios = {
  measure: {
    executor: "constant-arrival-rate",
    rate: RATE,
    timeUnit: "1s",
    duration: DUR,
    startTime: MODE === "sweep" ? WARM : "0s",
    preAllocatedVUs: VUS,
    maxVUs: MAXVUS,
  },
};
if (MODE === "sweep") {
  scenarios.warm = {
    executor: "constant-arrival-rate",
    rate: RATE,
    timeUnit: "1s",
    duration: WARM,
    startTime: "0s",
    preAllocatedVUs: VUS,
    maxVUs: MAXVUS,
  };
}

export const options = {
  discardResponseBodies: false,
  summaryTrendStats: ["avg", "min", "med", "p(95)", "p(99)", "max"],
  // Declaring thresholds on the scenario-tagged sub-metrics is what makes them
  // exist in handleSummary. Nothing here is meant to fail a run; the gates live
  // in scripts/run.sh, which can refuse a cell and delete its file.
  thresholds: {
    "http_req_duration{scenario:measure}": ["max>=0"],
    "http_reqs{scenario:measure}": ["count>=0"],
    "http_req_failed{scenario:measure}": ["rate>=0"],
    "dropped_iterations{scenario:measure}": ["count>=0"],
    "data_received{scenario:measure}": ["count>=0"],
  },
  scenarios,
};

// k6's `iterationInTest` is scoped to the SCENARIO, not to the test: it restarts
// at 0 in the measured phase. Indexing the key stream with it directly made the
// measured phase replay the exact keys the warm-up had just cached, which
// inflated the measured hit ratio (0.72 observed against 0.40 predicted for the
// same configuration). The measured phase is offset past the warm-up's draws so
// the two phases consume disjoint stretches of one continuous key stream.
const WARM_ITERS = MODE === "sweep" ? Math.round(RATE * durSeconds(WARM)) : 0;

export default function () {
  const i =
    exec.scenario.name === "measure"
      ? exec.scenario.iterationInTest + WARM_ITERS
      : exec.scenario.iterationInTest;
  const id = MODE === "sweep" ? KEYS[i % KEYS.length] : HOT;
  const res = http.get(`${BASE}?id=${id}${DQ}`);
  // Hit ratio is an OUTPUT: it is counted from the server's own X-Cache header
  // on the responses that landed inside the measured window, never assumed from
  // the skew.
  if (exec.scenario.name === "measure") {
    const c = res.headers["X-Cache"];
    if (c === "hit") hits.add(1);
    else if (c === "miss") misses.add(1);
  }
}

export function handleSummary(data) {
  const m = data.metrics["http_req_duration{scenario:measure}"].values;
  const reqs = data.metrics["http_reqs{scenario:measure}"].values;
  const failed = data.metrics["http_req_failed{scenario:measure}"];
  const dropped = data.metrics["dropped_iterations{scenario:measure}"];
  const recv = data.metrics["data_received{scenario:measure}"];
  const h = hitsOf(data, "cache_hits");
  const ms = hitsOf(data, "cache_misses");
  const secs = durSeconds(DUR);
  const line = {
    mode: MODE,
    arm: ARM,
    skew: MODE === "sweep" ? Number(SKEW) : null,
    fill_ms: FILL_MS,
    rep: Number(__ENV.REP || 0),
    rate_offered: RATE,
    warm: MODE === "sweep" ? WARM : null,
    key_offset: WARM_ITERS,
    duration: DUR,
    vus: VUS,
    max_vus: MAXVUS,
    reqs: reqs.count,
    rps_achieved: reqs.count / secs,
    offered_total: Math.round(RATE * secs),
    dropped: dropped ? dropped.values.count : 0,
    failed: failed ? failed.values.passes : 0,
    hits: h,
    misses: ms,
    hit_ratio: h + ms > 0 ? h / (h + ms) : null,
    p50_ms: m.med,
    p95_ms: m["p(95)"],
    p99_ms: m["p(99)"],
    avg_ms: m.avg,
    max_ms: m.max,
    recv_bytes: recv ? recv.values.count : 0,
    url: `${BASE}?id=<key>${DQ}`,
  };
  return { stdout: JSON.stringify(line, null, 2) + "\n" };
}

function hitsOf(data, name) {
  const sub = data.metrics[`${name}{scenario:measure}`] || data.metrics[name];
  return sub ? sub.values.count : 0;
}

function durSeconds(d) {
  const m = /^(\d+(?:\.\d+)?)(ms|s|m)$/.exec(d);
  if (!m) throw new Error(`unparseable duration ${d}`);
  const n = Number(m[1]);
  return m[2] === "ms" ? n / 1000 : m[2] === "m" ? n * 60 : n;
}
