# Results

Reps kept per cell: 2-3 (rep 1 discarded as warm-up). Executor: constant-arrival-rate, open loop.

Offered rate: 1200/s. Measured window 20s after a discarded 8s warm-up. VUs 64-512.

Skew is the independent variable; the hit ratio on each row is MEASURED from the server's `X-Cache` header over the measured window.

## Skew sweep: does the cache pay?

| skew | measured hit ratio | nocache p50 ms | cached p50 ms | dp50 % | nocache p99 ms | cached p99 ms | dp99 % | p99 spread | achieved/offered |
| ---- | ------------------ | -------------- | ------------- | ------ | -------------- | ------------- | ------ | ---------- | ---------------- |
| 0    | 0.058              | 0.55           | 0.69          | +27%   | 11.27          | 11.58         | +3%    | 15%        | 100.0%           |
| 0.6  | 0.148              | 0.57           | 0.67          | +16%   | 11.35          | 13.17         | +16%   | 25% !      | 99.9%            |
| 0.8  | 0.303              | 0.57           | 0.62          | +8%    | 12.13          | 10.80         | -11%   | 7%         | 100.0%           |
| 0.9  | 0.416              | 0.52           | 0.56          | +8%    | 11.14          | 11.73         | +5%    | 32% !      | 99.9%            |
| 1    | 0.540              | 0.56           | 0.55          | -2%    | 9.24           | 10.64         | +15%   | 36% !      | 99.9%            |
| 1.2  | 0.758              | 0.53           | 0.47          | -13%   | 9.89           | 9.64          | -2%    | 37% !      | 100.0%           |
| 1.5  | 0.918              | 0.53           | 0.40          | -24%   | 10.45          | 8.01          | -23%   | 62% !      | 99.9%            |
| 2    | 0.978              | 0.53           | 0.34          | -35%   | 10.65          | 8.05          | -24%   | 33% !      | 99.9%            |

## Crossover

- **p50: the cache starts paying for itself at a measured hit ratio of about 0.51** (bracketed by cells at 0.42 and 0.54).
- **p99: the cache starts paying for itself at a measured hit ratio of about 0.24** (bracketed by cells at 0.15 and 0.30).

## Load taken off the database

| skew | measured hit ratio | nocache DB queries/s | cached DB queries/s | reduction |
| ---- | ------------------ | -------------------- | ------------------- | --------- |
| 0    | 0.058              | 1200                 | 1131                | -6%       |
| 0.6  | 0.148              | 1200                 | 1021                | -15%      |
| 0.8  | 0.303              | 1200                 | 836                 | -30%      |
| 0.9  | 0.416              | 1199                 | 700                 | -42%      |
| 1    | 0.540              | 1200                 | 552                 | -54%      |
| 1.2  | 0.758              | 1200                 | 291                 | -76%      |
| 1.5  | 0.918              | 1200                 | 98                  | -92%      |
| 2    | 0.978              | 1200                 | 26                  | -98%      |

## Stampede: every request on one key

Offered rate 2000/s, all of it on key 1, window 20s, TTL 5s. With perfect coalescing one fill per TTL period is the floor: about 4 origin reads for the whole window, whatever the arrival rate.

`fill ms` is a synthetic origin latency added in front of the cache fill, identically on both arms. It is a parameter of the comparison, not a difference between the arms: a stampede is worth rate x fill latency, and this dataset's own read returns in about 0.4 ms, so fill 0 measures what a stampede costs when the origin is already fast.

| fill ms | arm         | p50 ms | p99 ms  | hit ratio | origin reads in window | x coalescing floor | achieved/offered |
| ------- | ----------- | ------ | ------- | --------- | ---------------------- | ------------------ | ---------------- |
| 0       | `cached`    | 0.45   | 10.26   | 0.9990    | 41                     | 10.2x              | 99.7%            |
| 0       | `coalesced` | 0.45   | 8.22    | 0.9991    | 4                      | 1.0x               | 99.9%            |
| 50      | `cached`    | 0.44   | 32.40 ! | 0.9911    | 355                    | 88.8x              | 99.5%            |
| 50      | `coalesced` | 0.45   | 15.43 ! | 0.9917    | 4                      | 1.0x               | 99.6%            |

- **fill 0 ms**: coalescing removed 90.2% of the origin reads (41 to 4 over 20s, a floor of 4) and moved p99 from 10.26 ms to 8.22 ms.
- **fill 50 ms**: coalescing removed 98.9% of the origin reads (355 to 4 over 20s, a floor of 4) and moved p99 from 32.40 ms to 15.43 ms.

## Flags

- sweep cached skew=0 fill=0ms: only 2 kept reps (of 3) — the load gate refused the rest, so this cell's spread is measured over fewer reps than the others
- sweep cached skew=0.6 fill=0ms: only 2 kept reps (of 3) — the load gate refused the rest, so this cell's spread is measured over fewer reps than the others
- sweep cached skew=0.8 fill=0ms: only 2 kept reps (of 3) — the load gate refused the rest, so this cell's spread is measured over fewer reps than the others
- sweep cached skew=0.9 fill=0ms: only 2 kept reps (of 3) — the load gate refused the rest, so this cell's spread is measured over fewer reps than the others
- sweep cached skew=2 fill=0ms: only 2 kept reps (of 3) — the load gate refused the rest, so this cell's spread is measured over fewer reps than the others
- sweep nocache skew=0.9 fill=0ms: only 2 kept reps (of 3) — the load gate refused the rest, so this cell's spread is measured over fewer reps than the others
- skew 0.6: kept reps disagree by 25% at p99
- skew 0.9: kept reps disagree by 32% at p99
- skew 1: kept reps disagree by 36% at p99
- skew 1.2: kept reps disagree by 37% at p99
- skew 1.5: kept reps disagree by 62% at p99
- skew 2: kept reps disagree by 33% at p99
- stampede cached fill=50ms: kept reps disagree by 135% at p99
- stampede coalesced fill=50ms: kept reps disagree by 31% at p99

A `!` in a table cell means that row tripped a spread flag. Cells refused by the gate in `scripts/run.sh` are absent rather than reported.
