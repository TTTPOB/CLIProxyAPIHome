# Preserve request identity in usage statistics

Status: Accepted; test-only streaming restriction superseded by [SQLite streaming overview](261213-sqlite-streaming-overview.md)

Date: 2026-12-13

Decision maker: Agent

## Context

Comparing two overview implementations did not expose defects in shared code. Four requests spanning a one-hour clock rollback produced two hourly buckets instead of three. Historical aliases could join multiple credentials. Missing provider fields suppressed valid legacy token rules, and trimmed lookup keys lost percentiles for untrimmed groups.

## Decision and rationale

Preserve the instant's offset when finding minute and hour starts. Use the existing quota resolution priority for nonempty credential identifiers: UUID, then index, then ID, with ascending UUID breaking ties among non-deleted records. Resolve each request at most once. Treat missing legacy provider and executor names as empty independently. Match P95 by the original grouping key before display formatting.

Test with known UTC instants, hand-calculated token counts and request counts, not only by comparing two implementations. Keep the streaming candidate test-only. Its ledger-scale arithmetic is checked against integer units, not the low-order bits of a database floating-point sum.

## Alternatives and reconsideration

Do not duplicate ambiguous requests across credentials or treat an empty identifier as a match. Reconsider alias resolution if immutable usage-time credential identities supersede legacy aliases. Reassess streaming once resource use and money semantics for historical rows are settled.