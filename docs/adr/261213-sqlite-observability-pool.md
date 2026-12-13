# Isolate SQLite observability reads from the Home control plane

- Status: Accepted
- Date: 2026-12-13
- Decision makers: Human (five-reader cap); Agent (pool implementation, routing and deferral of #226)

## Context

With a single Go `database/sql` connection, an expensive management query can
occupy the only connection long enough for a subscription heartbeat to time
out. The reproduction showed connection queueing. Home stayed running, and
no `SQLITE_BUSY` error was observed. SQLite's busy timeout applies to lock
contention after acquiring a connection; it cannot shorten this queue.

## Decision and rationale

Keep the existing single primary connection and heartbeat timings. After
migration, the Home server opens a separate pool of at most five readers for
selected read-only management queries, including usage statistics and request
history. This bounds concurrent scans without allowing extra writers. Core
operations, writes, and transaction-bound reads stay on their original
connection. PostgreSQL and in-memory SQLite retain their existing pools.

Resolve the main file through SQLite and open it with `mode=ro`. Verify WAL
rather than setting it on readers. Each new reader applies `query_only=1`,
`busy_timeout=30000` and `synchronous=NORMAL`. WAL allows a writer to commit
while readers retain their snapshots. File-backed reader setup failures stop
startup rather than silently restoring contention. Home closes readers before
closing the primary. One-shot import and export commands need no reader pool.

## Alternatives and reconsideration

Increasing the primary pool limit would also permit concurrent writes.
Extending heartbeat deadlines would leave the queue in place. Defer #226:
it addresses coordinator exit on `SQLITE_BUSY` or `SQLITE_LOCKED` with
multiple writers, a different failure mode. Revisit it if write-lock failures
are observed or the change lands upstream.

Monitor primary and reader wait times, disk load and WAL growth under long
scans. Revisit routing if control-plane delays persist; changing the five-reader
cap requires human approval.