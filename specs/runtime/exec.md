# Exec

WHAT: `blazeai exec` runs one standalone worker (the `worker.md` child, no delegation) on a prompt from the command line or stdin, for external orchestrators such as Claude Code, and prints a runtime-written result block on stdout.
HOW: The subcommand loads an optional JSON profile, then calls `runtime.RunWorker`, the worker core shared with the `worker` tool; sessions live under `{APP_HOME}/exec/workers/<id>` and resume by id like worker sessions.

## Scope
One worker run per process, resumable by session id; profiles for model, reasoning, context threshold, timeout, and turn budget. Excluded: orchestrator mode (main prompt, skills, `worker` tool), background jobs, Telegram delivery, first-run setup, catalog sync, memory reports.

## Requirements

### [X] Command line
`blazeai exec [-p <profile>] [-session <id>] [-dir <path>] [-skill <name>]... ["prompt"]`, recognized only as the first argument and dispatched before global flag parsing, with its own flag set. The prompt is the single positional argument, or stdin when none is given and stdin is not a terminal; more than one positional argument, a terminal stdin without argument, or a trimmed empty prompt is an error. `-dir` must be an existing directory (made absolute); default is the current directory. Startup is non-interactive: app-home bootstrap, MCP client script install, `config.Load` (no first-run, no catalog sync, as `-daemon`), embedded assets; SIGINT/SIGTERM cancel the run.
Sources: `main.go` (`runExec`), `internal/headless/args.go`

### [X] Profiles
`-p <name>` reads `{APP_HOME}/profiles/<name>.json` (name: letters, digits, `-`, `_`). Strict JSON object: unknown keys, trailing data, wrong types, and out-of-range values are errors naming the file and key; `null` counts as absent. A missing profile file is an error. All keys are optional; a missing key (or no `-p`) uses the configured default:
- `model` — must resolve through `cfg.ResolveModelAdapter`; default `worker_model` when set, else `default_model` (profile `model` overrides).
- `reasoning` — must be one of the model's declared `reasoning_levels`; default `worker_reasoning` when set, else the model's default level (profile `reasoning` overrides).
- `max_context_tokens` — compaction threshold within `MinContextTokensControl`–`MaxContextTokensControl`; default `compaction.maxContextTokens`.
- `timeout` — minutes, 5–120 (the `worker` tool range); default 20.
- `max_turns` — positive integer; default `worker_max_turns`.
Rationale: defaults come from the config that governs worker children, so an exec run without a profile behaves like a `worker` tool call.
Sources: `internal/headless/profile.go` (`LoadSettings`)

### [X] Profile rules
With `-p <name>`, an optional `{APP_HOME}/profiles/<name>.md` beside the required JSON profile holds worker rules. `LoadSettings` reads it once at start: absent → no rules; any other read error → `cannot read profile <path>: …`; empty after trimming → `<path>: profile rules are empty` (exit 1). Without `-p` the file is never read. The trimmed text travels in `WorkerRequest.Rules` to the child `Builder.Rules` and is substituted verbatim (no variable rescanning) for `{PROFILE_RULES}` in `prompts/worker.md`, section `[PROFILE RULES]` before `[REQUEST]`, on every LLM call. It is never written to `task.md` or session messages, so compaction never summarizes it and a resumed run (new process) uses the file's current content. Without rules, and for `worker` tool children, the section is empty.
Rationale: callers such as Claude Code get standing executor conventions (scope, tests, verification, no Git writes) without repeating them in every prompt; the system prompt is rebuilt per call, so the rules survive compaction and resume unchanged.
Sources: `internal/headless/profile.go` (`LoadSettings`), `internal/headless/run.go` (`Execute`), `internal/runtime/agent_orchestration.go` (`WorkerRequest`, `RunWorker`, `runChildCore`), `internal/prompt/prompt.go` (`Builder`, `BuildRuntimePart`), `prompts/worker.md`

### [ ] Worker definitions replace profiles
Description: `-p <name>` loads the worker definition `{APP_HOME}/workers/<name>.md` ([worker definitions](worker.md#named-worker-definitions)) instead of a JSON profile; `{APP_HOME}/profiles/` files are abandoned and never read. Defaults without `-p` or with unset keys: model `worker_model` else `default_model`; reasoning `worker_reasoning` else `""`; `max_turns` = `worker_max_turns`; timeout 20 minutes; max context = the config default. Definition `model`/`effort`/`max_turns` override with the worker inheritance rule (model set, effort unset → reasoning `""`). The definition body becomes the worker rules; definition `skills` union with `-skill` flags; `required_skills` is ignored (no delegating session). A missing or invalid definition is an error (exit 1) before any session is created; legacy JSON profile keys (`reasoning`, `timeout`, `max_context_tokens`) are unknown frontmatter keys and therefore errors.
Acceptance: no `-p` keeps today's defaults; each definition field set/unset resolves per the inheritance rule; definition skills union with `-skill`; body reaches the child as rules; missing definition and unknown keys exit 1 with no session folder; files under `profiles/` have no effect; `required_skills` does not block an exec run.

### [X] Worker run and resume
`runtime.RunWorker` runs the worker core shared with the `worker` tool: `worker.md` prompt, base tools minus `worker` and `load_skill`, plus `worker_done`, `compact`, `append_note`; sudo denied, secret requests declined, background refused, as for worker children. A new run creates `{APP_HOME}/exec/workers/<id>`; `-session <id>` resumes an existing one, appending the prompt to `task.md` as `[UPDATE]`; a missing id is `session <id> not found`. A non-blocking `run.lock` flock in the session folder, taken in `OnStart` before the child agent is built, rejects a concurrent run of the same session (`session <id> is already running`). A `done` answer is returned, not saved as a memory report.
Sources: `internal/runtime/agent_orchestration.go` (`RunWorker`, `runChildCore`), `internal/headless/run.go` (`Execute`)

### [X] Exec skills
Repeatable `-skill <name>` (an empty value is `-skill requires a skill name`) passes skill names in order to `WorkerRequest.Skills`, with the semantics of the `worker` tool's `skills` parameter ([worker delegation](worker.md)): bodies rendered in the worker system prompt, resolved ids stored in the session's `skills` file, merged on `-session` resume, no flag leaves the stored set unchanged. An unknown name is `unknown skill "<name>"; use a name from [SKILLS]` on stderr, exit 1, before any session is created. Profiles have no skills key.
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
