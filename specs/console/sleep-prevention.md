# Sleep prevention

WHAT: Keeps automatic suspend disabled while local console activity runs, through an explicit user script that owns an operating-system inhibitor.
HOW: Foreground turns and background jobs hold one activity reference. The first reference starts the hook; the last release closes its stdin pipe and waits for cleanup.

## Scope
The console transport only. The application chooses no desktop backend and changes no power settings. Other transports and standalone runs ignore the setting.

## Requirements

### [ ] Console `/awake` command
Description: `/awake` offers `1. Enabled` and `2. Disabled`, marks the saved state, and cancels without a write. Enable tests the saved script; when it is missing, one model turn uses BlazeAI Help to create and verify the script and records its path as disabled. The command then verifies the hook, saves `enabled`, and applies it live. Disable preserves the path and releases the inhibitor without stopping running jobs.
Acceptance: Valid enable starts one shared hook when activity exists; missing setup leaves the setting disabled; disable releases the hook immediately; cancel and setup failure write no false enabled state.
Rationale: An explicit script keeps distribution- and desktop-specific suspend behavior outside BlazeAI.

### [X] Activity lifecycle
The console counts every foreground run (main turn, wake turn, second opinion, acting turn) and every background shell, sudo shell, and worker job, including while prevention is disabled. The first counted activity while enabled starts the hook before any work runs, and overlapping activity shares that one process. The last finish or cancel stops it by closing stdin, including through a foreground-to-background handover where the count never reaches zero. There are no separate start and stop commands because a crash between them could leave a power setting changed, while a foreground hook removes its inhibitor on stdin EOF or process termination. A hook that does not print `READY` within five seconds refuses the activity with an error. An unexpected hook exit, or a hook that does not exit within five seconds of stdin closing, is reported once and the next activity is refused instead of silently restarting the hook. Console exit stops jobs first and then the hook. Other transports and standalone runs never start a hook.
Sources: `internal/console/awake.go` (`awakeController`), `internal/console/awake_hook.go` (`StartAwakeHook`, `AwakeHook.Stop`), `internal/console/console.go` (`NewConsole`, `runAgentRun`), `internal/runtime/jobs.go` (`startBackgroundCall`)

## Constraints
The script is an absolute executable path, runs without arguments, writes `READY` after acquiring the inhibitor, removes the inhibitor on stdin EOF, and may affect manual suspend according to its backend.
