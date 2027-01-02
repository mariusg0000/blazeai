# Sleep prevention

WHAT: Keeps automatic suspend disabled while local console activity runs, through an explicit user script that owns an operating-system inhibitor.
HOW: Foreground turns and background jobs hold one activity reference. The first reference starts the hook; the last release closes its stdin pipe and waits for cleanup.

## Scope
The console transport only. The application chooses no desktop backend and changes no power settings. Other transports and standalone runs ignore the setting.

## Requirements

### [X] Console `/awake` command
`/awake` takes no arguments. Its picker offers `1. Enabled` and `2. Disabled`, with a `✓` on the saved state. Enter keeps the saved state; `0` or Esc cancels with no writes. Enabling probes an existing script (start, `READY`, stop) and applies it live only after the probe succeeds. A setup turn starts only when the script path is empty or the file is missing, with fixed instructions to load `blazeai-help-config`, identify the suspend manager, create and verify the script, and record `{disabled, absolute script}`. Only the `awake` object is then reloaded from the file, the recorded script is probed, and only then is `enabled` persisted and applied live. A setup-recorded `enabled` state is rejected, persisted back as `disabled` with the recorded script, and never probed or applied live. An existing but failing script (for example, not executable) is a verification error with no setup turn. Setup or probe failure leaves the state `disabled`; a script deleted while enabled is first persisted `disabled` before the setup turn. Disabling persists `disabled` keeping the script path, stops the hook immediately, and does not cancel running jobs. Persistence rewrites only the `awake` key of `config.json` atomically, preserving other top-level keys as raw JSON.
Rationale: An explicit script keeps distribution- and desktop-specific suspend behavior outside BlazeAI.
Sources: `internal/console/awake_command.go` (`handleAwake`), `internal/console/awake.go` (`suspendAcquire`), `internal/console/console.go` (`handleCommand`), `internal/config/config.go` (`ConfigPath`)

### [X] Activity lifecycle
The console counts every foreground run (main turn, wake turn, second opinion, acting turn) and every background shell, sudo shell, and worker job, including while prevention is disabled. The first counted activity while enabled starts the hook before any work runs, and overlapping activity shares that one process. The last finish or cancel stops it by closing stdin, including through a foreground-to-background handover where the count never reaches zero. There are no separate start and stop commands because a crash between them could leave a power setting changed, while a foreground hook removes its inhibitor on stdin EOF or process termination. A hook that does not print `READY` within five seconds refuses the activity with an error. An unexpected hook exit, or a hook that does not exit within five seconds of stdin closing, is reported once and the next activity is refused instead of silently restarting the hook. Console exit stops jobs first and then the hook. Other transports and standalone runs never start a hook.
Sources: `internal/console/awake.go` (`awakeController`), `internal/console/awake_hook.go` (`StartAwakeHook`, `AwakeHook.Stop`), `internal/console/console.go` (`NewConsole`, `runAgentRun`), `internal/runtime/jobs.go` (`startBackgroundCall`)

## Constraints
The script is an absolute executable path, runs without arguments, writes `READY` after acquiring the inhibitor, removes the inhibitor on stdin EOF, and may affect manual suspend according to its backend.
