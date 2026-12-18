# Exec

WHAT: `blazeai exec` runs one standalone worker (the `worker.md` child, no delegation) on a prompt from the command line or stdin, for external orchestrators such as Claude Code, and prints the runtime-written result block on stdout.
HOW: The subcommand loads an optional JSON profile, then calls the runtime worker core shared with the `worker` tool; sessions live under `{APP_HOME}/exec/workers/<id>` and resume by id like worker sessions.

## Scope
One worker run per process, resumable by session id; profiles for model, reasoning, context threshold, timeout, and turn budget. Excluded: orchestrator mode (main prompt, skills, `worker` tool), background jobs, Telegram delivery, first-run setup, catalog sync, persistent memory reports.

## Requirements

### [ ] Command line
Description: `blazeai exec [-p <profile>] [-session <id>] [-dir <path>] ["prompt"]`, recognized only as the first argument; no other mode flag combines with it. The prompt is the single positional argument, or stdin when none is given and stdin is not a terminal; more than one positional argument, or an empty prompt, is an error. `-dir` must be an existing directory (made absolute); default is the current directory. Startup is non-interactive: `config.Load` only (no first-run, no catalog sync, as `-daemon`), embedded assets and the MCP client script installed as on other paths; SIGINT/SIGTERM cancel the run.
Acceptance: `blazeai exec "task"` and `echo task | blazeai exec` run a worker in the current directory; invalid combinations fail with exit 1 and an error on stderr before any LLM call.

### [ ] Profiles
Description: `-p <name>` reads `{APP_HOME}/profiles/<name>.json` (name: letters, digits, `-`, `_`). Strict JSON object; unknown keys, trailing data, wrong types, and out-of-range values are errors. All keys are optional; a missing key (or no `-p`) uses the configured default:
- `model` — must resolve through `cfg.ResolveModelAdapter`; default `roles.worker`, else `roles.default`.
- `reasoning` — must be one of the model's declared `reasoning_levels`; default the model's default level.
- `max_context_tokens` — compaction threshold within `MinContextTokensControl`–`MaxContextTokensControl`; default `compaction.maxContextTokens`.
- `timeout` — minutes, 5–120 (the `worker` tool range); default 20.
- `max_turns` — positive integer; default `worker_max_turns`.
A missing profile file is an error, never the defaults.
Acceptance: each invalid case fails before the worker starts with a message naming the file and key.
Rationale: defaults come from the same config that governs worker children, so an exec run without a profile behaves like a `worker` tool call.

### [ ] Worker run and resume
Description: the run uses the runtime worker core shared with the `worker` tool: `worker.md` prompt, base tools minus `worker` and `load_skill`, plus `worker_done`, `compact`, `append_note`; sudo denied, secret requests declined, background refused (as for worker children). A new run creates `{APP_HOME}/exec/workers/<id>`; `-session <id>` resumes an existing one, appending the prompt to `task.md` as `[UPDATE]`; a missing id is an error. A `run.lock` flock in the session folder rejects a concurrent run of the same session. A `done` answer is printed, not saved as a memory report.
Acceptance: a `followup` run resumed with `-session` continues the same session with the new prompt appended.

### [ ] Output and exit codes
Description: the session id comes from the runtime, never from the model. At start stderr gets `session: <id>`; during the run one stderr line per tool or maintenance call and per system notice: `HH:MM:SS <tool>: <first line of args, at most 120 runes>`. On completion stdout gets exactly:
```
--- result ---
session: <id>
status: <done|followup|completed-with-warning>
[outcome: <outcome>]           (done only)
[notes: <path>]                (when the worker wrote notes)

<answer>
```
Exit codes: `0` done; `3` followup or completed-with-warning (no `worker_done`, last assistant message used); `1` error. On error stderr gets `session: <id>` (when known) and `error: <message>`; a session that reached the worker can be resumed with `-session`.
Acceptance: an orchestrator reading stdout from the marker gets the session id, status, and answer only; progress never reaches stdout.
Rationale: progress on stderr lets a user watch a background run live, while the marker lets the caller read only the result and keep progress out of its context.

### [ ] Session retention
Description: at start, before the new run, sessions in `{APP_HOME}/exec/workers` beyond the 50 most recent (by `session.json` modification time) are deleted, skipping any whose `run.lock` is held; a deletion failure is an error.
Acceptance: after more than 50 runs only the 50 most recent sessions remain.
