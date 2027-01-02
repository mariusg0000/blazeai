# Tools

WHAT: The native tool registry the model can call, with descriptions kept in prompt files and uniform conventions for arguments, errors, and display.
HOW: `Tool` interface (Name, Parameters schema without descriptions, Execute, FormatArgs); descriptions are merged from `prompts/tools/<tool>.md` at registration.

## Scope
Tool registry, description files, and the native tools. Worker delegation: [worker](../runtime/worker.md).

## Requirements

### [X] Registry and description files
- `prompts/tools/<tool>.md`: `# <tool>`, the tool description, then `## <path> (<type>, required|optional)` sections (nested paths `a.b`, array items `a[].b`). Every property needs a section; a section without text sends the property without a description, for parameters whose name says enough. `tools.LoadDocs` parses them from the embedded prompts FS at agent creation (a format error fails creation: `cannot load tool descriptions: …`). `Docs.Definition` merges the texts into the schema keeping key and property order, and rejects a missing file or section, an unknown section, a type or required mismatch, or a description left in Go. `Registry` (`NewRegistry(docs)`; Register panics on a duplicate, nil docs, or a description mismatch, naming tool and file; Get, All sorted, Filter, Remove, Clone, `AllToOpenAI`).
- Errors start with `error: `; arguments parse via `ParseToolCallArgs[T]`. `purpose` (one user-visible sentence stating why the call is needed, shown by transports, never truncated) is schema-required on every tool except `compact` (label `Compacting context`), `append_note` (`Note: <title>`), `load_skill` (`Skill: <name>`), and `worker_done` (display: `followup`, else its outcome, else its status); fallback display fields truncate at 50 characters.
- Base tools for main and worker children: shell, load_skill, replace_block, read_file, write_file, fetch, search, worker, compact ([web](web.md)); children drop `worker` and `load_skill` and gain `worker_done` and `append_note` ([worker](../runtime/worker.md), [notes](../sessions/notes.md)).
Rationale: descriptions in Go files as single-line JSON were hard to read; one file per tool shows exactly what the model receives, and embedded files make any error a build-content defect worth failing on immediately.
Sources: `internal/tools/tools.go`, `internal/tools/tool_docs.go`, `prompts/tools/`

### [X] Shell tools
`shell` and `sudo_shell` share `command`, `purpose`, optional `background` ([background jobs](../runtime/background-jobs.md)), and optional `timeout` (seconds, default 60, allowed 30–600; outside it `error: timeout must be between 30 and 600 seconds; the command was not run`). Both run through `platform.SelectShell` (`bash -c`) in the work dir with merged extra env. Output: `exit_code: N` always, `stdout:`/`stderr:` sections when non-empty; combined memory cap `MaxShellOutputBytes` = 10 MiB, on exceed the process group is killed and the error asks to narrow the command or redirect to a file; below the cap the runtime output bound applies ([context limits](../sessions/context-limits.md)). The shell runs in a new session without a controlling terminal; abort or timeout kills the process group (SIGKILL) and returns `aborted by user` or `timeout <N>s exceeded` with partial output.

After [approval](../runtime/core.md#x-sudo-pipeline), `sudo_shell` validates the password through a private file descriptor and closes it before running the submitted command. Failed validation stops the command. The submitted command must include its own `sudo` where needed; the tool does not prefix it with `sudo`.
Sources: `internal/tools/shell.go`, `internal/tools/shell_process_linux.go`, `prompts/tools/shell.md`, `prompts/tools/sudo_shell.md`

### [X] read_file and write_file
- `read_file`: `file_path`, `purpose`, optional `offset`/`limit` (line range); relative paths resolve against the work dir. A whole read is limited to 300 KB (the error suggests a line range or rg); success wraps content in `<file_content path>…</file_content>`. A ranged read (either given) splits on `\n`, clips to the file, wraps as `<file_content path lines a–b of N>`, has no file-size cap, returned text capped at 300 KB; values below 1, an offset past the end, or a range on an image are errors. Images: [images](images.md).
- `write_file`: `file_path`, `content`, `purpose`; `MkdirAll` parent 0755; full overwrite 0644; success `ok`; the description steers partial changes of existing files to `replace_block`.
Sources: `internal/tools/read_file.go`, `internal/tools/write_file.go`

### [X] replace_block
`file_path` plus required `blocks` array of `{old_block, new_block}` (no single-block form). Exact byte matching against the original disk content; per-block failures: `not found`, `K matches (lines …)`, `overlaps block M` (touching ranges allowed). Any failure writes nothing and returns `error: no changes written`, one `block N: …` line per failure, and reload guidance. Replacements are spliced at the original offsets from the end backward; an empty `new_block` deletes; success `ok: N block(s) replaced`; permission bits are preserved. Label: `Editing: <path> — <purpose>`; path relative to the work dir, or `…/<base name>` outside it.
Sources: `internal/tools/replace_block.go`

### [X] load_skill, compact, worker tools
- `load_skill`: `name` only (trailing `.md` normalized); the description asks not to reload a skill whose text is in context; returns `Skill loaded: <display-name>\n\n<body>` as an ordinary persisted tool message ([skills](../prompts/skills.md)).
- `compact`: no arguments; sets a compaction request ([compaction](../sessions/compaction.md)).
- `worker`, `worker_done`, `append_note`: [worker](../runtime/worker.md), [notes](../sessions/notes.md).
Sources: `internal/tools/skill_tools.go`, `internal/tools/compact_tool.go`, `internal/tools/worker_tools.go`

### [X] Model change
`model_change` is available only to the console and Telegram main agents. It requires a nonblank string `purpose` and accepts an optional string `model`. The tool label shows the requested model or `List favorites`, followed by the full purpose. Without `model`, it lists distinct favorites in saved order, omitting unresolvable models and invalid saved efforts. Validation uses local configuration and catalog data, with no network checks. An exact favorite ID selects its saved pair. `user` restores the latest manual pair, even if it is not a favorite. Invalid requests return an error without selecting a substitute. See [activation timing](../runtime/core.md#x-volatile-main-model-selection).

Skills that switch models define each stage's entry, exact favorite ID, exit, and next stage or restoration. They request the switch alone and wait for success. If it fails, they list eligible favorites, ask for a replacement, and resume the blocked stage after a successful switch. Permanent changes require authorization and a skill reload.
Sources: `internal/tools/model_change_tool.go`, `prompts/tools/model_change.md`, `internal/runtime/model_change.go`, `internal/runtime/runtime.go` (`NewAgent`), `skills/skill-crud.md`

## Constraints
Secrets (API keys in `config.json` 0600, the context-scoped sudo password) never enter session JSON or prompts. See the [sudo approval boundary](../runtime/core.md#x-sudo-pipeline).
