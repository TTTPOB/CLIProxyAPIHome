# SQLite driver comparison for usage overview reads

2026-12-13 · CLIProxyAPIHome `v1.3.2-fork1` (`001dedef0435a4dc6465ab2ae54f981ddd5ab2c3`)

## Decision

Keep the current driver. At 600,000 rows, native mattn reduced median time from 14.809 s to 9.846 s (1.50×). Direct modernc reached 11.150 s (1.33×) without CGO. Neither result establishes that driver replacement should take priority over query work. The native C option would need a 100× speedup on the complete overview read to justify a switch for this deployment. Writes are relatively infrequent here and were not benchmarked. This threshold is a deployment preference, not a claim about other SQLite applications.

## End-to-end repository results

Each row covers four fresh processes. Wall time and process CPU time are medians in seconds. Speedup is the baseline median divided by the candidate median at the same size. Peak RSS is the largest process high-water mark through the query, in MiB; it includes runtime and driver startup. Go allocations are median cumulative MiB allocated during the query, not live memory and not C heap allocations.

| Rows | Driver | SQLite | Wall (s) | Speedup | CPU (s) | Peak RSS (MiB) | Go allocations (MiB) |
| ---: | --- | --- | ---: | ---: | ---: | ---: | ---: |
| 40,000 | Current | 3.41.2 | 1.175 | 1.00× | 1.210 | 74.3 | 38.7 |
| 40,000 | modernc | 3.54.1 | 0.857 | 1.37× | 0.886 | 69.3 | 35.8 |
| 40,000 | ncruces | 3.55.0 | 1.004 | 1.17× | 1.051 | 74.5 | 103.2 |
| 40,000 | mattn | 3.55.0 | 0.715 | 1.64× | 0.748 | 67.1 | 30.7 |
| 600,000 | Current | 3.41.2 | 14.809 | 1.00× | 15.222 | 118.5 | 596.9 |
| 600,000 | modernc | 3.54.1 | 11.150 | 1.33× | 11.482 | 114.0 | 554.1 |
| 600,000 | ncruces | 3.55.0 | 13.806 | 1.07× | 14.341 | 116.1 | 1565.7 |
| 600,000 | mattn | 3.55.0 | 9.846 | 1.50× | 10.222 | 110.5 | 477.3 |

## What changed

All copies used Go 1.26.10 on Linux amd64 and GORM 1.31.1. The overview, filtering and trend code was identical. Only temporary builds changed dependencies and connection wiring. SQLite versions below came from `sqlite_version()` on the actual reader.

- **Current**: `github.com/glebarez/go-sqlite` v1.21.2 using `modernc.org/sqlite` v1.23.1, with `github.com/glebarez/sqlite` v1.11.0. The Home build allows CGO; the SQLite driver itself is Go.
- **modernc**: `modernc.org/sqlite` v1.64.0 directly, CGO disabled. The existing GORM dialect was adapted to the driver and error types; `_time_format=sqlite` preserves timestamp binding.
- **ncruces**: `github.com/ncruces/go-sqlite3` v0.39.0, CGO disabled. Its connector retained the existing GORM dialect, used deferred transactions and SQLite time decoding, and bound timestamps in the existing database format.
- **mattn**: `github.com/mattn/go-sqlite3` v1.14.54 with its bundled SQLite C engine and `gorm.io/driver/sqlite` v1.6.0, CGO enabled. The reader used the driver's equivalent connection options.

These are whole-stack comparisons. Engine versions and time binding differ, so the ratios cannot be attributed solely to Go versus C.

## Measurement protocol

1. Use an AMD Ryzen 7 7840HS under WSL2. Pin each process to logical CPUs 12 and 14 with `GOMAXPROCS=2`. Run one driver at a time. Rotate the starting driver each round in the order Current, modernc, ncruces, mattn.
2. Reuse two file-backed SQLite databases on tmpfs. The smaller contains 40,000 usage records and 28,444 charges. The larger repeats that distribution 15 times (600,000 records, 426,660 charges), changing unique identifiers but preserving dimension sizes and index definitions. Amounts use multiples of 0.0001. Timestamps are scattered within the selected window, unlike an append-ordered production history.
3. Open the primary and the production read-only pool. Verify WAL, `synchronous=NORMAL`, `query_only=1`, 30 s busy timeout and a five-connection reader cap. Only one overview runs at a time. Run GC, then time `Repository.UsageObservabilityOverview` over `[2024-03-09 00:00, 2024-03-12 00:00)` UTC with hourly buckets. Include SQL execution, row decoding, grouping and exact percentiles. Exclude opening the pool, HTTP, JSON encoding and validation.
4. Check 72 buckets, count conservation and the integer sum of charges at eight decimal places. On the smaller database also compare a 06:15–07:45 UTC same-day window to literal SQL timestamps. Compare the entire serialized result to the first Current run for each size. All 32 runs matched byte for byte.

## Raw elapsed seconds in round order

| Rows | Driver | 1 | 2 | 3 | 4 |
| ---: | --- | ---: | ---: | ---: | ---: |
| 40,000 | Current | 1.2660 | 1.2970 | 1.0426 | 1.0840 |
| 40,000 | modernc | 0.8626 | 0.8508 | 1.0209 | 0.8204 |
| 40,000 | ncruces | 0.9839 | 1.0241 | 1.0119 | 0.9969 |
| 40,000 | mattn | 0.9621 | 0.7023 | 0.6759 | 0.7283 |
| 600,000 | Current | 15.0025 | 14.6153 | 14.3497 | 17.0216 |
| 600,000 | modernc | 11.2657 | 11.6076 | 11.0346 | 10.8043 |
| 600,000 | ncruces | 15.5061 | 13.6451 | 13.9677 | 12.9003 |
| 600,000 | mattn | 11.1934 | 9.7275 | 9.7522 | 9.9395 |

The sample measures read performance with synthetic data and memory-backed storage. It does not measure physical disk latency, concurrent writes, general driver compatibility or improvements from changing the joins. Evaluate query rewrites separately against the unchanged driver.
