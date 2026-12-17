# Replace the kill tool with a jobs tool
Status: completed

## Request
New `jobs` tool: without parameters it returns the jobs and how long they
have been running; optional parameter `kill` with a list of job numbers.
Remove the `kill` tool.

## Scope
Done: `jobs` tool (listing, multi-kill), `kill` tool and its description
removed, shared elapsed formatter.
Not done: console `/kill` and Telegram behavior (unchanged), notification
formats, background launch rules.
Acceptance: `specs/runtime/background-jobs.md` → "jobs tool"; tests pass
with `-race` for runtime, tools, console.

## Decisions
- "pid list" means background job numbers (`#n`), not OS process ids: the
  model only knows job numbers.
- Listing shows running and finished-undelivered jobs, like the console
  lanes; finished ones show `done` instead of elapsed time.
- Elapsed format is the console lane format; one formatter in runtime,
  reused by console (no duplicate).
- `kill` given: kill results only, no listing appended (fewest tokens).

## Tasks
- [X] 1. jobs tool replaces kill — delivered
  - [X] 1.1 Implement jobs tool, remove kill tool — this commit

## Contracts
### 1.1 Implement jobs tool, remove kill tool
Goal: Replace the main-agent `kill` tool with a `jobs` tool that lists background jobs with elapsed time and optionally kills a list of jobs.

Files: internal/tools/kill_tool.go (delete), internal/tools/kill_tool_test.go (delete), internal/tools/jobs_tool.go (new), internal/tools/jobs_tool_test.go (new), internal/tools/tool_docs_test.go, prompts/tools/kill.md (delete), prompts/tools/jobs.md (new), internal/runtime/runtime.go, internal/runtime/jobs.go, internal/runtime/jobs_test.go, internal/runtime/runtime_test.go, internal/console/jobs.go, internal/console/jobs_test.go

Steps:
1. Runtime: move the elapsed formatter from console (`formatJobElapsed`: `14s`, `2m14s`, `1h02m`) to runtime as exported `FormatJobElapsed(time.Duration) string`; console lanes call it (delete the console copy, keep lane output identical).
2. Runtime: add an Agent method returning the job listing text from `Jobs()` at the current time: one line per job, by id, `#<n> <kind> <elapsed> · <purpose>` for running, `#<n> <kind> done · <purpose>` for finished-undelivered, joined by "\n"; no jobs: `no background jobs`.
3. Tools: `jobs` tool (`jobs_tool.go`) with two runtime callbacks (listing text; kill one job returning error). Schema: object, property `kill` = array of integers, nothing required. Execute: `kill` absent or empty → listing text; otherwise for each id in order call kill and emit `job #<n> killed` or the callback error text unchanged, one line each, joined by "\n". Invalid args → `error: invalid arguments: <err>` as other tools. FormatArgs: empty without kill, else `kill #a #b`.
4. `NewAgent` registers `jobs` instead of `kill`, same condition (not for transport `daemon`; never in worker children). Kill callback: `agent.KillJob(job, false)`.
5. Delete the kill tool, its test, and `prompts/tools/kill.md`. Add `prompts/tools/jobs.md` with exactly:
```
# jobs

List background jobs with elapsed time.

## kill (integer array, optional)
Job numbers to kill instead; no result message follows for them.
```

Tests:
- jobs tool: no args → listing callback text; `{"kill":[]}` → listing; `{"kill":[2,5]}` with 2 ok and 5 failing → `job #2 killed\n<error text for 5>`, kill called in order; bad JSON → `error: invalid arguments: …`.
- runtime listing: none → `no background jobs`; running shell job → `#1 shell <elapsed> · <purpose>`; finished undelivered → `#1 shell done · <purpose>`.
- `FormatJobElapsed`: 14s, 2m14s, 1h02m (move the existing console test cases).
- tool docs test: `jobs` definition loads and matches its schema (replace the kill case); main agent registers `jobs` and not `kill`; daemon transport and worker children get neither (adapt existing kill registration tests).
- Console lane tests unchanged in expected output.

Do NOT: change console `/kill`, Telegram, notification formats, `KillJob` semantics or error texts, background launch rules, sysprompt.

Verify:
cd /mnt/DATA/Work/AI/PROJECTS/BlazeAI && go build ./... && go vet ./internal/runtime/ ./internal/tools/ ./internal/console/ && set -o pipefail && go test -race ./internal/runtime/ ./internal/tools/ ./internal/console/ ./internal/prompt/ 2>&1 | tail -20 && ! grep -rn '"kill"' --include=*.go internal/tools internal/runtime | grep -v _test

Stop if: another package references `NewKillTool` or the `kill` tool name, or the prompt loader needs changes beyond adding/removing files.

## Current
Task: 1
Subtask: 1.1
Stage: close
Coder session: ae0855f104f310bd3
Next action: none; plan completed.

## Issues
- Contract Verify grep for '"kill"' matches the required `kill` argument; check superseded by review.
