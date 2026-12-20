# Auto-update from GitHub releases

## Request
Auto-update: optional repo URL in settings; if the hardcoded default location does
not exist, use the settings one; if neither works, a soft warning that update
status could not be checked. Overwrite the binary when a newer release exists
and say an update was installed and a restart is needed. Clean versions only.

## Decisions
- `CLAUDE.md` is not modified. The no-fallback exception for failed update checks
  is authorized by the user for this work session and this subject only; it is
  not recorded in project rules.
- Cascade: hardcoded default repo URL first; if its location does not resolve
  (network error, non-200, no valid release tag), the settings repo URL when
  configured and different; if no location resolves, soft warning and the app
  runs on the current version.
- Clean versions only: current version must match `vMAJOR.MINOR.PATCH` exactly;
  `dev` and git-describe builds skip the check entirely (no network, no message).
- Setting name: `update_repo_url`. Absent = not configured (`""`). Present but
  empty/null/invalid = config error, same pattern as `skill_catalog_url`.
- Check runs in background at startup (console and Telegram), throttled to one
  attempt per 24h via a state file in app home. Startup never blocks on it.
- Install = download release tarball + `checksums.txt`, verify SHA256, extract
  the `blazeai` entry, atomic replace of the running binary (temp file beside
  the executable + rename). Success notice: restart required. Current/up-to-date
  and skipped: no message.

## Contracts
- Config: `Config.UpdateRepoURL string` `json:"update_repo_url,omitempty"`, not
  set by `Default()`. Validation when non-empty: https, host exactly
  `github.com`, no userinfo/query/fragment, path exactly `/<owner>/<repo>`
  segments (one optional trailing slash), segments `[A-Za-z0-9_.-]+`, not `.`/`..`.
- Engine: new package `internal/update`.
  - `const DefaultRepoURL = "https://github.com/mariusg0000/blazeai"`
  - `type Status int`; `StatusCurrent`, `StatusUpdated`, `StatusSkipped`, `StatusFailed`
  - `type Result struct { Status Status; Version string; Err error }`
  - `func (r Result) Message() string`: Updated →
    `update <Version> installed, restart required`; Failed →
    `could not check for updates: <Err>`; otherwise `""`.
  - `type Options struct { CurrentVersion, SettingsRepoURL, StatePath, ExecutablePath, Arch string; HTTPClient *http.Client; Now func() time.Time }`
    (empty strings / nil funcs / nil client = production defaults: `os.Executable`
    resolved through symlinks, `runtime.GOARCH`, `time.Now`, client with timeout).
  - `func Check(ctx context.Context, opts Options) Result` — synchronous; callers
    run it in a goroutine. Never blocks on skipped paths.
  - Throttle: `StatePath` JSON `{"last_attempt":"<RFC3339>"}` written (0600)
    before network when stale/missing/unreadable; attempt younger than 24h →
    `StatusSkipped`. `StatePath == ""` disables throttling.
  - Resolution per location, in cascade order: GET `<repo>/releases/latest`
    (redirects followed); final URL path must contain `/releases/tag/<tag>`
    with a clean semver tag and status 200, else location failed → next.
    Tag ≤ current → `StatusCurrent`. Tag > current → install from that repo;
    any install failure → `StatusFailed` (no cascade after resolution).
  - Install: asset `blazeai_<tag-no-v>_linux_<arch>.tar.gz` and `checksums.txt`
    from `<repo>/releases/download/<tag>/`; arch must be `amd64` or `arm64`.
    SHA256 of the tarball must match the asset line in `checksums.txt`. Extract
    only the regular `blazeai` entry (other entries ignored; missing entry is
    an error) to a temp file in the executable's directory, chmod 0755, rename
    over the executable. Temp files removed on every failure path.
- Runtime wiring: `(a *Agent) StartUpdateCheck(ctx)` launches Check in a
  goroutine (`SettingsRepoURL` from the agent config, `StatePath` =
  `<appHome>/update-check.json`, empty when app home cannot resolve) and reports
  `Result.Message()` via `a.Handler.OnSystem` when non-empty and handler set.

## Tasks
### [X] 1. Config `update_repo_url` — optional validated key, absent = not configured
- Scope: `internal/config/config.go`, `internal/config/config_test.go`. Out: engine, runtime, docs.
- Acceptance: absent key → `""`; valid `https://github.com/owner/repo` accepted;
  load rejects empty/whitespace/null, http, non-github host, query/fragment/
  userinfo, path with != 2 segments; `Validate` rejects the same when set directly;
  existing config tests pass.
- Specs: `specs/platform/config.md` (task 4).

### [X] 2. Update engine — `internal/update` Check with cascade, throttle, verified atomic install
- Scope: new `internal/update/update.go` (+ tests in same package). Out: config, runtime, main, telegram.
- Acceptance: non-clean current version → Skipped, zero network; fresh attempt
  state → Skipped, no network; stale state → attempt recorded; default location
  404/unreachable + settings location OK → uses settings tag; both bad → Failed
  with `could not check for updates:` message; tag ≤ current → Current, no
  download; tag > current with valid tarball+checksum → executable replaced
  atomically, mode 0755, StatusUpdated with exact message; checksum mismatch /
  missing `blazeai` entry / unsupported arch → Failed, executable untouched, no
  temp files left; asset URL uses tag without `v` and `linux_<arch>`.
- Specs: new `specs/runtime/auto-update.md` + index row (task 4).

### [X] 3. Startup wiring — background check in console and Telegram
- Scope: new `internal/runtime/update_check.go`; one call after handler assignment
  in `main.go` runConsole and `internal/telegram/telegram.go` Run. Out: engine internals, config.
- Acceptance: `StartUpdateCheck` launches goroutine, never blocks caller, no
  message when handler nil or result message empty, `OnSystem` receives the exact
  engine message otherwise; builds pass; existing runtime/telegram tests pass.
- Specs: `specs/runtime/auto-update.md` (task 4).

### [ ] 4. Docs and specs — help skill key, config spec, auto-update spec
- Scope: `skills/blazeai-help-config.md`, `specs/platform/config.md`,
  `specs/runtime/auto-update.md`, index row in `specs/specs.md`. Out: `CLAUDE.md`, code.
- Acceptance: `update_repo_url` documented like `skill_catalog_url` (omitted =
  not configured, cascade note, restart required, targeted-key edit guidance);
  auto-update spec marks delivered behavior `[X]`: clean-version gate, 24h
  throttle + state file, cascade and soft-warning exception scope (this feature
  only), verified atomic replacement, both transports.
- Specs: themselves.
