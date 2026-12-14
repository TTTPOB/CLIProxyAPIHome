# Defer a separate management panel deployment

- Status: Deferred
- Date: 2026-12-14
- Decision maker: Agent (deployment alternative); Human approved the current embedded release and idle restart

## Context

HMC is an independent frontend repository and browser application. It is not a separate production service. The [fork release workflow](261213-fork-ci.md) pins the frontend revision and embeds the HTML entry points and hashed assets in Home. The running unit does not set MANAGEMENT_STATIC_PATH. Updating a legacy static directory cannot supersede a matching embedded entry.

## Decision and rationale

Keep the embedded deployment for the account analysis release. This feature adds a V8 statistics endpoint, so an external panel would not avoid this Home restart. The tested archive remains a single deployable unit for backup, version checks and rollback. Restart Home only after verifying current in-flight coverage and idle counters; leave the enrolled node running. This can still interrupt new requests while Home starts.

## Alternatives and reconsideration

If UI-only releases become frequent or their interruptions are unacceptable, consider configuring MANAGEMENT_STATIC_PATH once in the managed Home unit. This requires an initial restart, but Home then opens the HTML and assets from disk on each request. The override takes precedence and is not a per-file fallback to the embedded bundle. Deploy a complete compatible set, keep prior hashed assets for open tabs, publish entry points last and include the external version in verification, backup and rollback. A separate web server is not required. A separate origin or reverse proxy adds routing and access-control work without a benefit for this single-host deployment.