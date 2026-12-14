# Sparse account usage trends

- Status: Accepted
- Date: 2026-12-14
- Decision makers: Human (account analysis), Agent (data contract and implementation)

## Context

The overview returns one overall trend and rankings, not a time series for each upstream credential. A client cannot reconstruct the series from top groups or a page of request records. Account, person and client key are independent: one key can change subscriptions and ownership.

## Decision and rationale

Expose an opt-in V8 management read with explicit half-open bounds, contiguous time buckets and sparse cells keyed by bucket, execution credential, billed user, client key and model. Use the statistics read pool and existing heavy-query budget. Resolve credential names from a small lookup, stream usage once and retain only populated cells. Return safe labels and stable IDs, never raw key values. Preserve unknown dimensions, use the overview's accounting token definition, and report priced request counts separately from booked amounts.

Do not add fields to the ordinary overview or issue one aggregate request per series or bucket. Limit the number of buckets and populated cells explicitly rather than silently dropping small series. This requires neither a schema migration nor new persisted data.

## Alternatives and reconsideration

Full record downloads increase exposure and bandwidth, and paginated reads do not provide a coherent total. Per-credential queries repeat the range scan. Keep the prior decision to defer materialization and overview caching. Reassess the granularity and limits if measured production windows routinely exceed the query budget or result bound.