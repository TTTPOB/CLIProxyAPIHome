# Dispatch usage overviews by function type

Status: Accepted; SQLite implementation updated by [SQLite streaming overview](261213-sqlite-streaming-overview.md)

Date: 2026-12-13

Decision makers: Human (function type and SQLite-only optimization), Agent (implementation)

## Context

SQLite can benefit from a different execution plan than PostgreSQL. Both serve the same overview request. Choosing a backend only after computing the summary would prevent an implementation from sharing a scan across the summary and rankings.

## Decision and rationale

Use one internal function type for the entire overview. The repository selects the database, binds the request context and dispatches to the dialect-specific function. Both currently call a shared SQL summary helper. PostgreSQL keeps its existing queries; SQLite can replace its execution strategy without modifying PostgreSQL or the HTTP contract.

## Alternatives and reconsideration

A method per section prescribes separate work that a backend may combine. A strategy object adds no value for this one operation. Revisit an interface if more operations require shared backend state or a common lifecycle. No streaming prototype is enabled by this decision.