# Background jobs

WHAT: `shell` and `worker` calls of the main agent can run as background jobs; the tool call returns at once and the result reaches the model later as a notification message that wakes it.
HOW: A runtime job registry runs each job on a context detached from the turn; finished results queue as notifications delivered at the next safe boundary (before an LLM call or as an automatic wake turn); transports only render job state and trigger wake turns.

## Scope
Main agent in console and Telegram. Excluded: worker children and daemon runs (explicit refusal), persistence of jobs across processes, background for other tools.

## Requirements

### [ ] Background launch
Description:
- `shell` and `worker` accept optional `background` (boolean). `true` registers a job and returns `job #<n> started` at once; ids count from 1 per process and are never reused.
- Timeouts and output limits are the foreground ones (shell 30–600 s, default 60; worker 5–120 min, default 20); the job's context is detached from the turn, so ESC or `/stop` never stops a job.
- Sudo approval and secret input are collected at launch as for foreground calls; a secret is redacted from the job result at completion.
- At most 4 running jobs; a further launch returns `error: 4 background jobs running (max 4); wait for a result or kill one` and nothing starts.
- Refusals, nothing starts: worker child `error: background is not available in workers`; daemon run `error: background is not available in daemon runs`.
- One foreground `worker` per response stays; background workers are exempt from that rule (several may start in one response within the cap).
- A worker launch or resume whose `session_id` belongs to a running background worker returns `error: worker <id> is running as job #<n>; wait for its result or kill it`.
- Parent state a job needs (session folder, model, work folder, configuration) is captured at launch; jobs never read mutable agent state concurrently with the turn.
- Concurrent workers number `memory/NNN-*.md` reports under a lock, so numbers stay unique.
Acceptance: background shell and worker calls return immediately with `job #n started`; refusals and the cap return the errors above; `go test -race` passes for concurrent jobs.

### [ ] Notifications and delivery
Description:
- A finished job queues a notification: header `[job #<n> <shell|worker> done] <purpose>`, newline, the result the same call would have returned in the foreground (shell output or timeout text; worker result starting with `worker session id: <id>`, including `followup`, resumed as usual).
- Delivery happens only on the turn goroutine: at the start of every LLM iteration of a running turn, and at the start of `RunTurn` before the user's message. All queued notifications go into one user-role message; output bounding (spill files) applies at delivery as for a tool result. Each delivered job produces `OnSystem("job #<n> done: <purpose>")` (killed: `job #<n> killed by user: <purpose>`).
- A model `kill` produces no notification. A user kill queues `[job #<n> <kind> killed by user] <purpose>` that never wakes the agent; it is delivered with the next turn.
- Wake: a pending notification that may wake (completion) starts a wake turn whose only new user message is the notifications. Wake is suspended after a turn ends with `ErrTurnAborted` (ESC, Ctrl+C, Telegram `/stop`) and resumes after the next turn started by user input.
- Jobs are not persisted: ending the session (`/new`, `/exit`, Telegram `/new`, `/exit`), process exit, or bridge shutdown kills every job, waits for it, and drops undelivered notifications.
Acceptance: a background job finishing mid-turn is visible to the model before its next LLM call; one finishing while idle wakes the agent unless suspended; after an abort no wake occurs until the user writes; no shell process group survives `/new`, `/exit`, or console EOF.
Rationale: push delivery with wake avoids polling turns, which would cost tokens on every check.

### [ ] kill tool
Description: main-agent tool `kill` with required `job` (integer): kills a running job (shell process group or worker child), returns `job #<n> killed`. A job that is not running returns `error: job #<n> is not running; running: #<a> <kind> <purpose>; …` or `running: none`. Not offered to worker children or daemon runs.
Acceptance: killing a running shell or worker stops it and returns `job #n killed`; no notification follows.

### [ ] Console job lanes and wake
Description:
- Background jobs print nothing in scrollback; each job has one lane row above the status bar, at idle and during turns: `#<n> <kind> <elapsed> · <text>`, cut to the terminal width. Shell text: its purpose. Worker text: the child's latest streamed text or latest tool purpose, whichever came last (initially its purpose). A finished, undelivered job shows `#<n> <kind> done · <purpose>`.
- At most 4 lane rows plus the status bar; more jobs show 3 rows and `+<k> more`. Rows shrink further when the terminal is too short; the status bar rules stay. Lanes refresh every second while any job is listed.
- Wake at idle: with an empty prompt buffer the editor ends the read and the wake turn runs; with a non-empty buffer the wake waits until the buffer is empty again or the line is submitted (the submitted turn carries the notifications). A wake pending when a turn ends runs right after it.
- `/kill <n>` kills one job (user kill); `/kill` kills all after the confirmation `Kill <k> background jobs? [y/N]`; no jobs: `No background jobs.`
- `/exit`, Ctrl+D, and `/new` with running jobs ask `Kill <k> background jobs and <exit|start a new session>? [y/N]`; declining keeps everything unchanged.
- Session replay renders notification messages as system notices, not as user text.
Acceptance: lanes appear and update while jobs run and disappear on delivery; a wake at idle with an empty buffer starts a turn, with a draft it does not lose the draft.

### [ ] Telegram delivery
Description: no lanes, `/kill`, or job listing. Delivery notices arrive through `OnSystem`. Wake turns start from the polling loop after each poll (latency up to the 30 s poll timeout) when no turn runs. `/new` and `/exit` kill all jobs without confirmation; their replies add `Killed <k> background jobs.` when k > 0.
Acceptance: a job finishing while the bridge is idle produces a wake turn reply in chat.
Rationale: the bridge has no confirmation dialog, and a 30 s delay is acceptable for chat use while keeping the single-owner polling loop.

## Constraints
- Provider protocols require each tool call's result immediately, so a background result can only arrive as a later user-role message, never as the call's tool result.
