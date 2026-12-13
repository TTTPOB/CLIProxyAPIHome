# Persist plugin quota through Home's collector

- Status: Accepted
- Date: 2026-12-13
- Decision maker: Agent (wire)

## Context

A successful synchronous plugin fetch could return two quota buckets while a subsequent snapshot read for the same API key returned unsupported, never and no windows. Scheduled probes previously required both a built-in provider and recent usage. A paused credential cannot generate that usage.

## Decision and rationale

Use the runtime SDK host's current provider selection for credentials without a built-in collector. Keep synchronous responses intact and use the same repository lease, conversion, completion, freshness and retry paths for the selected plugin's manual fetch, on-demand collection and scheduled collection. An explicit override to another provider or plugin is a preview, not an authoritative observation. Use the stored credential ID, never the provider name, for ownership. Replacing the API key or base URL under the same UUID invalidates the previous account's snapshot and block. The next collector pass reloads the gate and probes eligible plugin credentials again. Plugin probes and due checks for blocked or just-cleared credentials do not need recent usage. Retain the existing activity requirement for ordinary built-in probes.

Project only bucket facts into active-probe windows, keyed by group position and normalized window name. Treat a single group of duration windows as an account limit; named limits and multiple groups have unknown scope. Mark a lone member of the common 5h/7d pair partial. A missing bucket is not zero. An empty or invalid response fails the probe without replacing last-known values. The v8.1.23 SDK decodes required remainingFraction into a non-pointer float: a malformed bucket missing this field cannot be distinguished from an explicit zero. Plugins must omit unobserved buckets. A reset bounds freshness, not proof of recovery.

## Alternatives and reconsideration

A separate plugin database or UI polling the upstream would duplicate lease, expiry and recovery policy. Reusing Codex identities would mix unrelated credentials and formats. Do not infer model scope from a display name or persist arbitrary plugin payloads. Revisit the mapping if the SDK adds explicit scope, stable group IDs, presence-aware ratios or provider-specific completeness metadata.
