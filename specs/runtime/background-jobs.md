# Background jobs

WHAT: `shell`, `sudo_shell`, and `worker` calls of the main agent can run as background jobs; the tool call returns at once and the result reaches the model later as a notification message that wakes it.
HOW: A runtime job registry runs each job on a context detached from the turn; finished results queue as notifications delivered at the next safe boundary (before an LLM call or as an automatic wake turn); transports only render job state and trigger wake turns.

## Scope
Main agent in console, Telegram, and daemon runs (wait and wake loop in [daemons](../daemons/daemons.md)). Excluded: worker children (explicit refusal), persistence of jobs across processes, background for other tools.

## Requirements

### [X] Background launch
- `shell`, `sudo_shell`, and `worker` accept optional `background` (boolean). `true` registers a job and returns `job #<n> running; result arrives later as [job #<n>] message` at once; ids count from 1 per process and are never reused.
- Timeouts and output limits are the foreground ones; the job's context keeps the turn's values (sudo password, secret) but not its cancellation, so ESC or `/stop` never stops a job.
- Sudo approval and secret input are collected at launch as for foreground calls; a secret is redacted from a shell job result at completion.
- At most 10 running jobs; a further launch returns `error: 10 background jobs running (max 10); wait for a result or kill one` and nothing starts.
- Refusal, nothing starts: worker child `error: background is not available in workers`.
- One foreground `worker` per response stays; background workers are exempt (several may start in one response within the cap).
- A worker launch or resume whose `session_id` belongs to a running background worker returns `error: worker <id> is running as job #<n>; wait for its result or kill it`. A new worker's id is known only from its result, so only resumes can collide.
- Worker parent state (session folder, configuration, model, work folder, prompts, transport, context limit, turn budget) is snapshotted at launch on the turn goroutine; the child reads only the snapshot.
- Background worker activity (latest streamed text, collapsed, or latest tool display, whichever came last; initially the purpose) updates only the job's `Activity`, never the main handler.
- Concurrent workers number `memory/NNN-*.md` reports under a package lock, so numbers stay unique.
Sources: `internal/runtime/jobs.go` (`startBackgroundCall`, `jobActivityFeed`), `internal/runtime/runtime.go` (`runTurnLoop`), `internal/runtime/agent_orchestration.go` (`childParent`, `runChild`, `workerReportBody`), `internal/tools/shell.go`, `internal/tools/worker_tools.go`, `prompts/tools/shell.md`, `prompts/tools/sudo_shell.md`, `prompts/tools/worker.md`, `prompts/sysprompt.md`

### [X] Notifications and delivery
- A finished job queues a notification: header `[job #<n> <shell|worker> done] <purpose>`, newline, the result the same call returns in the foreground. `JobNotificationPrefix` is `[job #`.
- Delivery runs only on the turn goroutine: at the start of `RunTurn` before the user's message is persisted, and at the start of every LLM iteration. All queued notifications form one user-role message (joined by a blank line); each result is bounded (spill files) as a tool result of its kind. Each delivered job produces `OnSystem("job #<n> done: <purpose>")` (user kill: `job #<n> killed by user: <purpose>`).
- A model `kill` queues nothing. `KillJob(id, true)` queues `[job #<n> <kind> killed by user] <purpose>`, which never wakes; it is delivered with the next turn.
- Transport API on `Agent`: `Jobs()` (running and finished-undelivered, by id, `JobInfo`), `JobEvents()` (coalesced finish signal), `WakePending()`, `RunWake(ctx)` (turn whose only new user message is the notifications), `KillJob`, `StopJobs()` (kills running jobs, waits, drops notifications; returns the count killed).
- Wake suspension: set when `RunTurn` or `RunWake` returns `ErrTurnAborted`; cleared when `RunTurn` starts with user input.
- Jobs are not persisted: `CloseSession`, `DetachSession`, and `ResetConversation` call `StopJobs`.
Sources: `internal/runtime/jobs.go` (`deliverJobNotices`, `RunWake`, `WakePending`, `KillJob`, `StopJobs`), `internal/runtime/runtime.go` (`RunTurn`, `CloseSession`, `DetachSession`, `ResetConversation`)
Rationale: push delivery with wake avoids polling turns, which would cost tokens on every check.

### [X] jobs tool
Main-agent tool `jobs` with optional `kill` (integer array). Without `kill` (absent or empty) it returns one line per job (running and finished-undelivered, by id): `#<n> <kind> <elapsed> · <purpose>` (elapsed `14s`, `2m14s`, `1h02m`, shared with the console lanes) or `#<n> <kind> done · <purpose>`; no jobs: `no background jobs`. With `kill` each id is killed in order (process group or worker child, waited for, no notification), one line each: `job #<n> killed` or `error: job #<n> is not running; running: #<a> <kind> <purpose>; …` / `running: none`. Registered by `NewAgent` for every transport; worker children never get it.
Sources: `internal/tools/jobs_tool.go`, `internal/runtime/jobs.go` (`JobListing`, `FormatJobElapsed`, `KillJob`), `internal/runtime/runtime.go` (`NewAgent`), `prompts/tools/jobs.md`

### [X] Console job lanes and wake
- Background jobs print nothing in scrollback; each job has one lane row below the status bar, at idle and during turns, indented two columns: `<glyph> #<n> <kind>  <state>  <purpose>[ · <activity>]`. Running: yellow braille frame advancing with elapsed seconds, dim elapsed state (`14s`, `2m14s`, `1h02m`), dim activity when it differs from the purpose. Finished, undelivered: green `✓`, dim `done`, purpose only. Id bold; id, kind, and state columns aligned across the shown rows; rows cut to the prose width ([console](../console/console.md)) with `…`.
- At most 5 job rows; more jobs show the first 5 and a dim `+<k> more` row; lane rows are further limited to height − 3 (then height − 4 jobs plus `+<k> more`). During a turn the pinned scroll region excludes lanes plus the bar and re-pins when the row count changes. A 1 s ticker repaints while jobs are listed and once more when the last leaves. Without jobs the output is unchanged.
- Wake: a finished job signals the line editor; with an empty buffer the read ends and a wake turn runs (same pin, ESC/Ctrl+C abort, finish as a normal turn); with a draft the wake fires once no key has been pressed for 10 s (or the buffer is emptied): the draft and cursor are saved, the frame is erased, and the next read starts with the draft restored (after a normal or aborted turn); submitting the line clears the wake. A wake pending when a turn ends runs before the next read. The editor reads through a non-blocking poll so a wake never drops a key or leaves a pending read.
- `/kill <n>` kills one job (user kill, `Killed job #<n>.`); `/kill` kills all running jobs after `Kill <k> background jobs? [y/N]`; no jobs: `No background jobs.`
- `/exit`, Ctrl+D, and `/new` with running jobs ask `Kill <k> background jobs and <exit|start a new session>? [y/N]`; declining keeps everything. `Run` stops all jobs on return.
- Session replay renders notification messages as system notices, not user text.
Sources: `internal/console/jobs.go`, `internal/console/console.go` (`runTTY`, `runAgentRun`, `handleCommand`, `replaySession`), `internal/console/lineedit.go` (`Wake`, `ErrWake`, `RefreshLane`), `internal/console/lineedit_unix.go` (`readByte`, `waitInput`)

### [X] Telegram delivery
No lanes, `/kill`, or job listing; delivery notices arrive through `OnSystem`. After each poll is handled, an idle bridge with `WakePending()` starts a wake turn (latency up to the 30 s poll timeout). `/new` and `/exit` kill all jobs without confirmation and append `Killed <k> background jobs.` when k > 0; the polling loop stops all jobs when it returns (bridge shutdown).
Sources: `internal/telegram/telegram.go` (`turnLoop.run`, `startWake`, `runPolling`), `internal/telegram/commands.go` (`HandleCommand`, `withKilledJobs`)
Rationale: the bridge has no confirmation dialog, and a 30 s delay is acceptable for chat use while keeping the single-owner polling loop.

## Constraints
- Provider protocols require each tool call's result immediately, so a background result can only arrive as a later user-role message, never as the call's tool result.
