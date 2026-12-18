# blazeai exec: standalone worker runs from the command line
Status: active

## Request
Use BlazeAI from the command line, e.g. from Claude Code instead of the `coder` agent: `blazeai exec` with a prompt and optionally a profile (default config when none), does the task and returns the result. Worker only, no delegation. Session id must come from the software, not the model. Progress must be visible while it runs.

## Scope
Done: `exec` subcommand, JSON profiles, worker run and resume via exported runtime core, stdout result block, stderr progress, exit codes, session lock and retention; spec `specs/runtime/exec.md`.
Not done: orchestrator mode, background jobs in exec, Telegram delivery, changes to global Claude rules (separate operation after delivery).
Acceptance: all `[ ]` sections of `specs/runtime/exec.md` met; `go test -race ./...`, gofmt, go vet pass; manual run `blazeai exec "..."` against a real model prints the result block and progress.

## Decisions
- Name `exec`; subcommand (first argument), not a flag; other modes unchanged.
- Worker only (`worker.md`, no `worker`/`load_skill`): the caller is the orchestrator; a second orchestrator layer costs tokens and hides results.
- Reuse the `worker` tool core (`runChild`) through an exported structured API; the `worker` tool output stays byte-identical.
- Profile = strict JSON `{APP_HOME}/profiles/<name>.json`, all keys optional, defaults from config; missing file is an error.
- Session id, status, outcome, notes path are written by Go code; only `<answer>` is model text.
- stdout: `--- result ---` block only; stderr: `session: <id>` at start, one progress line per tool call, errors. Exit 0 done, 3 followup/completed-with-warning, 1 error.
- Hard timeout/cancel is an error (exit 1) with the session id; resume with `-session`.
- `done` answer printed, not saved as memory report (no parent session to own it).
- Sessions `{APP_HOME}/exec/workers/<id>`; `run.lock` flock per session; keep 50 most recent.
- No catalog sync and no first-run on exec startup (same as `-daemon`).
- Deferred: orchestrator mode with workers; `-v`/quiet flags.

## Tasks
- [ ] 1. `blazeai exec` command with profiles, resume, result block, progress
  - [X] 1.1 Exported runtime worker core (RunWorker)
  - [ ] 1.2 `internal/headless` package and `exec` subcommand wiring (depends on 1.1)

## Contracts
### 1.1 Exported runtime worker core (RunWorker)
Goal: expose the worker child run as a structured runtime API usable without a parent Agent, keeping the `worker` tool behavior unchanged.
Files: `internal/runtime/agent_orchestration.go`, `internal/runtime/agent_orchestration_test.go` (new test file in `internal/runtime/` allowed).
Steps:
1. Split `runChild` into a core that returns a structured result and the existing `runChild` wrapper, which formats exactly as today (result text, errors via `formatChildError`, activity events, memory report via `workerReportBody`). The `worker` tool's output, errors, and events must stay byte-identical.
2. Core result carries: session id (set whenever known, also on error), status (`done`, `followup`, or `completed-with-warning` when `worker_done` was not called and the last assistant message is used), outcome, answer, notes path (`<folder>/notes.md` when it exists, else empty). Core errors are plain (no `formatChildError` decoration); the wrapper decorates.
3. Add a reasoning level to the child snapshot (`childParent`), passed to agent construction (`newAgent` already takes one); tool-launched workers keep `""`.
4. Add exported API:
   - `type WorkerRequest struct`: Root (folder holding `workers/<id>`), SessionID, Task, Config, Model, ReasoningLevel, OS, PromptsFS, SkillsFS, WorkDir, MaxContextTokens, MaxTurns, Timeout (`time.Duration`), OnStart `func(sessionID, folder string) error`, OnActivity `func(AgentActivity)`.
   - `type WorkerResult struct`: SessionID, Status, Outcome, Answer, NotesPath.
   - `func RunWorker(ctx context.Context, req WorkerRequest) (WorkerResult, error)`: runs the core with these values (transport name irrelevant for worker prompts; use `"exec"`). OnStart is called after the session is opened/created and before the child agent is built; its error aborts the run and is returned. OnActivity receives the same events the tool path emits (nil allowed: no events). On `done` it does NOT write a memory report. Result.SessionID is filled on error whenever the id is known.
5. WHAT/HOW doc comments on the exported types and function.
Tests:
- RunWorker with a fake provider that calls `worker_done` done: result status `done`, outcome and answer exact, no `memory/` folder under Root, folder `Root/workers/<id>` exists, OnStart got the same id and folder.
- followup: status `followup`, answer exact.
- No `worker_done`, final assistant text: status `completed-with-warning`, answer = that text.
- Resume: second call with returned SessionID appends `[UPDATE]` + new task to `task.md`; unknown id returns error and result.SessionID = that id.
- OnStart returning error: RunWorker returns it, provider never called.
- Reasoning level passed through to the child agent (assert on the agent/client level via the existing test seams).
- Existing `agent_orchestration_test.go` tests pass unchanged (tool path byte-identical).
Do NOT: change `worker` tool output, error text, memory report format, prompts, tool registry filtering, turn budget logic; add a new package; touch `main.go`.
Verify: `gofmt -l internal/runtime`, `go vet ./internal/runtime/`, `go test -race ./internal/runtime/`.
Stop if: the tool path cannot stay byte-identical; tests need a fake-provider seam that does not exist; reasoning level cannot be passed without changing `newAgent`'s signature.

### 1.2 `internal/headless` package and `exec` subcommand wiring
Goal: deliver `blazeai exec` per `specs/runtime/exec.md` on top of `runtime.RunWorker`.
Files: new `internal/headless/` (package `headless`, files and tests), `main.go`, `main_test.go` (if present; else a new test file in package main).
Steps:
1. Spec `specs/runtime/exec.md` sections "Command line", "Profiles", "Worker run and resume", "Output and exit codes", "Session retention" are the contract; implement them exactly (keys, ranges, defaults, literals, exit codes, line formats).
2. `main.go`: when `os.Args[1] == "exec"`, dispatch to the exec path with `os.Args[2:]` before global flag parsing; own `flag.FlagSet` with `-p`, `-session`, `-dir`. Startup: OS detection, `platform.Bootstrap`, app home, `installMCPClient`, `config.Load` (no `loadRuntimeConfig`, no `SyncModelCatalog`), `prepareBuiltinAssets`, `signal.NotifyContext` for SIGINT/SIGTERM. Exec writes its own stderr lines (`session: <id>` when known, `error: <message>`) and exits via `os.Exit` with 0, 3, or 1; it never goes through the `blazeai: ` error path of `run()`.
3. `headless`: profile load and validation (`DisallowUnknownFields`, reject trailing data), defaults resolution from config (`roles.worker` → `roles.default`, `compaction.maxContextTokens`, `worker_max_turns`, timeout 20 min, reasoning `""`), reasoning validated against `cfg.ResolveModelAdapter(model)` declared levels; profile name validated (letters, digits, `-`, `_`).
4. Prompt input: one positional arg, or stdin when none and stdin is not a terminal (`golang.org/x/term`, already a dependency); trimmed empty prompt is an error.
5. Run: `RunWorker` with Root `{APP_HOME}/exec`; OnStart prints `session: <id>` to stderr and takes a non-blocking flock on `<folder>/run.lock` (held until exit; locked → error `session <id> is already running`); OnActivity prints progress lines (tool_call kinds and system notices only) to stderr.
6. Retention before the run: keep the 50 most recent `{APP_HOME}/exec/workers/*` by `session.json` mtime; skip entries whose `run.lock` is held; folders without `session.json` count as oldest; deletion error is fatal.
7. File header comment and WHAT/HOW doc comments.
Tests:
- Profile: valid full profile; empty `{}` → all defaults; unknown key, wrong type, trailing data, timeout 4 and 121, max_turns 0, max_context_tokens out of range, unknown model, undeclared reasoning, missing file, invalid name → errors naming the key/file.
- Defaults: `roles.worker` empty → `roles.default`.
- Args: two positional args → error; no arg and terminal stdin → error; empty prompt → error; `-dir` missing → error.
- Output: result block formatting for done (with outcome, with/without notes), followup, completed-with-warning exact literals; exit code mapping 0/3/1.
- Progress line: `HH:MM:SS tool: first line`, multi-line args cut to first line, >120 runes truncated.
- Retention: 52 sessions → 50 newest remain; a locked old session survives.
- Lock: second OnStart on a held session → error.
Do NOT: change console/telegram/daemon behavior or global flag parsing for other modes; run catalog sync or first-run; write memory reports; add dependencies; print anything but the result block to stdout.
Verify: `gofmt -l .`, `go vet ./...`, `go test -race ./...`, `go build -o /tmp/blazeai .`, then `/tmp/blazeai exec -p nonexistent "x"; echo $?` (expect error and 1).
Stop if: `RunWorker` lacks a field needed by the spec; a spec literal conflicts with existing behavior; stdin detection needs a new dependency.

## Current
Task: 1
Subtask: 1.2
Stage: implement
Coder session: a60d45dac95eb3a85
Next action: launch coder with contract 1.2 unchanged; RunWorker passes Timeout unchanged (exec must set 20 min default)

## Issues
- none
