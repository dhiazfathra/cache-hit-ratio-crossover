#!/usr/bin/env bash
# One command: build, seed and verify (all lock-free), then the whole skew sweep
# and the stampede arms inside a single exclusive benchmark-lock window.
#
# Re-run it to resume: any cell whose result file already exists is skipped, so a
# single failed cell can be deleted and re-measured on its own.
#
#   SKEWS="1.0 1.2" ARMS=cached ./scripts/run.sh
set -euo pipefail
cd "$(dirname "$0")/.."

REPS=${REPS:-4} # rep 1 is warm-up and is discarded at analysis time
# The independent variable. Hit ratio is an OUTPUT, measured per cell from the
# server's X-Cache header, never inferred from these numbers.
SKEWS=${SKEWS:-"0.0 0.6 0.8 0.9 1.0 1.2 1.5 2.0"}
ARMS=${ARMS:-"nocache cached"}

# Arrival rate is fixed across every cell of the sweep: it is not the variable,
# and it interacts with the hit ratio through rate x TTL. Duration is DERIVED
# from it, not chosen first: a p99 needs samples in its top percentile, so the
# window must hold at least MIN_SAMPLES/0.01 requests. At 1200/s, 20s puts
# 24 000 requests in the window and ~240 of them above the p99 — enough that one
# transient stall cannot decide the number.
RATE=${RATE:-1200}
DUR=${DUR:-20s}
WARM=${WARM:-8s} # discarded: the TTL cache needs a few periods to reach steady state
MIN_SAMPLES=${MIN_SAMPLES:-200}
# preAllocatedVUs:maxVUs. Sized to what is actually in flight, NOT padded "to be
# safe": each k6 VU gets its own copy of the replayed key stream, so a 400 000
# key file at 256 preallocated VUs put the k6 container well over a gigabyte and
# it was killed mid-cell. At 1 200/s against a ~1 ms response only a handful of
# requests are ever in flight; the ceiling is what stops a transient stall from
# cascading.
VUS=${VUS:-64}
MAXVUS=${MAXVUS:-512}

# The stampede arms: every request on ONE key, driven hard enough that the
# window after each TTL expiry contains many concurrent misses.
# A stampede is worth rate x fill-latency. This dataset's read returns in about
# 0.4 ms from Postgres' buffers, so at fill 0 there is next to nothing to
# coalesce -- which is itself a result, and is why fill 0 is measured. FILL_MS=50
# adds a synthetic origin latency to the fill, identically on both arms, so the
# mechanism is visible at a fill cost typical of a real origin.
STAMPEDE_ARMS=${STAMPEDE_ARMS:-"cached coalesced"}
STAMPEDE_FILLS=${STAMPEDE_FILLS:-"0 50"}
STAMPEDE_RATE=${STAMPEDE_RATE:-2000}
STAMPEDE_DUR=${STAMPEDE_DUR:-20s}
STAMPEDE_MAXVUS=${STAMPEDE_MAXVUS:-8192}
HOT=${HOT:-1}

# Progress is machine-checkable, not eyeballed from a log tail: a silent log and
# a finished log look identical. `scripts/heartbeat.sh status results` is the
# authority on whether this run is live (exit 0) or stalled (exit 2).
# shellcheck source=scripts/heartbeat.sh
. "$(dirname "$0")/heartbeat.sh"

APP=http://127.0.0.1:18091
LOCK=${LOCK:-/tmp/expbrief/benchlock.sh}
ME=cache-hit-ratio-crossover
mkdir -p results/raw

# Every call out to the stack carries its own timeout. `|| true` would not help:
# it fires on a nonzero exit, never on a command that never returns.
appcurl() { curl -fsS --max-time 15 "$@"; }

healthy() { appcurl "$APP/healthz" >/dev/null 2>&1; }
require_healthy() {
	healthy && return 0
	echo "UNHEALTHY before $*: restoring stack" >&2
	docker compose ps --format '{{.Service}} {{.State}} {{.Status}}' >&2
	docker compose up -d >/dev/null
	for _ in $(seq 90); do
		healthy && return 0
		sleep 1
	done
	echo "stack did not recover; aborting" >&2
	return 1
}

# ---- lock-free preparation -------------------------------------------------
# One calibration cell, plus the sweep, plus the stampede -- and 3 pre-sweep
# steps, which are counted so seeding and the parity walk tick like any other
# long step rather than looking like a hang.
hb_init "$((3 + 1 + REPS * $(echo "$SKEWS" | wc -w) * $(echo "$ARMS" | wc -w) + REPS * $(echo "$STAMPEDE_FILLS" | wc -w) * $(echo "$STAMPEDE_ARMS" | wc -w)))"

hb_cell "prepare:seed"
docker compose up -d --build postgres redis
docker compose run --rm seed
hb_tick
docker compose up -d --build app
for _ in $(seq 90); do
	healthy && break
	sleep 1
done
healthy || {
	echo "app never became healthy" >&2
	hb_done "prepare:seed" fail
	exit 1
}
hb_done "prepare:seed" ok

# The key streams, generated in Go with the recorded seed so both arms of every
# comparison replay the byte-identical sequence of keys.
# The key stream only has to cover one cell: the warm-up's draws plus the
# measured window's. Every VU holds its own copy of it, so generating ten times
# what a cell consumes costs memory in the load generator and buys nothing.
KEYCOUNT=${KEYCOUNT:-40000}
hb_cell "prepare:keystreams"
# shellcheck disable=SC2086 # SKEWS is a deliberate word-split list
go run ./cmd/keys load/keys "$KEYCOUNT" $SKEWS
hb_done "prepare:keystreams" ok

# Correctness gates the measurement window: the whole keyspace, every path,
# byte-identical to planted truth. No latency number is recorded before this
# passes.
hb_cell "prepare:parity-gate"
appcurl -X POST "$APP/reset" >/dev/null
# The parity walk is a multi-minute step, so it ticks while it works.
(
	while sleep 20; do hb_tick; done
) &
ticker=$!
if go test ./bench -run TestEveryKeyMatchesPlantedTruthOnEveryPath -count=1 -timeout 30m -v 2>&1 | tail -5 &&
	go test ./bench -run TestOutOfRangeKeysRejected -count=1; then
	kill "$ticker" 2>/dev/null
	hb_done "prepare:parity-gate" ok
else
	kill "$ticker" 2>/dev/null
	hb_done "prepare:parity-gate" fail
	echo "parity gate failed; refusing to measure" >&2
	exit 1
fi

# ---- exclusive measurement window -----------------------------------------
if [ -x "$LOCK" ]; then
	got=""
	for _ in $(seq 1 12); do
		if "$LOCK" acquire "$ME"; then
			got=yes
			break
		fi
		echo "still queued: $("$LOCK" status); re-issuing acquire"
	done
	[ -n "$got" ] || {
		echo "lock not acquired after 12 attempts; re-run to resume"
		exit 1
	}
	release() { "$LOCK" release "$ME"; }
else
	echo "WARNING: $LOCK missing, measuring without the shared lock" >&2
	release() { :; }
fi

for _ in $(seq 1 30); do
	ps -eo args | grep -Ei '[k]6 run|[v]egeta|[w]rk |[b]akeoff' >/dev/null || break
	echo "foreign load generator still running; waiting"
	sleep 10
done

# gate: refuse a cell that was not actually measured at the offered rate, that
# lost requests, or that is too short for its own p99 to mean anything. Applied
# to EVERY cell including the no-cache baseline, which is what every delta is
# measured against.
gate() {
	python3 - "$1" "$MIN_SAMPLES" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
need = int(sys.argv[2])
off, got = d["offered_total"], d["reqs"]
bad = []
if d["failed"]:
    bad.append(f"{d['failed']} failed requests")
if got * 0.01 < need:
    bad.append(f"{got} requests puts only {got*0.01:.0f} samples above p99, need {need}")
# The sweep must be a clean open loop: a cell that did not achieve its offered
# rate is a saturated cell, and saturation is not the variable being swept.
# The stampede is the one deliberate exception -- an uncoalesced stampede
# collapsing IS the measurement -- so a shortfall there is RECORDED, not
# refused, and summarize.py prints achieved/offered so it cannot hide.
if d["mode"] != "stampede":
    if got < 0.99 * off:
        bad.append(f"achieved {got} < 99% of offered {off} (open loop broke down)")
    if d["dropped"] > 0.005 * off:
        bad.append(f"dropped {d['dropped']} iterations (> 0.5% of {off})")
if bad:
    print("; ".join(bad), file=sys.stderr)
    sys.exit(1)
print(json.dumps({k: d[k] for k in
    ("mode","arm","skew","fill_ms","rep","reqs","rps_achieved","dropped","hit_ratio","p50_ms","p99_ms")}))
PY
}

merge_stats() { # rawfile statsfile
	python3 - "$1" "$2" <<'PY'
import json, sys
raw, stats = sys.argv[1], sys.argv[2]
d = json.load(open(raw))
d["server"] = json.load(open(stats))
json.dump(d, open(raw, "w"), indent=2)
PY
}

# Every call into the stack carries an explicit wall-clock ceiling. `|| true`
# only fires on a returned nonzero exit and is no guard at all against a command
# that never returns -- a sibling experiment lost 88 minutes to exactly that.
# K6_TIMEOUT is generous relative to WARM+DUR so a slow-but-working cell is not
# killed, and small enough that a wedged one cannot eat the lock window.
K6_TIMEOUT=${K6_TIMEOUT:-300}
k6run() {
	timeout "$K6_TIMEOUT" docker compose run --rm -T k6 run --quiet /work/load/read.js "$@" 2>/dev/null
}

cell() { # out mode arm skew rate dur rep [fill_ms] [maxvus]
	local out=$1 mode=$2 arm=$3 skew=$4 rate=$5 dur=$6 rep=$7 fill=${8:-0} mvus=${9:-$MAXVUS}
	local label
	label=$(basename "$out" .json)
	hb_cell "$label"
	if [ -s "$out" ]; then
		echo "skip $out (already measured)"
		hb_done "$label" skip
		return 0
	fi
	require_healthy "$mode/$arm/skew=$skew rep$rep" || {
		hb_done "$label" fail
		return 1
	}
	hb_tick
	# Reset before every cell: a cold cache and zeroed server counters, so the
	# cell's db_queries are its own.
	appcurl -X POST "$APP/reset" >/dev/null
	local tmp="$out.tmp" st="$out.stats"
	if ! k6run -e MODE="$mode" -e ARM="$arm" -e SKEW="$skew" -e RATE="$rate" \
		-e DUR="$dur" -e WARM="$WARM" -e VUS="$VUS" -e MAXVUS="$mvus" \
		-e HOT="$HOT" -e FILL_MS="$fill" -e REP="$rep" >"$tmp"; then
		rm -f "$tmp"
		echo "FAILED $mode/$arm/$skew rep$rep: k6 exited nonzero (or hit the ${K6_TIMEOUT}s ceiling)" >&2
		hb_done "$label" fail
		return 1
	fi
	hb_tick
	appcurl "$APP/stats" >"$st"
	merge_stats "$tmp" "$st"
	rm -f "$st"
	if gate "$tmp"; then
		mv "$tmp" "$out"
		hb_done "$label" ok
	else
		rm -f "$tmp"
		echo "REFUSED $mode/$arm/$skew rep$rep (see gate output above)" >&2
		hb_done "$label" fail
		return 1
	fi
}

# Calibration gate, run first and on the baseline: if the uncached arm cannot
# hold the offered rate then every delta in the matrix is measured against a
# saturated control, and the run must stop rather than report it.
echo "== calibration: nocache at ${RATE}/s =="
rm -f results/raw/calib.json
cell results/raw/calib.json sweep nocache 0.0 "$RATE" "$DUR" 0 0 "$MAXVUS" || {
	echo "CALIBRATION FAILED: the uncached baseline cannot sustain ${RATE}/s." >&2
	echo "Lower RATE (and raise DUR to keep >= $MIN_SAMPLES samples above p99) and re-run." >&2
	hb_finish
	release
	exit 1
}

echo "== skew sweep =="
for rep in $(seq "$REPS"); do
	for skew in $SKEWS; do
		for arm in $ARMS; do
			cell "results/raw/sweep_${arm}_s${skew}_rep${rep}.json" \
				sweep "$arm" "$skew" "$RATE" "$DUR" "$rep" || true
		done
	done
done

echo "== stampede: all load on key $HOT at ${STAMPEDE_RATE}/s =="
for rep in $(seq "$REPS"); do
	for fill in $STAMPEDE_FILLS; do
		for arm in $STAMPEDE_ARMS; do
			cell "results/raw/stampede_${arm}_f${fill}_rep${rep}.json" \
				stampede "$arm" 0.0 "$STAMPEDE_RATE" "$STAMPEDE_DUR" "$rep" \
				"$fill" "$STAMPEDE_MAXVUS" || true
		done
	done
done

hb_finish
release

# ---- lock-free analysis ----------------------------------------------------
python3 scripts/summarize.py >results/summary.md
# The repo's commit gate checks markdown formatting and does not read
# .prettierignore, so a freshly generated summary would block every commit.
# Formatting it here keeps generation and the gate in agreement.
npx --yes prettier --write results/summary.md >/dev/null 2>&1 || true
cat results/summary.md

docker compose down -v
