# Console sleep prevention hook

## Request
Add `/awake` with `1. Enabled` and `2. Disabled`. Persist the state and hook script path. When enabling with no script, send setup instructions to the model to load BlazeAI Help, create a machine-specific script, and record its path. Start implementation.

## Decisions
- Run one foreground hook process per active interval. The hook owns an OS inhibitor, signals readiness on stdout, and releases on stdin EOF. Separate start/stop scripts could leave power settings changed after a crash.
- Use an explicit executable path. Do not select, substitute, or guess a desktop backend in the application. No configured hook means no change to default behavior.
- Scope to the local console: count main turns, wake turns, second opinions, and actual background job lifetime. Synchronous tools and child work inherit the enclosing activity; do not extend protection to standalone headless modes, daemons, or Telegram.
- Let the model create the local script and record its path with state `disabled`. Let the command verify the hook and enable it only after successful setup; reload only the sleep-prevention setting into the live console.

## Tasks
### [x] 1. Add the sleep-prevention hook and activity lifecycle
- Acceptance: A valid enabled hook starts before work. Overlapping foreground and background activities share it; idle and disable close it. Missing, invalid, unready, or failed hooks produce actionable errors rather than claiming protection. Omitted setting leaves behavior unchanged.
- Specs: `specs/console/console.md`, sleep prevention; `specs/platform/config.md`, hook configuration.

#### [x] 1.1 Store and validate configuration [parallel-safe with 1.2]
- Area: `internal/config`; follow existing config validation and atomic persistence.
- Change: Optional `awake` object with `state` (`enabled` or `disabled`) and `script` (absolute executable path; optional only when disabled). Validate syntax on config load and save; check actual file and execution when starting the hook so `/awake` can repair a deleted script.
- Cases: Omitted object; disabled without script; disabled with saved path; enabled with absolute path; invalid state, relative path, and enabled without path; round trip.

#### [x] 1.2 Implement hook process lifecycle [parallel-safe with 1.1]
- Area: console hook process and focused tests, independent of config and runtime types.
- Change: Execute the absolute script directly without a shell or arguments. Require `READY` as the first stdout line after acquisition, within five seconds. Keep stdin open while active; close it to release. Require release within five seconds, terminate and reap an unresponsive hook, and surface startup, unexpected exit, and cleanup errors. Keep diagnostics bounded. The hook must run in the foreground, own the inhibitor, and clean it up on EOF or process termination; do not change power settings.
- Cases: Ready and EOF cleanup; missing executable; startup failure; invalid line; startup timeout; unexpected exit after readiness; unresponsive shutdown.

#### [x] 1.3 Bind activity to hook lifetime
- Area: console run wrapper and runtime background job lifecycle; do not edit the command selector.
- Change: Track foreground and background activity even while disabled. Acquire before the first protected activity starts; release after the last finishes or when disabled. Cover console wake turns and advisor calls. Never start a new protected activity without a ready hook. Surface a hook exit during active work and do not silently reacquire. Preserve running jobs when toggling protection off.
- Cases: Foreground cancel; foreground-to-background handoff; overlapping jobs; enable while a job runs; disable during a job; cleanup on console exit; no changes in non-console activity.

### [x] 2. Add the selector, model setup, and help
- Acceptance: `/awake` offers two numbered choices, marks the active setting, and supports cancel without writes. Enable activates a verified hook, or starts model setup if the executable is missing. Disable preserves the path and drops the inhibitor without canceling work. Help explains setup and contains verified backend examples.
- Specs: `specs/console/console.md`, sleep prevention; `specs/platform/config.md`, hook configuration.

#### [x] 2.1 Add console command and setup flow
- Area: `internal/console`; reuse the existing picker and cancellable turn path.
- Change: Register `/awake` with no arguments. Persist explicit selection. On enable, test the executable or, if absent, start a model turn with fixed setup instructions to load `blazeai-help-config`, identify the local suspend manager, create and verify a local script, and record its absolute path with state `disabled`. Do not expose unrelated config or change its values. Reload only `awake`, verify the hook, then persist `enabled` and apply it live. Leave disabled on setup failure. Report invalid paths, permissions, and backend failures, not an alternative backend.
- Cases: Choices and cancel; valid enable; disable and retained path; missing hook invokes setup once; successful setup applies live; partial setup and failed probe do not enable; background activity remains running.

#### [x] 2.2 Document and verify
- Area: `skills/blazeai-help-config.md`, approved specs, and index marks.
- Change: Describe `/awake`, config, hook protocol, and local setup. Supply tested GNOME and logind examples only after verifying their contracts; document limits on manual suspend and unsupported environments. Do not change host power settings for tests.
- Cases: Full build, formatting, vet, race tests, staticcheck, vulnerability check, and Linux arm64 cross-build; check the help instructions match the verified hooks.
