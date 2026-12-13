# Stream SQLite usage overviews

Status: Accepted

Date: 2026-12-13

Decision makers: Human (SQLite-only streaming, no fallback and money tolerance), Agent (implementation)

## Context

[Sharing model rankings](261213-sqlite-overview-rankings.md) reduced duplicate work but a large filtered overview still scanned and grouped the same requests repeatedly. [Independent checks](261213-usage-overview-identity.md) exposed issues in both the first prototype and the existing queries. Calendar and identity fixes now have independent regression tests.

## Decision and rationale

Use the [whole-overview function boundary](261213-usage-overview-dispatch.md). SQLite streams one filtered query and aggregates totals, live metrics, trend buckets and rankings together. PostgreSQL retains native aggregation. This supersedes the SQLite model-ranking strategy and the earlier test-only restriction, not the identity or calendar rules.

Reuse the record scope, token expressions, identity resolution, calendar boundaries and result conversions. Keep exact nonnegative latency samples for nearest-rank percentiles. Memory therefore grows with request count and distinct groups, even though raw rows are released. The existing read pool and HTTP concurrency limits still apply.

Sum ledger-scale amounts as integer units when representable. For historical values outside that contract use compensated summation. Check hand-calculated charges exactly; when comparing against SQL REAL sums tolerate less than half a ledger unit only for amounts. Keep nil distinct from zero.

## Alternatives and reconsideration

Do not keep the old SQLite overview as a fallback, switch or production comparison path. Independent aggregates, realtime and PostgreSQL queries retain their own contracts. Revisit memory use if measured concurrent workloads approach the service budget. Approximate percentiles would require a separate product decision.