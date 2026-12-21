# Exec

WHAT: `blazeai exec` runs one standalone worker (the `worker.md` child, no delegation) on a prompt from the command line or stdin, for external orchestrators such as Claude Code, and prints a runtime-written result block on stdout.
HOW: `-p <name>` loads an optional worker definition ([worker definitions](worker.md#x-named-worker-definitions)), then the subcommand calls `runtime.RunWorker`, the worker core shared with the `worker` tool; sessions live under `{APP_HOME}/exec/workers/<id>` and resume by id like worker sessions.

## Scope
One worker run per process, resumable by session id; worker definition sets model, effort, max_turns, max_context_tokens, skills, and rules; timeout is a fixed default and context threshold defaults to config compaction unless the definition sets `max_context_tokens`. Excluded: orchestrator mode (main prompt, skills, `worker` tool), background jobs, Telegram delivery, first-run setup, catalog sync, memory reports.

## Requirements

### [X] Command line
`blazeai exec [-p <name>] [-session <id>] [-dir <path>] [-skill <name>]... ["prompt"]`, recognized only as the first argument and dispatched before global flag parsing, with its own flag set. The prompt is the single positional argument, or stdin when none is given and stdin is not a terminal; more than one positional argument, a terminal stdin without argument, or a trimmed empty prompt is an error. `-dir` must be an existing directory (made absolute); default is the current directory. Startup is non-interactive: app-home bootstrap, MCP client script install, `config.Load` (no first-run, no catalog sync, as `-daemon`), embedded assets; SIGINT/SIGTERM cancel the run.
Sources: `main.go` (`runExec`), `internal/headless/args.go` (`Parse`), `internal/headless/settings.go` (`LoadSettings`)

### [X] Worker definitions
`-p <name>` loads `{APP_HOME}/workers/<name>.md` via `workerdef.Load` in `LoadSettings` (`internal/headless/settings.go`); `{APP_HOME}/profiles/` is abandoned and never read. Defaults without `-p` or with unset keys: model `worker_model` else `default_model`, reasoning `worker_reasoning` else `""`, `max_turns` = `worker_max_turns`, timeout 20 minutes, max context = config compaction default. A set definition `model` replaces the model and sets reasoning to definition `effort` (may be `""`); effort-only replaces reasoning; a set `max_turns` replaces the default; a set `max_context_tokens` replaces max context. Effective model resolved via `cfg.ResolveModelAdapter` and definition validated via `workerdef` `Definition.Check` (set effort must be in adapter `ReasoningLevels`). Definition body (loader-trimmed) becomes rules through `Settings.Rules` -> `WorkerRequest.Rules`, substituted for `{PROFILE_RULES}`; variable-expansion rendering is described in [named worker definitions](worker.md#x-named-worker-definitions) and [prompts](../prompts/prompts.md#x-workers-list-in-main-prompt). Definition `skills` (`Settings.Skills`) union before `-skill` flags in `Execute`; `required_skills` ignored (no delegating session, never resolved/gated). Missing/invalid definition = `LoadSettings` error in `main.go` `runExec` before `Execute`, exit 1, no session created; legacy keys `reasoning`/`timeout` are unknown frontmatter keys -> errors.
Sources: `internal/headless/settings.go` (`LoadSettings`, `Settings`), `internal/headless/run.go` (`Execute`), `internal/headless/args.go` (`Parse`), `internal/workerdef/workerdef.go` (`Load`, `Definition.Check`), `main.go` (`runExec`)

### [X] Worker run and resume
`runtime.RunWorker` runs the worker core shared with the `worker` tool: `worker.md` prompt, base tools minus `worker` and `load_skill`, plus `worker_done`, `compact`, `append_note`; sudo denied, secret requests declined, background refused, as for worker children. A new run creates `{APP_HOME}/exec/workers/<id>`; `-session <id>` resumes an existing one, appending the prompt to `task.md` as `[UPDATE]`; a missing id is `session <id> not found`. A non-blocking `run.lock` flock in the session folder, taken in `OnStart` before the child agent is built, rejects a concurrent run of the same session (`session <id> is already running`). A `done` answer is returned, not saved as a memory report.
Sources: `internal/runtime/agent_orchestration.go` (`RunWorker`, `runChildCore`), `internal/headless/run.go` (`Execute`)

### [X] Exec skills
Repeatable `-skill <name>` (an empty value is `-skill requires a skill name`) passes skill names in order to `WorkerRequest.Skills`, with the semantics of the `worker` tool's `skills` parameter ([worker delegation](worker.md)): bodies rendered in the worker system prompt, resolved ids stored in the session's `skills` file, merged on `-session` resume, no flag leaves the stored set unchanged. An unknown name is `unknown skill "<name>"; use a name from [SKILLS]` on stderr, exit 1, before any session is created. With `-p`, definition skills come first, then `-skill` flags (see [Worker definitions](#x-worker-definitions)).
Sources: `internal/headless/args.go` (`Parse`), `internal/headless/run.go` (`Execute`), `internal/runtime/agent_orchestration.go` (`RunWorker`)

### [X] Output and exit codes
The session id, status, outcome, and notes path come from the runtime, never from the model. At start stderr gets `session: <id>`; during the run one stderr line per tool or maintenance call and per system notice: `HH:MM:SS <tool>: <first line of args, at most 120 runes>`. On completion stdout gets exactly:
```
--- result ---
session: <id>
status: <done|followup|completed-with-warning>
[outcome: <outcome>]           (done only)
[notes: <path>]                (when the worker wrote notes)

<answer>
```
Exit codes: `0` done; `3` followup or completed-with-warning (no `worker_done`, last assistant message used); `1` error. On error stderr gets `session: <id>` (when known) and `error: <message>`; a hard timeout or cancellation is an error, resumable with `-session`.
Rationale: progress on stderr lets a user watch a background run live, while the marker lets the caller read only the result and keep progress out of its context.
Sources: `internal/headless/run.go` (`formatResult`, `exitCode`, `progressLine`)

### [X] Session retention
Before each run, sessions in `{APP_HOME}/exec/workers` beyond the 50 most recent (by `session.json` modification time; folders without it rank oldest) are deleted under their `run.lock`; a session whose lock is held is skipped; a deletion failure is an error.
Sources: `internal/headless/retention.go` (`PruneSessions`)
