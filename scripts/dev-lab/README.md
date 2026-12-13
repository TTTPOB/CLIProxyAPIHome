# Local Home lab

From the Home repository on Linux:

```sh
python3 scripts/dev-lab/run.py
```

Use Python 3.10+, Bash, the Go toolchain specified in `go.mod`, a C compiler for cgo, and `sha256sum`. To build the embedded UI, check out `Home-Management-Center` next to this repository and install Bun and Node.js. The script reuses installed UI dependencies or runs `bun install --frozen-lockfile` in the temporary copy. Go may fetch missing modules. On a cold panel cache, `scripts/cpa-panel/panel.sh` needs authenticated `gh` to download the pinned official release and verifies its SHA-256 before serving it. Tool caches persist across runs.

1. Wait for `PASS`. Open the HMC URL and connect to its own origin using the key in the printed temporary file. The script does not print the key. Use a private browser window without saved connections and do not enter real accounts.
2. Check Quota: one healthy credential and one exhausted credential. Recollect to exercise the dynamically loaded `probe` fixture again. The provider URL points to loopback port 1. No CPA inference node is started.
3. Check usage and request events for the **last hour**. `研发助手` has three requests, `Build bot` two, and the unnamed client one. Each request has 280 tokens. Change a display name to check how historical rows render. Restart for a fresh dataset.
4. Open the CPA URL for the independent official panel. Its server only serves static files. Use the **HMC origin**, not the CPA origin, as the Home API address. The official UI does not gain support for custom plugin providers from this lab.
5. Press Ctrl+C to stop both listeners and remove the temporary database, keys, binaries and build trees. SIGTERM also triggers cleanup. Do not force-kill the launcher.

## Smoke tests

```sh
# Build from the current working trees, check, and exit.
python3 scripts/dev-lab/run.py --check

# Exercise a trusted Linux artifact without rebuilding or replacing its embedded HMC.
python3 scripts/dev-lab/run.py --check --home-binary /absolute/path/to/home
```

The second command still builds the fixture and seed helper from this Home checkout. Use the matching source revision and a binary with dynamic plugin support. Omit `--check` for an interactive session. Both modes verify the HTML endpoints, quota summary after collection, persisted request count, and client names joined to usage by ID. They do not automate browser rendering or invoke inference. If the CPA panel fails to start, run `bash scripts/cpa-panel/panel.sh` separately to diagnose the release download or checksum, then stop it before retrying.