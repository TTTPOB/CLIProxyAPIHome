# Defer materialized usage data and overview caching

- Status: Deferred
- Date: 2026-12-13
- Decision maker: Human

## Context

[Read experiments](../notes/261213-sqlite-overview-experiments.md) found substantial cost in returning wide rows. They did not benchmark a new storage layout or an incremental cache.

## Decision and rationale

Keep the [single-pass SQLite overview](261213-sqlite-streaming-overview.md) and current driver. The proposed changes are too large for the present need. Do not add a migration, a second representation of usage or a cache invalidation protocol now.

## Alternatives and reconsideration

A narrow fact table with individual or combined dimension IDs would require backfill and synchronization with billing corrections and changing identity mappings. Hourly in-memory aggregates with database revisions or persisted rollups would also need invalidation for late arrivals and exact percentile handling. Revisit with human approval if measured operational latency warrants the maintenance cost. Compare equivalent results, cold reads, write cost and extra storage before adopting any option.