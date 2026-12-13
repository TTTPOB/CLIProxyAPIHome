# Use the official CPA panel as a second local Home client

- Status: accepted, local development only
- Date: 2026-12-13
- Decision makers: human (two clients, one Home); agent (release pin and test harness)

## Context and decision

HMC displays Home's stored quota snapshots. To inspect Codex manual reset credits, run the [official standalone panel v1.29.6](https://github.com/router-for-me/Cli-Proxy-API-Management-Center/releases/tag/v1.29.6) separately and connect both clients to the same Home v8 management API. This does not start another CPA backend or change Home's bundled UI, routes or deployment.

The tag resolves to [34951f8](https://github.com/router-for-me/Cli-Proxy-API-Management-Center/commit/34951f816c2f55b736616b24c2e8e5e14c7af3d4). The launcher checks the [release asset](https://api.github.com/repos/router-for-me/Cli-Proxy-API-Management-Center/releases/assets/858792755) SHA-256 on every run: `d3fdd62f5d33c3fd78fd0d40d14661671789381e67be424bb6280f6b1cc9521f`. It uses `gh` for the first download and caches only `management.html` under `$XDG_CACHE_HOME/cpa-panel/v1.29.6` (default `~/.cache/cpa-panel/v1.29.6`).

## Local use

From the Home repository, run `bash scripts/cpa-panel/panel.sh test` for the isolated check. It requires Go, `playwright-cli`, and an English browser profile (`PLAYWRIGHT_CONFIG` defaults to `~/.config/playwright-cli/default.json`). No running Home, management key or provider account is needed.

For interactive use with a development Home, run `bash scripts/cpa-panel/panel.sh serve` (Python 3), then open <http://127.0.0.1:3001/management.html>. Select **Change**, enter the same Home origin as HMC (e.g. `http://127.0.0.1:8327`, without `/v8/management`), enter the development management key and log in. Set `PORT` to change the panel port. Stop the static server with Ctrl+C.

**Only the test is isolated.** In interactive mode, refreshing Codex quota requests live upstream data through Home's `/v8/management/requests/api-call`, not the HMC snapshot API. Confirming a reset can spend a credit. To inspect without redeeming, select a credit in **Reset quota** and choose **Cancel**.

## Evidence and limits

The browser test serves the unchanged release and a temporary SQLite-backed Home router on different loopback ports. It checks unauthenticated rejection, real login via `/config` and two fake Codex entries from `/credentials`. Only these reads and their preflights can reach Home. Browser interception synthesizes the `status_code`, `header`, and `body` envelope for Codex usage and credit-list reads, blocks other requests, and checks that choosing the second credit and cancelling sends no redemption or cooldown reset. It does not exercise token substitution, subscription lookup, actual upstream transport, redemption, post-redemption cooldown clearing or other panel features.

## Rationale and alternatives

A pinned static release keeps the Codex workflow reproducible without vendoring a large bundle, maintaining another UI fork, or duplicating account state in a second backend. Tracking latest would silently change the tested contract. Revisit the pin when Home v8, Codex credit semantics or the upstream panel change; rerun the isolated check before adopting a new digest. Production hosting requires a separate decision.
