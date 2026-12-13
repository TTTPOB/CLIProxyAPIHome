# SQLite usage overview: query cost and row order

2026-12-13 · Home v1.3.2-fork1 (001dede) · Synthetic data, not production timings.

The widest part of the read was expensive even before Go grouped the rows. Forcing a table scan helped on scattered timestamps but barely helped when records arrived in time order. Neither observation establishes a SQLite throughput limit.

## From repeated queries to one pass

Earlier two-CPU WSL2 measurements on memory-backed storage, in seconds:

| Matching rows | Original overview | Combined queries | Shipped Go streaming |
| ---: | ---: | ---: | ---: |
| 40,000 | 7.69 | 6.28 | 1.45 |
| 600,000 | 139.14 | 117.61 | 21.27 |

Streaming retained exact percentiles. Peak RSS was about 74/119 MiB for one read and 87/170 MiB for two concurrent reads (40k/600k). For each size a 105.5 s load run included 1,055 writes, 1,055 dispatches and 105 heartbeats. Heartbeat p99 was 2.10/1.25 ms, with no fencing. These are not production latency guarantees.

The following experiments ran separately. Compare alternatives within a run, not absolute times across tables. See the [driver comparison](261213-sqlite-driver-benchmarks.md) for driver versions, fixture distribution and raw driver timings. The experiments below kept the existing driver and measured the repository method, not HTTP or rendering, except where explicitly testing a subset of the work.

## Query variants, scattered timestamps

Median seconds for the complete overview. The 40k baseline and each candidate had three paired measurements. The 600k baseline is matched to each candidate's rounds, not pooled across all seven baseline runs. All 15 JSON responses at each size were byte-identical within that size, including the exploratory runs.

| Change | 40k baseline → variant | 600k baseline → variant | 600k time saved | 600k Go allocation reduction |
| --- | ---: | ---: | ---: | ---: |
| Return fewer columns | 0.7943 → 0.7387 | 14.4717 → 13.7141 | 5.23% | 9.35% |
| Resolve credential aliases in a CTE | 0.7943 → 0.7660 | 14.0801 → 13.5318 | 3.89% | −0.01% |
| Load credential lookup in Go | 0.7943 → 0.6559 | 14.9871 → 12.5811 | 16.05% | 16.63% |

600k candidate seconds: fewer columns 13.9424, 13.4859; CTE 13.7359, 13.5007, 13.5318; Go lookup 12.2567, 12.5811, 18.1875. The last variant was not consistently faster. Its two reads need a shared snapshot. Narrowing the projection duplicated some user/key fallback rules. None of these variants was shipped.

## Does forcing a table scan help?

On tmpfs, use the 40k fixture from test commit 1e9672d with charges in multiples of 0.0001. Copy the database, reassign usage IDs in timestamp/ID order and remap the 28,444 linked charges. Keep the same 40,000 requests, indexes and query code. Pin to CPUs 12 and 14, GOMAXPROCS=2. Alternate default and NOT INDEXED in A/B/B/A/A/B order with GC before each read. EXPLAIN QUERY PLAN confirmed idx_usage_time_order versus SCAN usage. Median of three runs per cell, milliseconds:

| Row order | UTC window starting March 9, 2024 | Matches | Default index | Forced scan |
| --- | --- | ---: | ---: | ---: |
| Scattered | 06:00–07:00 | 1,074 | 23.18 | 34.24 |
| Time ordered | 06:00–07:00 | 1,074 | 17.90 | 30.86 |
| Scattered | 00:00 for 72 hours | 40,000 | 771.60 | 540.76 |
| Time ordered | 00:00 for 72 hours | 40,000 | 577.35 | 555.81 |

All 12 responses per window matched (SHA-256 prefixes 33fd759ba0ff and 98924194ce25 respectively for the short and full windows). The full-window scan saved 30% on scattered rows but only 4% on ordered rows. It lost on both short windows. The production ordering and selectivity were not measured.

## What does the reader spend time on?

Separate run, ordered 40k database, full 72 hours, same CPU settings. Four passes in the order below. Rows.Next iterates through the driver without application-level Scan or grouping. Times in milliseconds; these are different workloads, not equivalent replacements or additive stages.

| Work | Four runs | Median |
| --- | --- | ---: |
| SQL count and sum of total tokens | 35.23, 27.36, 27.98, 26.73 | 27.67 |
| Iterate total tokens and latency | 39.08, 38.96, 35.64, 35.37 | 37.30 |
| Same two columns with overview joins requested | 104.55, 107.16, 101.50, 97.76 | 103.02 |
| Iterate full overview projection | 505.84, 629.84, 517.12, 511.18 | 514.15 |
| Complete overview | 718.59, 650.69, 611.12, 593.51 | 630.91 |

The wide iteration alone took about 81% of the complete read's median. This comparison does not isolate SQL expression evaluation, join planning, driver conversion or string allocation. It does not measure a persisted fact table, dictionary encoding, cached results or incremental aggregation. No speedup for those proposals was established.