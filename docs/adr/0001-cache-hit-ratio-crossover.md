# 0001 — Measure the cache hit ratio; never infer it from the skew

## Status

Accepted.

## Date

2026-08-25

## Context

The recurring argument about putting Redis in front of a Postgres read is conducted in
assumptions. Somebody estimates a hit ratio from a guess about traffic skew, multiplies it by a
guess about the origin's cost, and the cache ships. When it does not help, the diagnosis is
usually "the hit ratio must be lower than we thought" — which is a confession that nobody
measured it.

Two things need separating and are usually conflated:

1. **Skew** is what you can observe about your traffic. It is an input.
2. **Hit ratio** is what your cache configuration makes of that skew. It is an output, and it
   depends on the TTL, the capacity, the arrival rate and the keyspace as much as on the skew.

A cache is not free on a miss: the miss path pays a Redis round trip and a `SET` on top of the
origin read it was going to do anyway. So there is a hit ratio below which the cache is a net
loss, and the interesting question is where it sits — which cannot be answered by a model whose
key input is the number you were trying to predict.

The stampede question is adjacent and is also usually argued from assumption: single-flight
coalescing is treated as unambiguously good, without anyone asking how much it actually saves.

## Decision

Sweep the skew; **measure** the hit ratio per cell from the server's own `X-Cache` header over
the measured window; report both on every row; and read the crossover off the measured hit ratio
rather than off the skew.

Supporting decisions, each of which cost something:

- **The arrival rate is fixed and the duration is derived from it.** Every cell must hold at
  least 20 000 requests so that 200 samples sit above its p99. Choosing a duration first is how
  a p99 becomes a coin flip on one transient stall.
- **The gates apply to the uncached baseline too.** The run opens with a calibration cell on the
  no-cache arm and aborts the entire matrix if it cannot hold the offered rate. Every delta in
  the sweep is measured against that arm.
- **Correctness gates the measurement window.** The whole keyspace, every path, asserted byte
  for byte against a locally recomputed ground truth before any load is generated. Exact set
  arithmetic, never a sample.
- **Origin reads are counted by the server, not inferred from misses.** Under single-flight many
  misses share one origin read.
- **The stampede gets an explicit, symmetric origin-latency knob.** A stampede is worth roughly
  `arrival rate x fill latency`, and this dataset's read returns in about 0.4 ms, so at a fast
  origin there is nothing to coalesce. Rather than pretend otherwise or quietly slow one arm, a
  synthetic 50 ms fill latency is applied identically to both arms and labelled as what it is.

## Alternatives considered

**Model the hit ratio analytically and measure only latency.** Rejected: the analytic hit ratio
is the quantity most likely to be wrong, and it was — the first smoke run measured 0.72 where
the model said 0.40, and the discrepancy turned out to be a harness defect (k6's
`iterationInTest` is scoped to the scenario, so the measured phase replayed the keys the warm-up
had just cached). A design that trusted the model would have shipped that defect as a finding.

**Use Redis `maxmemory` + `allkeys-lru` and sweep capacity instead of skew.** Rejected as the
primary knob, and it is the honest gap in this experiment. Capacity as a fraction of the
keyspace is a real second dimension, but sizing it predictably means fighting Redis' per-key
memory accounting, and the per-entry overhead on a 180-byte value is large enough that the
intended capacity and the achieved capacity would differ by more than the effect being measured.
TTL-bounded cache-aside is also the more common real configuration. The cost is that this sweep
says nothing about eviction, which the README states.

**Sweep the origin's cost as well, to place the crossover for slow origins.** Rejected on
budget: it multiplies the matrix, and the per-path costs the sweep already reports let a reader
place their own origin. The consequence is that the crossover reported here is specific to a
~0.4 ms origin.

**Close the loop with a fixed VU count.** Rejected outright. A closed loop converts a slower
configuration into less offered load, which would hide the very crossover the experiment exists
to find.

**A hand-rolled load generator.** Rejected. The failure mode is well known and specific:
producers that sleep for the interval _after_ awaiting each request have a real period of
`interval + latency`, which silently collapses the offered rate. k6's `constant-arrival-rate`
executor keeps an absolute schedule and reports dropped iterations, and the run gates on both.

## Consequences

Good:

- The crossover is stated against a measured hit ratio, so a reader can compare it to their own
  cache's measured hit ratio rather than to a guess about their traffic.
- Two harness defects were caught by the discipline rather than shipped as findings: the
  scenario-scoped key-stream index, and misses being mistaken for origin reads.
- The parity gate makes "the cache is faster" a claim about identical bytes. It runs in 42 s
  over 500 000 responses, so there is no excuse to skip it.

Bad, and accepted:

- **The origin is fast.** The 693 MB dataset fits in `shared_buffers` and the parity gate warms
  all of it immediately beforehand, so the read under test costs about 0.4 ms rather than the
  5-50 ms a cold or larger-than-RAM origin costs. This is the conservative case for caching and
  it pushes the crossover _up_: a slower origin makes the cache pay at a lower hit ratio. The
  number here is not transferable to a disk-bound origin.
- **Eviction is untested.** The cache is bounded by TTL only.
- **The popularity process is static.** A fixed ranking, independent draws, no drift, no
  burstiness. Real hot keys move and arrive in bursts, and both would change the hit ratio a
  given skew produces.
- **The stampede's headline number depends on a synthetic knob.** The 50 ms fill latency is
  honest and symmetric, but it is a stand-in for a real slow origin, not a measurement of one.
- **The whole matrix runs for roughly 45 minutes** on a machine shared with other experiments,
  under an exclusive lock. Resumability and per-cell skip-if-exists were not optional.
