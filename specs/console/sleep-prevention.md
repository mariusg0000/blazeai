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

### [ ] Activity lifecycle
Description: A ready hook precedes the first main turn, wake turn, second opinion, or background shell, sudo shell, or worker. Overlapping activity shares it. The last finish or cancel closes it. A missing executable, invalid greeting, failed probe, unresponsive hook, or unexpected exit is reported with the script path; protected activity does not silently continue unprotected.
Acceptance: Hook starts before activity and remains through foreground-to-background handover. Last completion releases it; console exit and disable release it without killing work. Other transports do not start it.

## Constraints
The script is an absolute executable path, runs without arguments, writes `READY` after acquiring the inhibitor, removes the inhibitor on stdin EOF, and may affect manual suspend according to its backend.
