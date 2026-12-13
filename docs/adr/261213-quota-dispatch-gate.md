# Use native quota observations to exclude exhausted credentials

- Status: accepted
- Date: 2026-12-13
- Decision maker: Agent

## Context

A credential can be valid but have no account quota left. The existing scheduler handles model-local cooldowns, and Home already persists quota observations. A scheduling plugin can return ExcludeCandidates, but schedulerAuthCandidates supplies only the credential ID, provider, priority, status and sanitized attributes. The plugin does not receive the native snapshot transaction or the operator's ClearQuotaCooldown callback.

## Decision

Persist the dispatch decision, blocking window identities and operator-clear timestamp in the existing quota_snapshot row (schema and portable snapshot version 22). Keep the version 16–21 quota row shape for older backups. Use the current collector's next_probe_at, leases and failure backoff. The earliest known future reset among exhausted account windows replaces the normal freshness schedule, even when the display expires sooner. Operators can still force a probe. In particular, neither reset time nor snapshot expiry alone proves recovery.

Restrict the new gate to explicit account windows from the plugin adapter and Codex base limits. Do not infer credential exhaustion from a generic 429, a failed query, a model-specific limit, a missing window or optional native spending buckets. A positive reading releases only its own window. A sparse weekly header therefore cannot undo a five-hour block.

The scheduler merges a local index of blocked credential IDs into candidate exclusions before selection, for every model. Load it at startup, refresh it after committed probes and Codex usage observations, and reconcile shared-database changes on the collector tick. Remote Home instances can lag until the next tick. Dispatch does not query the database or call a provider.

A full native cooldown reset (including the compatibility endpoint and successful Codex credit flows) clears this gate, invalidates outstanding probe ownership, fences older observations, and makes the snapshot due for recollection. It does not spend credits, change manual disablement or erase historic windows. Model-only clears leave account limits intact. The existing auth-state mutation runs first; if the quota reset then fails the caller receives an error and can repeat the reset.

## Rationale and alternatives

Reusing the native snapshot and scheduler avoids duplicate collection, separate persistence, and changes to balancing, weights or affinity policy. A plugin-only gate would need a new read/reset contract. Mutating the credential's disabled flag would conflate operator intent with a temporary limit. Treating every 429 as credential exhaustion would incorrectly block unrelated models. Current upstream feedback cannot reliably distinguish those cases.

## Reconsider when

Revisit feedback classification if the node protocol carries verified credential-wide quota errors and retry timing. Revisit synchronization if cross-Home changes require immediate delivery, or window identity if providers add stable identifiers for changing limit groups.
