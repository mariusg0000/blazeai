# Auto-update

WHAT: Background startup check for a newer GitHub release; verified download and in-place binary replacement, with a soft warning on failure.
HOW: `internal/update.Check` resolves the latest release across a two-location cascade, installs only a strictly newer clean version, and reports only updated/failed outcomes through the transport handler.

## Scope
Startup update check and install only. Release publishing is outside this document. The configurable repository URL is validated in [config](../platform/config.md).

## Requirements

### [X] Version gate
The current stamp may be clean `vMAJOR.MINOR.PATCH` or that clean base followed by a non-empty `-` suffix (git-describe/dirty stamps such as `v2.9.0-6-gfff7ea0-dirty`); the base before the first `-` is strict-parsed (decimal components, no leading zeros) and compared to the clean latest tag. Tag > base installs, tag ≤ base is current with no download. `dev`, empty, or malformed base/suffix return skipped: no network, no state write, no message.
Sources: `internal/update/update.go` (`Check`, `parseVersion`, `parseCurrentVersion`), `internal/runtime/update_check.go`

### [X] Release resolution cascade
Locations are tried in order: the hardcoded default `https://github.com/mariusg0000/blazeai`, then the configured `update_repo_url` when set and different. Resolution requests `<location>/releases/latest`, requires status 200, and parses a valid `/releases/tag/<vX.Y.Z>` from the final redirect URL. A network error, non-200 status, or missing/invalid tag moves to the next location. A resolving location with tag ≤ current returns current (no download, no fallback); a newer tag installs from that resolving location only.
Sources: `internal/update/update.go` (`DefaultRepoURL`, `Check`, `resolveLatest`), `internal/config/config.go` (`validateUpdateRepoURL`)

### [X] Failure policy
If no location resolves, or install fails after resolution, the result is failed and the app runs the current version; startup is not stopped. For this feature a failed check or install shows the soft warning `could not check for updates: <err>` and does not cascade to another location after resolution. The executable stays untouched on any failure.
Sources: `internal/update/update.go` (`Check`, `Result.Message`)

### [X] Verified install
From the resolving repository's `releases/download/<tag>/`: downloads `blazeai_<version>_linux_<amd64|arm64>.tar.gz` and `checksums.txt`, verifies the asset SHA256 against `checksums.txt`, and extracts only the `blazeai` tar entry to a temp file beside the executable (mode 0755). The temp file is renamed atomically over the executable; temp files are removed on failure.
Sources: `internal/update/update.go` (`install`, `downloadToFile`, `downloadChecksum`)

### [X] Twenty-four-hour throttle
State file `<appHome>/update-check.json` holds `{"last_attempt": <RFC3339>}`. A parseable attempt younger than 24h skips silently; a stale, missing, or corrupt state is rewritten before any network request. A state-write failure proceeds unthrottled.
Sources: `internal/update/update.go` (`Check`), `internal/runtime/update_check.go` (`StartUpdateCheck`)

### [X] Startup wiring and notices
`Agent.StartUpdateCheck` launches the check in a goroutine after handler assignment in console (`main.go` `runConsole`) and Telegram (`internal/telegram/telegram.go`); startup never blocks. Only a non-empty `Result.Message()` is sent via `Handler.OnSystem`: updated → `update <vX.Y.Z> installed, restart required`; failed → `could not check for updates: <err>`; current/skipped → silent.
Sources: `internal/runtime/update_check.go`, `main.go`, `internal/telegram/telegram.go`
