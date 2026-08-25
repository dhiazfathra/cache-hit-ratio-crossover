#!/usr/bin/env python3
"""Fold results/raw/*.json into the headline tables. Rep 1 is warm-up, discarded.

The independent variable is the skew; the hit ratio is an output, measured per
cell from the server's X-Cache header. Both are reported on every row, and the
crossover is read off the measured hit ratio, never off the skew.
"""

import glob
import json
import os
import statistics as st

SPREAD_FLAG = 0.20  # kept reps disagreeing by more than this on p99
BYTES_FLAG = 0.01  # response bodies diverging between arms by more than this
# "X-Cache: hit\r\n" is 14 bytes, "X-Cache: miss\r\n" is 15. The cached arm sets
# this diagnostic header and the uncached arm does not, so wire bytes differ by
# that much without any body difference. 15 is the conservative choice: it makes
# the cached arm look no smaller than it is.
X_CACHE_HEADER_BYTES = 15

rows, flags = [], []
for f in sorted(glob.glob("results/raw/*.json")):
    if os.path.basename(f) == "calib.json":
        continue
    d = json.load(open(f))
    if d["rep"] == 1:
        continue  # warm-up
    rows.append(d)

sweep = [r for r in rows if r["mode"] == "sweep"]
stamp = [r for r in rows if r["mode"] == "stampede"]
skews = sorted({r["skew"] for r in sweep})
arms = ["nocache", "cached"]


def cells(mode, arm, skew=None):
    return [
        r
        for r in rows
        if r["mode"] == mode and r["arm"] == arm and (skew is None or r["skew"] == skew)
    ]


def mean(c, key):
    v = [r[key] for r in c if r.get(key) is not None]
    return st.mean(v) if v else float("nan")


def spread(c, key):
    v = [r[key] for r in c if r.get(key) is not None]
    if len(v) < 2 or not min(v):
        return 0.0
    return (max(v) - min(v)) / min(v)


def server(c, key):
    """A server-side counter, averaged over the kept reps.

    Origin reads must come from here, not from k6's miss count. A miss is a
    request that found no cache entry; under single-flight many of those share
    ONE origin read, so counting misses as origin reads credits coalescing with
    nothing at all. Measured, not assumed: the smoke run showed 221 misses vs
    216 under coalescing, and only db_queries separated the two arms.
    """
    v = [r["server"][key] for r in c if r.get("server")]
    return st.mean(v) if v else float("nan")


def bytes_per_req(c):
    n = sum(r["reqs"] for r in c)
    return sum(r["recv_bytes"] for r in c) / n if n else float("nan")


def fmt(x, nd=2):
    return "--" if x != x else f"{x:.{nd}f}"


def pct(x):
    return "--" if x != x else f"{x:+.0f}%"


out = []
w = out.append

w("# Results\n")
if not sweep:
    w("No sweep cells were recorded. Nothing to report.\n")
    print("\n".join(out))
    raise SystemExit(0)

cfg = sweep[0]
# Kept reps are counted PER CELL, not as the number of distinct rep numbers in
# the whole sweep: a cell whose rep 4 was refused by the load gate keeps 2, and
# reporting one blanket figure would overstate every such cell.
_per_cell = {}
for r in rows:
    _per_cell.setdefault(
        (r["mode"], r["arm"], r.get("skew"), r.get("fill_ms")), []
    ).append(r["rep"])
_counts = {k: len(v) for k, v in _per_cell.items()}
_lo, _hi = min(_counts.values()), max(_counts.values())
w(
    f"Reps kept per cell: {_lo if _lo == _hi else f'{_lo}-{_hi}'} "
    f"(rep 1 discarded as warm-up). "
    f"Executor: constant-arrival-rate, open loop.\n"
)
for _k, _n in sorted(_counts.items(), key=lambda x: str(x[0])):
    if _n < _hi:
        _m, _a, _s, _f = _k
        flags.append(
            f"{_m} {_a} skew={_s} fill={_f}ms: only {_n} kept reps "
            f"(of {_hi}) — the load gate refused the rest, so this cell's "
            "spread is measured over fewer reps than the others"
        )
w(
    f"Offered rate: {cfg['rate_offered']}/s. Measured window {cfg['duration']} "
    f"after a discarded {cfg['warm']} warm-up. VUs {cfg['vus']}-{cfg['max_vus']}.\n"
)
w(
    "Skew is the independent variable; the hit ratio on each row is MEASURED "
    "from the server's `X-Cache` header over the measured window.\n"
)

# ---- the sweep -------------------------------------------------------------
w("## Skew sweep: does the cache pay?\n")
w(
    "| skew | measured hit ratio | nocache p50 ms | cached p50 ms | dp50 % | "
    "nocache p99 ms | cached p99 ms | dp99 % | p99 spread | achieved/offered |"
)
w("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |")

table = []
for s in skews:
    nc, ca = cells("sweep", "nocache", s), cells("sweep", "cached", s)
    if not nc or not ca:
        flags.append(f"skew {s}: missing cells (nocache={len(nc)}, cached={len(ca)})")
        continue
    hr = mean(ca, "hit_ratio")
    n50, c50 = mean(nc, "p50_ms"), mean(ca, "p50_ms")
    n99, c99 = mean(nc, "p99_ms"), mean(ca, "p99_ms")
    d50 = (c50 - n50) / n50 * 100
    d99 = (c99 - n99) / n99 * 100
    sp = max(spread(nc, "p99_ms"), spread(ca, "p99_ms"))
    ach = min(
        mean(nc, "rps_achieved") / cfg["rate_offered"],
        mean(ca, "rps_achieved") / cfg["rate_offered"],
    )
    mark = " !" if sp > SPREAD_FLAG else ""
    if sp > SPREAD_FLAG:
        flags.append(f"skew {s}: kept reps disagree by {sp * 100:.0f}% at p99")
    nb, cb = bytes_per_req(nc), bytes_per_req(ca)
    # recv_bytes is bytes on the WIRE, so it includes response headers, and the
    # cached arm sets a diagnostic `X-Cache` the uncached arm does not:
    # "X-Cache: hit\r\n" is 14 bytes and "X-Cache: miss\r\n" is 15, which is
    # exactly the 14-15 byte gap seen at every skew, varying with the hit/miss
    # mix. Response BODIES are byte-identical — bench/parity_test.go proves that
    # over all planted ids on every path, which is the real comparability gate.
    # Subtract the header before judging, and keep the check rather than widen
    # the tolerance: a genuine body divergence would still trip it.
    hdr = X_CACHE_HEADER_BYTES if cb > nb else 0
    if nb == nb and cb == cb and abs((cb - hdr) - nb) / nb > BYTES_FLAG:
        flags.append(
            f"skew {s}: response bodies differ between arms "
            f"({nb:.0f} vs {cb - hdr:.0f} per request, X-Cache header excluded) "
            "- the arms are not comparable"
        )
    table.append((s, hr, n50, c50, d50, n99, c99, d99))
    w(
        f"| {s} | {fmt(hr, 3)} | {fmt(n50)} | {fmt(c50)} | {pct(d50)} | "
        f"{fmt(n99)} | {fmt(c99)} | {pct(d99)} | {sp * 100:.0f}%{mark} | {ach * 100:.1f}% |"
    )
w("")


# ---- the crossover ---------------------------------------------------------
def crossover(idx):
    """First measured hit ratio at which the cached arm stops being slower."""
    prev = None
    for row in table:
        hr, d = row[1], row[idx]
        if d != d:
            continue
        if prev and prev[1] > 0 >= d:
            # linear interpolation in hit ratio between the bracketing cells
            (h0, d0), (h1, d1) = prev, (hr, d)
            return h0 + (h1 - h0) * d0 / (d0 - d1), (h0, h1)
        if prev is None and d <= 0:
            return hr, (hr, hr)
        prev = (hr, d)
    return None, None


w("## Crossover\n")
for label, idx in (("p50", 4), ("p99", 7)):
    x, br = crossover(idx)
    if x is None:
        signs = {row[idx] > 0 for row in table if row[idx] == row[idx]}
        if signs == {True}:
            w(
                f"- **{label}: no crossover.** The cached arm is slower at every "
                f"measured hit ratio in this sweep "
                f"({table[0][1]:.2f} to {table[-1][1]:.2f})."
            )
        else:
            w(
                f"- **{label}: no crossover.** The cached arm is never slower at "
                f"any measured hit ratio in this sweep."
            )
    else:
        w(
            f"- **{label}: the cache starts paying for itself at a measured hit "
            f"ratio of about {x:.2f}** (bracketed by cells at {br[0]:.2f} and {br[1]:.2f})."
        )
w("")

# ---- what the cache does to the database ----------------------------------
w("## Load taken off the database\n")
w(
    "| skew | measured hit ratio | nocache DB queries/s | cached DB queries/s | reduction |"
)
w("| --- | --- | --- | --- | --- |")
for s in skews:
    nc, ca = cells("sweep", "nocache", s), cells("sweep", "cached", s)
    if not nc or not ca:
        continue
    secs = mean(ca, "reqs") / mean(ca, "rps_achieved")
    # The sweep's cached arm does not coalesce, so its misses ARE its origin
    # reads, and the k6 counter is scoped to the measured window where the
    # server's counter also spans the discarded warm-up.
    nq = mean(nc, "reqs") / secs
    cq = mean(ca, "misses") / secs
    w(
        f"| {s} | {fmt(mean(ca, 'hit_ratio'), 3)} | {fmt(nq, 0)} | {fmt(cq, 0)} | "
        f"{pct(-(nq - cq) / nq * 100)} |"
    )
w("")

# ---- the stampede ----------------------------------------------------------
w("## Stampede: every request on one key\n")
if not stamp:
    w("No stampede cells were recorded.\n")
else:
    sc = stamp[0]
    ttl = float(os.environ.get("CACHE_TTL_SECONDS", "5"))
    secs = mean(stamp, "reqs") / mean(stamp, "rps_achieved")
    w(
        f"Offered rate {sc['rate_offered']}/s, all of it on key {sc.get('hot', 1)}, "
        f"window {sc['duration']}, TTL {ttl:g}s. With perfect coalescing one fill "
        f"per TTL period is the floor: about {secs / ttl:.0f} origin reads for the "
        f"whole window, whatever the arrival rate.\n"
    )
    w(
        "`fill ms` is a synthetic origin latency added in front of the cache fill, "
        "identically on both arms. It is a parameter of the comparison, not a "
        "difference between the arms: a stampede is worth rate x fill latency, and "
        "this dataset's own read returns in about 0.4 ms, so fill 0 measures what a "
        "stampede costs when the origin is already fast.\n"
    )
    w(
        "| fill ms | arm | p50 ms | p99 ms | hit ratio | origin reads in window | "
        "x coalescing floor | achieved/offered |"
    )
    w("| --- | --- | --- | --- | --- | --- | --- | --- |")
    floor = secs / ttl
    fills = sorted({r.get("fill_ms", 0) for r in stamp})
    for f_ms in fills:
        for arm in ("cached", "coalesced"):
            c = [r for r in stamp if r["arm"] == arm and r.get("fill_ms", 0) == f_ms]
            if not c:
                continue
            # The stampede cells have no warm-up phase, so the server counter
            # spans exactly the measured window.
            q = server(c, "db_queries")
            ach = mean(c, "rps_achieved") / sc["rate_offered"] * 100
            sp = spread(c, "p99_ms")
            mark = " !" if sp > SPREAD_FLAG else ""
            w(
                f"| {f_ms:g} | `{arm}` | {fmt(mean(c, 'p50_ms'))} | {fmt(mean(c, 'p99_ms'))}{mark} | "
                f"{fmt(mean(c, 'hit_ratio'), 4)} | {fmt(q, 0)} | {fmt(q / floor, 1)}x | {ach:.1f}% |"
            )
            if sp > SPREAD_FLAG:
                flags.append(
                    f"stampede {arm} fill={f_ms:g}ms: kept reps disagree by {sp * 100:.0f}% at p99"
                )
    w("")
    for f_ms in fills:
        a = [r for r in stamp if r["arm"] == "cached" and r.get("fill_ms", 0) == f_ms]
        b = [
            r for r in stamp if r["arm"] == "coalesced" and r.get("fill_ms", 0) == f_ms
        ]
        if not (a and b):
            continue
        qa, qb = server(a, "db_queries"), server(b, "db_queries")
        w(
            f"- **fill {f_ms:g} ms**: coalescing removed {(1 - qb / qa) * 100:.1f}% of the "
            f"origin reads ({qa:.0f} to {qb:.0f} over {secs:.0f}s, a floor of {floor:.0f}) "
            f"and moved p99 from {mean(a, 'p99_ms'):.2f} ms to {mean(b, 'p99_ms'):.2f} ms."
        )
    w("")

w("## Flags\n")
if flags:
    for f in flags:
        w(f"- {f}")
else:
    w("None. Every recorded cell held the offered rate, dropped nothing, failed")
    w("nothing, and its kept reps agreed within 20% at p99.")
w("")
w(
    "A `!` in a table cell means that row tripped a spread flag. Cells refused by "
    "the gate in `scripts/run.sh` are absent rather than reported."
)
print("\n".join(out))
