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

A frontend-only implementation is possible. For a donut alone, `GET /usage/aggregates?group_by=credential` can return the distribution in one page for the current account count. A seven-day chart at hourly resolution would require around 168 independent aggregate queries (more for partial edges and pagination), before drilling into users, client keys or models. The aggregate API groups by one dimension at a time; independent totals do not reconstruct their intersections.

Downloading records and grouping locally preserves more detail but moves the cost and exposure to the browser. With the current caps, 500,000 records would require at least 50 export requests (10,000 rows each) or 2,500 record requests (200 rows each). These are illustrative bounds, not production measurements. Independently paginated reads can also drift while new records arrive. Consider these alternatives for a small, fixed window or a distribution without drill-down.
 Keep the prior decision to defer materialization and overview caching. Reassess the granularity and limits if measured production windows routinely exceed the query budget or result bound.