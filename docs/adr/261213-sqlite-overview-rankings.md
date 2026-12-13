# Share model rankings in the SQLite usage overview

Status: Superseded by [SQLite streaming overview](261213-sqlite-streaming-overview.md)

Date: 2026-12-13

Decision maker: Agent

## Context

Isolating readers protects the Home writer but does not reduce the cost of a usage overview. SQLite grouped the same filtered requests by model twice, once for the busiest models and once for those with the most accounting tokens. Each ranking then requested its own P95 values, even for models present in both lists.

## Decision and rationale

Materialize only the model aggregates in one SQLite statement. Rank that set twice, retaining each top ten and its existing ordering. Use the existing percentile query once for the union of selected IDs. A populated pair of rankings now needs two statements instead of four, without retaining raw requests in Go. Other rankings, billing, time buckets, PostgreSQL, API fields and database schema stay unchanged.

## Alternatives and reconsideration

A single-pass Go prototype was substantially faster on synthetic data but duplicated billing and calendar logic. It changed low-order decimal amounts and failed two DST fall-back comparisons. Do not ship that implementation. Moving only ranking percentiles to Go increased allocations without a consistent enough benefit to justify the added memory per reader.

Reconsider a broader rewrite if long ranges remain a bottleneck and a candidate can preserve decimal totals, ranking order, timezone boundaries and exact percentiles under concurrent reads within the Home memory budget.