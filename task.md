# Time left in the context marker for workers and daemons
Status: completed

## Request
A daemon does not know its own timeout, so it can launch workers with
timeouts it cannot honor. Show the remaining time in the context marker:
the daemon session from its frontmatter `timeout`, every worker (any
parent, foreground or background) from its own timeout only. 30 s margin
before the scheduler kill for daemons.

## Scope
Done: `Agent.Deadline`; time-left part in the context marker; worker child
deadlines; daemon run deadline with 30 s margin and `timeout > 30s`
validation; prompt lines in `worker.md` and `transport.daemon.md`.
Not done: clamping or rejecting tool timeouts against the time left;
console/Telegram main agents (no deadline, marker unchanged).
Acceptance: `specs/sessions/context-limits.md` → "Time left in the context
marker"; `specs/daemons/daemons.md` → "Run deadline"; tests pass with
`-race` for runtime, daemons, prompt.

## Decisions
- Deadline is an Agent field, not derived from `ctx.Deadline()`: a worker
  shows only its own timeout (user decision), while its context also
  inherits the parent's deadline; background jobs run on a detached context.
- With a deadline the marker is appended on every call, also without an
  estimate (first call of a new/resumed session) and after compaction, as
  `[context: <T> left]`; the first call is where a daemon often launches
  its first worker.
- T rounds down (conservative): `7m` from 60 s, `40s` below, `0s` past.
- Daemon deadline = start + timeout − 30 s on both the turn context and
  `Agent.Deadline`; the scheduler SIGKILL at `timeout` stays as backstop.
  `timeout` ≤ 30 s becomes a definition error (no silent margin rule).
- Deferred: runtime rejection of tool timeouts above the time left.

## Tasks
- [X] 1. Time left in the context marker — done
  - [X] 1.1 Agent deadline, marker, worker deadlines, worker prompt — d351db3
  - [X] 1.2 Daemon run deadline, validation, daemon prompt (depends on 1.1) — ffcba65

## Contracts
### 1.1 Agent deadline, marker, worker deadlines, worker prompt
Goal: Agents with a deadline see the time left in the context marker, and every worker child gets a deadline from its own timeout.

Files: internal/runtime/runtime.go, internal/runtime/agent_orchestration.go, internal/runtime/runtime_test.go, internal/runtime/agent_orchestration_test.go, prompts/worker.md

Steps:
1. Add exported `Agent.Deadline time.Time` (zero = no deadline) with a doc comment.
2. Context marker (`appendContextMarker` and its call site in `RunTurn`): parts = estimate part `~Nk/Mk tokens used, ~F KB free` when an estimate exists and no compaction ran (unchanged rule), plus `<T> left` when Deadline is set. Marker = `\n\n[context: ` + parts joined by `, ` + `]`; nothing when there are no parts. Placement unchanged (last message user or tool, persisted). Without a deadline the output must be byte-identical to today.
3. T = Deadline − now: `>= 60s` → whole minutes rounded down + `m` (`7m`); `0 < d < 60s` → whole seconds + `s`; `<= 0` → `0s`.
4. `runChild`: set the child agent's Deadline to the time the child starts + its overall timeout (own timeout only, never the parent's deadline). Applies to foreground and background workers and resumes (each call gets a fresh deadline).
5. `prompts/worker.md`: insert this paragraph, as its own line, directly after the paragraph that starts "Before reading a large file":
```
Time left in the context marker is your remaining time; when it is too short for the rest of the task, stop and finish with `worker_done` status `followup`: what is done, what remains.
```

Tests:
- No deadline: marker text identical to the existing tests' expectations (existing tests keep passing unchanged).
- Deadline 7m30s ahead with estimate → `[context: ~Nk/Mk tokens used, ~F KB free, 7m left]`.
- Deadline 40s ahead, no estimate → `[context: 40s left]` appended to the last user message.
- Deadline passed → `0s left`.
- Deadline set and compaction ran this iteration → time-only marker.
- Worker child: its Deadline ≈ start + the call's timeout (default 20m when omitted), independent of a parent Deadline set earlier/later.

Do NOT: change the estimate formula, compaction logic, tool timeouts, console/Telegram code, or sysprompt.md.

Verify:
cd /mnt/DATA/Work/AI/PROJECTS/BlazeAI && go build ./... && go vet ./internal/runtime/ && set -o pipefail && go test -race ./internal/runtime/ ./internal/prompt/ 2>&1 | tail -20

Stop if: the marker call site cannot reach the time-only case without restructuring RunTurn's compaction flow, or worker child creation does not pass through runChild for some path.

### 1.2 Daemon run deadline, validation, daemon prompt
Goal: A daemon run stops 30 s before its scheduler timeout and its agent sees the time left.

Files: internal/daemons/daemons.go, internal/daemons/run.go, internal/daemons/daemons_test.go, internal/daemons/run_test.go, prompts/transport.daemon.md, skills/daemons-crud/ (only if it states timeout limits)

Steps:
1. Definition validation: `timeout` must be greater than 30s; error text `timeout must be > 30s, got %q`, aggregated like other definition errors.
2. `RunOnce`: deadline = start + def.Timeout − 30s; run the turn with `context.WithDeadline(ctx, deadline)` and set `agent.Deadline = deadline` before `RunTurn`. The footer path is unchanged (a deadline-exceeded turn error goes through `finish` like any error).
3. `prompts/transport.daemon.md`: add this bullet after the sudo bullet:
```
- Time left in the context marker is the time until this run is stopped. Give worker and shell calls timeouts below it, keeping time for the final message.
```

Tests:
- Definitions with timeout `30s` and `10s` → error; `31s` and `5m` → valid. Update fixtures using ≤ 30s.
- RunOnce with a short timeout (e.g. 31s via a fake provider that blocks until ctx done) ends with a context-deadline footer written by the run itself, well before the timeout (use a test seam for the margin only if needed to keep the test fast).
- Agent created by RunOnce has Deadline = start + timeout − 30s (±1 s).

Do NOT: change scheduler kill/footer behavior, journal lines, session modes, or runtime marker code.

Verify:
cd /mnt/DATA/Work/AI/PROJECTS/BlazeAI && go build ./... && go vet ./internal/daemons/ && set -o pipefail && go test -race ./internal/daemons/ ./internal/prompt/ 2>&1 | tail -20

Stop if: RunOnce's agent creation is not reachable for setting the deadline without changing runtime APIs beyond `Agent.Deadline`, or existing daemon definitions in tests/docs rely on timeouts ≤ 30s in a way that changes documented behavior.

## Current
Task: 1
Subtask: 1.2
Stage: close
Coder session: none
Next action: none.

## Issues
- none
