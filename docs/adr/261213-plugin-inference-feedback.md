# Do not infer credential exhaustion from CPA plugin usage failures

Status: Accepted for CPA v8.1.23; protocol extensions deferred
Date: 2026-12-13
Decision maker: Agent

## Context

The reference Responses bridge replaces HTTP 429 bodies with “Responses upstream rejected request”. It emits a response.failed or error SSE frame as payload and closes normally after a complete terminal event. A client can see an error that the usage reporter does not see.

Even when a plugin supplies a structured error, the plugin ABI is not the Home usage protocol. In CPA v8.1.23, internal/pluginhost/rpc_client.go and stream_bridge.go retain the scope and retry delay locally. The executor adapter publishes failures through internal/runtime/executor/helps/usage_helpers.go. Its failFromErrorsWithRules preserves selected classifications such as request_scoped, but neither credential_quota nor transient_rate_limit. The SDK usage.Failure and internal/redisqueue/plugin.go failDetail carry status, body and optional code, not the retry delay or scope flag. sdk/cliproxy/service_home.go sends the queued bytes via LPushUsage. Home's internal/respserver passes the payload to RecordUsagePayload.

## Decision and rationale

Keep existing model-level backoff for unclassified 429s. Do not extend Home's result type or promote these errors to credential-wide cooldown. A temporary 30-second limit and an hour-long credential exhaustion with the same message serialize identically. A bare SSE failure frame can even serialize as success. Neither a guessed deadline nor matching English text can restore the missing distinction. Use independently verified quota windows for credential-wide decisions.

## Evidence

Run from the Home repository root:

~~~sh
sh internal/home/testdata/check-cpa-feedback.sh
go test -count=1 -run '^TestPluginUsageFeedbackScope$' ./internal/home
~~~

The first command tests a disposable copy of the resolved CPA module, using synthetic decoded RPC errors and SSE chunks, the actual stream observer, usage reporter and queue serializer. It does not run a gateway, HTTP server or RESP connection. The second replays the relevant serialized fields through Home and checks selection for two models and recovery after model backoff.

## Alternatives and reconsideration

Revisit when a gateway distinguishes credential quota from transient limits, closes failed streams with structured error_detail, and CPA forwards a normalized fail.code plus an optional retry_after_seconds. Then test both paths again, account for delayed replay when deriving recovery time, and keep legacy payloads model-scoped. Triggering a forced probe for every 429 is also deferred: on-demand deduplication only coalesces overlapping jobs. A probe hint would require per-credential throttling and respect for probe failure backoff.
