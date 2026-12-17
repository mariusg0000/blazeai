# Background jobs for shell and worker
Status: completed

## Request
Tools must be able to run in the background: shell and worker for sure. Design
discussed and settled; write specs and task, then wait for the go.

## Scope
Done: background `shell` and `worker` in the main agent (console, Telegram);
push notifications with auto-wake; `kill` tool; console job lanes, `/kill`,
kill-all confirmations; Telegram wake and kill on session end.
Not done: background in worker children or daemons (explicit error), other
tools, job persistence, Telegram `/kill` or job listing.
Acceptance: as in `specs/runtime/background-jobs.md` (`[ ]` sections); all
tests pass with `-race` for runtime, console, telegram.

## Decisions
- Launch via optional `background` boolean on `shell` and `worker`; no new
  launch tools (fewest schema tokens).
- Push delivery with auto-wake; no polling or wait tool (token cost).
- Draft in the console editor defers the wake; the submitted turn carries the
  notifications.
- Worker blockers: normal `followup` result in the notification, resumed as
  usual.
- ESC / Ctrl+C / Telegram `/stop` stop only the turn, never jobs; after an
  aborted turn wake is suspended until the next user-input turn.
- Only the model (`kill` tool) or the user (`/kill`) kills a job. Model kill:
  no notification. User kill: notification without wake.
- Confirmation for every console kill-all: `/kill`, `/exit`, Ctrl+D, `/new`.
- Telegram: notifications only (no lanes, `/kill`, listing); `/new`, `/exit`
  kill all without confirmation (no dialog there), reply reports the count;
  wake checked after each poll (≤ 30 s latency).
- Daemons and worker children: `background` returns an explicit error.
- Same timeouts as foreground; no extra description text.
- Max 4 running jobs; one foreground worker per response stays, background
  workers exempt.
- Console: no scrollback output from jobs; one lane row per job above the
  status bar, max 4 rows (`+k more` beyond); shell shows purpose, worker its
  latest text or tool purpose; cut to terminal width.
- Notification = foreground result of the call with a self-describing header;
  output bounding at delivery; jobs not persisted, killed at session end.
- Job ids `#n` per process; memory report numbering under a lock.

## Tasks
- [X] 1. Runtime background jobs — shell and worker jobs, delivery, wake API, kill tool
  - [X] 1.1 Job registry, background shell, delivery, wake API, kill tool, prompts
  - [X] 1.2 Background worker (depends on 1.1)
- [X] 2. Console background jobs (depends on 1) — lanes, wake turns, /kill, confirmations, replay
  - [X] 2.1 Job lanes in the status bar
  - [X] 2.2 Wake, /kill, confirmations, replay (depends on 2.1)
- [X] 3. Telegram background jobs (depends on 1) — wake after poll, kill on session end
  - [X] 3.1 Wake after poll, kill on session end

## Contracts

### 1.1 Job registry, background shell, delivery, wake API, kill tool, prompts
Goal: Main-agent `shell` calls with `background: true` run as jobs whose results are delivered as notifications, with wake, kill, and teardown APIs for transports.
Files: `internal/runtime/runtime.go`, `internal/runtime/jobs.go` (new), `internal/runtime/jobs_test.go` (new), `internal/runtime/runtime_test.go`, `internal/tools/shell.go`, `internal/tools/kill_tool.go` (new), `internal/tools/kill_tool_test.go` (new), `internal/tools/shell_test.go`, `internal/tools/tool_docs_test.go`, `prompts/tools/shell.md`, `prompts/tools/kill.md` (new), `prompts/sysprompt.md`.
Steps:
1. Shell schema gains optional `background` (boolean); `ShellArgs` keeps working unchanged for foreground. Append to `prompts/tools/shell.md` exactly:
   ```
   
   ## background (boolean, optional)
   true: run as background job #n; returns at once, the result arrives later as a message.
   ```
2. Job registry on `Agent` (mutex-protected): ids from 1 per process, never reused; each job has kind (`shell`), purpose, start time, cancel func, done channel, result. A finished job keeps its record until its notification is delivered or dropped.
3. Dispatch in `RunTurn`: for `shell` with `background: true`, after the existing sudo and secret steps: refuse with `error: background is not available in workers` when `Builder.Worker`, `error: background is not available in daemon runs` when the transport is `daemon`, `error: 4 background jobs running (max 4); wait for a result or kill one` when 4 jobs run; otherwise start the tool on a context detached from the turn (keeps sudo/secret values, own cancel; shell timeout rules unchanged) and return `job #<n> started` as the tool result (normal `OnToolCall`/`OnToolResult`). Secret redaction is applied to the job result at completion. Turn abort never cancels a job.
4. Notifications: completion queues `[job #<n> shell done] <purpose>` + `\n` + result (wake allowed). Export `const JobNotificationPrefix = "[job #"`.
5. Delivery, only on the turn goroutine: at the start of each loop iteration of `RunTurn` (before compaction/build) and in `RunTurn` before persisting the user's message, all queued notifications become ONE user-role message (entries joined by `\n\n`); each result passes `boundToolOutput` (tool name `shell`, the call's args) before joining; per delivered job call `Handler.OnSystem("job #<n> done: <purpose>")`, or `job #<n> killed by user: <purpose>` for user kills.
6. Public API on `Agent`:
   - `type JobInfo struct { ID int; Kind, Purpose, Activity string; Started time.Time; Done bool }`
   - `Jobs() []JobInfo` — running and finished-undelivered jobs, by ID; `Activity` = purpose for shell.
   - `JobEvents() <-chan struct{}` — coalesced signal (buffer 1, non-blocking send) when a job finishes.
   - `WakePending() bool` — a wake-allowed notification is queued and wake is not suspended.
   - `RunWake(ctx context.Context) error` — runs the turn loop with the queued notifications as the only new user message; same abort semantics as `RunTurn`.
   - `KillJob(id int, byUser bool) error` — cancels a running job and waits for it; byUser queues `[job #<n> <kind> killed by user] <purpose>` (never wakes); model kill queues nothing; not running: error text of step 7.
   - `StopJobs() int` — kills all running jobs, waits for them, drops all queued notifications and finished records; returns the number of running jobs killed. `DetachSession`, `ResetConversation`, `CloseSession` call it.
7. Suspension: set when `RunTurn` or `RunWake` returns `ErrTurnAborted`; cleared when `RunTurn` starts with user input.
8. `kill` tool (`internal/tools/kill_tool.go`) with required integer `job`, backed by a runtime callback (`KillJob(id, false)`): success `job #<n> killed`; not running `error: job #<n> is not running; running: #<a> <kind> <purpose>; #<b> …` or `error: job #<n> is not running; running: none`. Registered for the main agent except transport `daemon`; children filter it out like `worker`. `prompts/tools/kill.md` exactly:
   ```
   # kill

   Kill a running background job. No result message follows.

   ## job (integer, required)
   Job number n from "job #n started".
   ```
9. `prompts/sysprompt.md`: replace the line `- Launch one worker per response (workers run one after another; you react to each result); batch only cheap tool calls.` with exactly:
   ```
   - Launch one foreground worker per response (you react to each result); batch only cheap tool calls.
   - Long independent steps (workers, slow commands): background: true, at most 4 jobs at once. Continue other work or end your turn; each result arrives as a [job #n] message and wakes you. Never poll or sleep to wait.
   ```
Tests:
- Background `sleep 2; echo hi` returns `job #1 started` in well under 2 s; the next LLM request of the same turn (after the job ends) contains a user message starting `[job #1 shell done] <purpose>\nexit_code: 0` with `hi`.
- A notification queued while idle is placed before the user's message by the next `RunTurn`.
- `WakePending` true after an idle completion; `RunWake` sends one user message with all queued notifications; `WakePending` false afterwards.
- After a turn returns `ErrTurnAborted`, a later completion leaves `WakePending` false; the next `RunTurn` with input delivers it and clears suspension.
- Cancelling the turn context does not stop a running background job.
- 5th launch with 4 running returns the cap error; nothing starts.
- `Builder.Worker` agent and `daemon` transport return their refusal errors; `kill` absent from daemon and child registries.
- `kill` on a running job returns `job #1 killed`, the shell process group is gone, no notification is delivered; unknown id returns the error with the running list / `running: none`.
- `KillJob(id, true)` queues the killed-by-user notification, `WakePending` stays false, next `RunTurn` delivers it and `OnSystem` gets `job #1 killed by user: <purpose>`.
- `StopJobs` kills running jobs, returns their count, drops queued notifications; `DetachSession`, `ResetConversation`, `CloseSession` leave no running job.
- Secret value is redacted from a background result.
- Oversized background result is spilled at delivery like a foreground result.
- `OnSystem("job #1 done: <purpose>")` at delivery.
- Tool docs: shell `background` and `kill.job` documented; existing doc tests pass.
Do NOT: change foreground behavior, timeouts, or result formats; add persistence of jobs; touch console, telegram, daemons packages; add a wait/status tool; implement background `worker` (1.2).
Verify: `cd /mnt/DATA/Work/AI/PROJECTS/BlazeAI && set -o pipefail && go build ./... && go vet ./... 2>&1 | tail -20 && go test -race ./internal/runtime/... ./internal/tools/... ./internal/prompt/... 2>&1 | tail -30`
Stop if: the provider lowering rejects a user message directly after tool messages; delivery cannot happen on the turn goroutine; the doc parser cannot express a boolean parameter.

### 1.2 Background worker
Goal: `worker` calls with `background: true` run as jobs with live activity, without races on parent state or memory numbering.
Files: `internal/runtime/agent_orchestration.go`, `internal/runtime/agent_orchestration_test.go`, `internal/runtime/runtime.go`, `internal/runtime/jobs.go`, `internal/runtime/jobs_test.go`, `internal/tools/worker_tools.go`, `internal/tools/worker_tools_test.go`, `prompts/tools/worker.md`.
Steps:
1. Worker schema gains optional `background` (boolean); append to `prompts/tools/worker.md` exactly the same section as in 1.1 step 1.
2. Background worker uses the 1.1 job path (refusals, cap, detached context, `job #<n> started`, delivery); kind `worker`; notification header `[job #<n> worker done] <purpose>` followed by the exact foreground result (success or `error: …` text). Generalize the shell-specific parts of `jobs.go` (`startBackgroundShell`, `runShellJob`, `isBackgroundShell`, delivery bounding with tool name `shell`) to per-kind; bound worker results as the foreground worker result is bounded.
3. Parent state the child needs (session folder, model, work folder, config, OS, prompts FS, transport, context threshold) is captured at launch on the turn goroutine; the job goroutine reads no mutable `Agent` field.
4. Background child activity goes only to the job's `Activity`: latest streamed assistant text (whitespace collapsed) or latest tool display string, whichever came last; initially the purpose. No `OnAgentActivity` reaches the main handler for background workers. Foreground workers unchanged.
5. The one-worker-per-response rule counts only foreground `worker` calls.
6. A `worker` call (foreground or background) whose `session_id` is a running background worker returns `error: worker <id> is running as job #<n>; wait for its result or kill it`; nothing starts.
7. Memory report numbering and write (`workerReportBody`) run under a package-level lock.
8. `KillJob`/`StopJobs` cancel the child and wait for its goroutine.
Tests:
- Background worker returns `job #1 started`; delivered notification starts `[job #1 worker done] <purpose>\nworker session id: `.
- Two background workers in one response both start; two foreground workers in one response still get the existing error for the second.
- Resume of a running background worker id returns the literal error.
- Concurrent report writes get distinct `NNN` numbers.
- `Jobs()` `Activity` follows child tool display and streamed text; main handler gets no `OnAgentActivity` for it.
- Kill of a background worker ends it; no notification; `StopJobs` leaves none running.
- All under `-race`.
Do NOT: change foreground worker behavior, result format, timeouts, or turn budget; change transports.
Verify: `cd /mnt/DATA/Work/AI/PROJECTS/BlazeAI && set -o pipefail && go build ./... && go vet ./... 2>&1 | tail -20 && go test -race ./internal/runtime/... ./internal/tools/... 2>&1 | tail -30`
Stop if: child construction needs mutable parent state that cannot be captured at launch.

### 2.1 Job lanes in the status bar
Goal: The console shows one lane row per background job above the status bar, at idle and during turns, refreshed every second.
Files: `internal/console/console.go`, `internal/console/lineedit.go`, `internal/console/lineedit_unix.go`, `internal/console/jobs.go` (new), `internal/console/jobs_test.go` (new), `internal/console/status_test.go`, `internal/console/lineedit_test.go`.
Steps:
1. Rows from `Agent.Jobs()`: running `#<n> <kind> <elapsed> · <Activity>`, done `#<n> <kind> done · <Purpose>`; elapsed `14s`, `2m14s`, `1h02m`; each row cut to terminal width − 1 display columns (existing width helpers); style consistent with the status bar palette.
2. At most 4 rows; more than 4 jobs: first 3 rows plus `+<k> more`. Rows limited to `height − 3` (none when ≤ 0); the status bar rules for height < 3 unchanged.
3. Idle: the editor's status lane draws job rows then the bar, below the frame, with correct cursor return; never enters scrollback.
4. Turn: the DECSTBM region excludes job rows plus the bar; re-pin when the row count or height changes; unpin clears all of them.
5. A 1 s ticker (started in `runTTY`, stopped on return) repaints while any job is listed: idle through an editor repaint under its lock, in a turn through the pinned refresh under `outMu`.
6. With no jobs, output is byte-identical to today.
Tests:
- Row formatting: running shell, running worker with activity, done job, elapsed formats, width cut with wide runes, `+k more` at 5 and 6 jobs.
- Row limit by height (e.g. height 5 → 2 rows; height 3 → 0).
- Pin/refresh/unpin sequences for 0 and N rows; re-pin when N changes.
- Editor render with a multi-row lane places the cursor back in the frame (existing render test style).
- No-jobs regression: existing status/lineedit tests unchanged.
Do NOT: print job output to scrollback; change status bar content; change runtime.
Verify: `cd /mnt/DATA/Work/AI/PROJECTS/BlazeAI && set -o pipefail && go build ./... && go vet ./internal/console/... && go test -race ./internal/console/... 2>&1 | tail -30`
Stop if: multi-row idle lanes cannot be drawn without breaking frame cursor math.

### 2.2 Wake, /kill, confirmations, replay
Goal: The console runs wake turns, offers `/kill`, confirms every kill-all, stops jobs on exit, and replays notifications as notices.
Files: `internal/console/console.go`, `internal/console/lineedit.go`, `internal/console/lineedit_unix.go`, `internal/console/jobs.go`, `internal/console/jobs_test.go`, `internal/console/console_test.go`, `internal/console/lineedit_test.go`, `internal/console/resume_test.go`.
Steps:
1. Editor `Wake()` (safe from any goroutine): `ReadLine` returns a new `ErrWake` when a wake is signaled and the buffer is empty; with a non-empty buffer the wake is remembered and fires as soon as an edit leaves the buffer empty; submitting a line clears it. The draft is never lost.
2. `runTTY` watches `Agent.JobEvents()`: when `Agent.WakePending()`, call `editor.Wake()`. On `ErrWake` run a wake turn exactly like a normal turn (pin, ESC/SIGINT abort, finish) but via `Agent.RunWake`. After every turn, if `WakePending()`, run a wake turn before reading input again.
3. `/kill <n>`: `KillJob(n, true)`; prints `Killed job #<n>.` or the error. `/kill`: no jobs → `No background jobs.`; else confirm `Kill <k> background jobs? [y/N]` then user-kill each running job. Help table entry `{"/kill [n]", "kill background jobs"}`.
4. With running jobs, `/exit` and Ctrl+D ask `Kill <k> background jobs and exit? [y/N]`, `/new` asks `Kill <k> background jobs and start a new session? [y/N]`; declining keeps everything; confirming proceeds (session methods stop jobs). Confirmations use the existing auxiliary approval input.
5. `Run` calls `Agent.StopJobs()` on every return path.
6. Replay: a user message starting with `runtime.JobNotificationPrefix` renders each header line (`[job #<n> <kind> done|killed by user] <purpose>`) as the system notice `job #<n> done: <purpose>` / `job #<n> killed by user: <purpose>`; no user-text rendering for it.
Tests:
- Editor: wake with empty buffer → `ErrWake`; with draft → keeps reading, draft intact; deleting the draft then fires; Enter clears the pending wake.
- Wake turn runs after a job completes at idle; a wake pending at turn end runs before the next read.
- `/kill` variants: no jobs, one id, unknown id error, kill-all confirm yes/no.
- `/exit`, Ctrl+D, `/new` confirmation decline keeps session and jobs; accept stops jobs.
- Replay of a notification message renders notices only.
Do NOT: change foreground turn rendering, existing commands, or runtime.
Verify: `cd /mnt/DATA/Work/AI/PROJECTS/BlazeAI && set -o pipefail && go build ./... && go vet ./internal/console/... && go test -race ./internal/console/... 2>&1 | tail -30`
Stop if: the editor's blocking stdin read cannot be interrupted by a wake without losing input bytes.

### 3.1 Wake after poll, kill on session end
Goal: The Telegram bridge runs wake turns from the polling loop and stops jobs on session end and shutdown.
Files: `internal/telegram/telegram.go`, `internal/telegram/commands.go`, `internal/telegram/telegram_test.go`, `internal/telegram/commands_test.go`.
Steps:
1. In the polling loop, after each poll's updates and `settle`, when no turn runs and `agent.WakePending()`, start a wake turn through the existing turn path (same idle/done/fatal/reply handling) calling `agent.RunWake`.
2. `/new` and `/exit`: call `agent.StopJobs()` first; when it returns k > 0 append ` Killed <k> background jobs.` to the existing reply (`Session cleared.`, `Session closed cleanly. Bridge stays online.`).
3. `runPolling` calls `agent.StopJobs()` after the running turn finished, on every return.
Tests:
- A job finishing while idle produces a wake turn and its reply in the fake chat.
- `/new` with 2 running jobs replies `Session cleared. Killed 2 background jobs.`; with none, unchanged reply.
- Loop return stops running jobs.
Do NOT: add `/kill` or job listing; change busy handling or `/stop`.
Verify: `cd /mnt/DATA/Work/AI/PROJECTS/BlazeAI && set -o pipefail && go build ./... && go vet ./internal/telegram/... && go test -race ./internal/telegram/... 2>&1 | tail -30`
Stop if: starting a wake turn requires touching the agent outside the loop goroutine's ownership rules.

## Current
Task: 3
Subtask: 3.1
Stage: close
Coder session: none
Next action: none; plan completed.

## Issues
- none
