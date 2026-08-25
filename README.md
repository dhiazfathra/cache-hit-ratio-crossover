# cache-hit-ratio-crossover

**At what cache hit ratio does adding a cache stop paying for itself, and what does a
stampede cost?**

One read endpoint — a product joined to an aggregate over its reviews and an aggregate over its
stock — served three ways against the same Postgres, with the same SQL, the same pool settings
and **byte-identical JSON to the client**. The only thing that varies is whether a Redis cache
sits in front of that read, and whether concurrent misses on one key are coalesced.

| arm         | path         | what it does                                                   |
| ----------- | ------------ | -------------------------------------------------------------- |
| `nocache`   | `/read`      | every request goes to Postgres                                 |
| `cached`    | `/cached`    | cache-aside on Redis with a TTL, no coalescing                 |
| `coalesced` | `/coalesced` | the same, plus single-flight over concurrent misses on one key |

## The independent variable is skew. The hit ratio is an output.

The request stream is drawn from a Zipf-like power law over a 100 000-key product space. The
sweep moves the exponent `s` from 0 (uniform) to 2 (violently skewed). **Nothing in this repo
assumes a hit ratio from a skew.** Every cell reports the hit ratio the server actually
observed, counted from its own `X-Cache` header over the measured window, and every table
carries the skew and the measured hit ratio side by side.

## Method

- **Open loop only.** k6's `constant-arrival-rate` executor, never a closed-loop VU count, so a
  slower configuration shows up as latency instead of as a quietly reduced offered load. Every
  cell records offered, achieved and dropped, and `scripts/run.sh` refuses any sweep cell that
  achieved less than 99% of its offered rate or dropped more than 0.5% of its iterations.
- **The arrival rate is fixed across the sweep and the duration is derived from it**, never
  chosen first. A p99 is only as good as the number of observations in its top percentile, so
  the window must hold at least 20 000 requests to put 200 samples up there. At the offered
  1 200/s that is a 20 s measured window — plus a discarded 8 s warm-up, because a TTL cache
  needs a few TTL periods to reach steady state and measuring the fill would report a hit ratio
  biased down by it.
- **The gates apply to the baseline too.** The run opens with a calibration cell on the
  _uncached_ arm and aborts the whole matrix if that arm cannot hold the offered rate. A delta
  measured against a saturated control is worthless, and the control is the easiest cell to
  forget to check.
- **4 reps per cell**, rep 1 discarded as warm-up. The summary reports the spread of p99 across
  the kept reps and flags any cell whose reps disagree by more than 20%.
- **One variable per comparison.** The two arms of every sweep cell replay the
  byte-identical key stream, generated in Go from the recorded seed, so the arms differ in the
  cache and in nothing else.
- **Correctness gates the measurement.** Before any load is generated, `bench/parity_test.go`
  walks the **entire** 100 000-key space and asserts, byte for byte against a locally
  recomputed ground truth, the response from all three paths and from a cache re-read on both
  cached paths. Exact set arithmetic over the whole keyspace, never a sample. It also asserts
  that the re-reads really were served out of Redis, so a cache that silently stores nothing
  cannot pass as correct. No latency number is recorded for a configuration whose correctness
  has not been checked.
- **Fixed seed** (`20260825`), recorded. The dataset has no randomness at all: every planted
  value is a closed-form function of its coordinates, which is what lets the parity gate
  recompute the truth without reading the database.

## How total work is held constant

The cached paths store the marshalled response **verbatim** and return those bytes on a hit, so
a hit and a miss return identical bytes by construction rather than by convention. The parity
gate proves it over the whole keyspace, and `results/summary.md` independently flags any pair of
arms whose `data_received / http_reqs` diverges by more than 1%.

## The stampede arm

Every request on ONE key, at 2 000/s, `cached` against `coalesced`.

A stampede is worth roughly `arrival rate x fill latency`: it is the window during which a fill
is in flight that lets concurrent requests pile onto the same missing key. This dataset's read
returns in about 0.4 ms out of Postgres' buffers, so **at a fast origin there is almost nothing
to coalesce** — which is a result, and is why a `fill 0` row is measured and reported. A second
pair of rows adds a synthetic 50 ms origin latency in front of the fill, **identically on both
arms**, so the mechanism is visible at a fill cost typical of a real origin (a cross-region
call, a heavyweight search query). That knob parameterises the comparison; it is never a
difference between the arms.

Origin reads in the stampede table come from the **server's own counter**, not from k6's miss
count. A miss is a request that found no cache entry; under single-flight many of those share
one origin read, so counting misses as origin reads would credit coalescing with nothing at all.
This was measured, not assumed: a smoke run showed 221 misses against 216, and only the
database-query counter separated the arms.

## What this does NOT test

- **A Postgres that has to touch disk.** The 693 MB dataset fits inside `shared_buffers`, and
  the parity gate warms all of it immediately before the sweep. The read under test costs about
  0.4 ms, not the 5-50 ms a cold or larger-than-RAM origin would cost. This is the
  **conservative** case for caching: the smaller the origin's advantage over Redis, the higher
  the hit ratio has to climb before the cache pays. A slower origin moves the crossover down,
  and the tables here carry the per-path costs needed to place your own.
- **Eviction.** The cache is bounded by its TTL, not by its size: Redis is given far more memory
  than the working set and `noeviction`, so an accidental overflow is a loud error rather than a
  quiet change to the hit ratio. Cache capacity as a fraction of the keyspace is a second, real
  knob that this sweep does not turn.
- **A realistic popularity process.** The keyspace has a fixed popularity ranking for the whole
  run, independent draws per arrival, no temporal drift, no correlation between neighbouring
  ids, and no burstiness beyond what independent draws produce. Real hot keys move, and they
  arrive in bursts. The distribution is also the _continuous_ power law's inverse CDF floored to
  an integer, not the exact discrete zeta distribution — immaterial here because the measured
  hit ratio, not the analytic one, is what gets reported.
- **Cache invalidation.** Entries expire; nothing writes. There is no write path, no
  write-through, no read-your-writes requirement, and therefore no staleness window beyond the
  TTL.
- **Anything distributed.** One node, loopback networking inside one Docker network, no replicas,
  no network partition, no failover, laptop thermals.
- **Node 22.** There is no JavaScript build step in this repo; the k6 script runs inside the
  pinned k6 image, which carries its own runtime.

## Pinned image digests

Everything is pinned by content digest, not by tag:

| image                | digest                                                                    |
| -------------------- | ------------------------------------------------------------------------- |
| `postgres:18-alpine` | `sha256:d3e1620b530c944afa6e887d22eb899824da68e19c52024bf98f5220c88a65b2` |
| `redis:7.2-alpine`   | `sha256:ccd6aa8d45ff3f033d6fa15b8cc1a50579f65c89f38cf9bb607a954c4f2128ed` |
| `grafana/k6`         | `sha256:5221b620a4f874faff6e32ba597aa667c058391fe4898b1c6f6377f062c6cdec` |
| `golang:1.27-alpine` | `sha256:4c9fe60190a2a3350ddc51de80d0224b8a6698d12bdfc999fee45ea9d6c46dbc` |
| `alpine:3.21`        | `sha256:48b0309ca019d89d40f670aa1bc06e426dc0931948452e8491e3d65087abc07d` |

k6 runs from the pinned image _inside_ the compose network rather than on the host, so the
measurement path does not include the host-to-VM port-forwarding proxy — which on macOS is
noisier than the difference being measured.

## Dataset

100 000 products, 40 reviews and 10 stock rows each — 4 000 000 + 1 000 000 rows, 693 MB. The
read is one round trip returning one ~180-byte row: small result, non-trivial per-key work, the
archetypal cache candidate.

## Headline

See [`results/summary.md`](results/summary.md), regenerated by every run.

## Machine

Apple M1 Pro, 8 cores, 16 GB RAM, macOS (Darwin 25.6.0). Docker via OrbStack 29.4.0, Linux VM
capped at 8 CPU / 8 GB RAM. Go 1.27, k6 from the pinned `grafana/k6` image.

## Quickstart

```bash
git clone https://github.com/dhiazfathra/cache-hit-ratio-crossover
cd cache-hit-ratio-crossover
make bench
```

`make bench` builds the image, brings Postgres and Redis up, seeds the fixed-seed dataset,
generates the key streams, asserts every path against planted truth over the whole keyspace,
measures the calibration cell, the skew sweep and the stampede arms inside a single exclusive
benchmark-lock window, writes `results/summary.md`, and brings the stack down with
`docker compose down -v`.

Re-run it to resume: any cell whose result file already exists is skipped, so a single failed
cell can be deleted and re-measured on its own. Target a subset without touching the rest:

```bash
SKEWS="1.0 1.2" ARMS=cached ./scripts/run.sh
```

Progress is machine-checkable rather than eyeballed from a log tail — a silent log and a
finished log look identical:

```bash
./scripts/heartbeat.sh status results   # exit 0 live, 2 stalled, 3 no run
```

```bash
make test   # go test ./...
make lint   # golangci-lint run
```

## Decision

[`docs/adr/0001-cache-hit-ratio-crossover.md`](docs/adr/0001-cache-hit-ratio-crossover.md).
