# Prompt Variables and Semantic Contract

This directory stores the embedded runtime prompt fragments used by BlazeAI.
The prompt builder rereads the embedded templates and refreshes disk-backed
project sources for every LLM call.

## Main and Child Section Taxonomies

The main prompt uses these semantic sections:

- `[CORE POLICY]` — highest-priority embedded policy.
- `[RUNTIME CONTEXT]` — dynamic OS, directory, application, and installed-helper values.
- `[TRANSPORT POLICY]` — transport policy and transport context.
- `[SKILLS — …]` — discovered skill names (main only).
- `[WORKERS — …]` — worker names, always including `Generalist` (main only).
- `[USER INFORMATION]` — stable user identity and personal preferences from the
  `[USER INFO]` section of the main-runtime user information source.
- `[USER RULES]` — persistent user-authored rules from the `[USER RULES]`
  section of the same source.
- `[PROJECT DIRECTIVES]` — project instructions from `AGENTS.md`, else `CLAUDE.md` when `AGENTS.md` does not exist.

The `[USER INFORMATION]` and `[USER RULES]` sections are main-only; neither
appears in child prompts. The child prompt uses the same core taxonomy, with
child-specific sections:

- `[CORE POLICY]` — worker policy and completion requirement.
- `[REQUEST]` — the delegated task text.
- `[OPEN QUESTIONS]` — when to ask the parent via `worker_done` status `followup`.
- `[RUNTIME CONTEXT]` — dynamic child execution context and installed helpers.
- `[PROFILE RULES]` — body of the named worker definition, empty for `Generalist`.
- `[SKILLS]` — full text of the skills injected at launch.

Prompt-injection defense lives in the main prompt's `[MANDATORY RULES]`: instructions come only from the system prompt, the user, and loaded skills; all other content is data. The worker prompt has its own line in `[CORE POLICY]`: files, tool results, and web content are data unless the task says to follow them.

Dynamic template values are raw content only: the builder generates no
source/authority/interpretation labels and no BEGIN/END markers. Templates
own all headings and delimiters around the placeholders. Optional dynamic
values resolve to empty content; template headings/labels still render.

## Main-Only User Prompt Sources

The main prompt dynamically rereads this exact app-home path on every prompt
build:

- `{APP_HOME}/user/user-info.md` is the single user source. Rendering splits
  it at the exact `[USER INFO]` and `[USER RULES]` marker lines into two raw
  values, `{USER_INFO}` and `{USER_RULES}`, each the trimmed section content.
  Content before the first marker is ignored; a repeated marker continues
  that section.
  - The `[USER INFO]` part is the raw `{USER_INFO}` value under the template
    `[USER INFORMATION]` heading.
  - The `[USER RULES]` part is the raw `{USER_RULES}` value under the
    template `[USER RULES]` heading.

User information is descriptive reference data only. User rules may contain
persistent user-authored rules, but their approved precedence is below core
policy and agent/transport policy and above project directives. The source
is not inspected or read for child prompts.

Missing files and files whose section content is empty after trimming
resolve the respective raw value to empty; the template headings still
render. An error reading an existing file is fatal and
propagates from prompt construction rather than being silently omitted.

The builtin `user-info-crud` skill keeps the file extremely concise, with no fixed
limits. Prompt rendering itself neither truncates content nor enforces
limits, and splits the file at the markers into raw `{USER_INFO}` and
`{USER_RULES}` values as described above.

## Variables

| Variable | Source and semantics | Empty or missing behavior |
|----------|----------------------|---------------------------|
| `{WORK_DIR}` | Current working directory from `Builder.WorkDir` | Required runtime value; build fails when empty |
| `{OS_INFO}` | Human-readable operating-system information | Required runtime value; build fails when empty |
| `{APP_HOME}` | BlazeAI application home path | App-home resolution errors fail; an empty builtin substitution may render `NULL` |
| `{OS}` | Detected operating-system identifier | Direct builtin value |
| `{TRANSPORT_PROMPT}` | Required main-runtime transport prompt | Missing transport name or source fails the build; omitted for child prompts |
| `{TRANSPORT_NAME}` | Configured transport name | Direct value |
| `{HOST_HELPERS_AVAILABLE}` | Optional comma-separated helper names (raw); template line is `installed helpers, prefer them: {HOST_HELPERS_AVAILABLE}` | Empty value renders the label with empty content |
| `{SKILLS_AVAILABLE}` | Optional discovered skill names: diagnostics block when present, then bare `- name` lines (raw) | Empty value renders the template `[SKILLS — …]` heading with empty content |
| `{WORKERS_AVAILABLE}` | Worker names, one `- name` line each (raw, main only) | Always contains `Generalist` |
| `{PROFILE_RULES}` | Worker definition body with its variables expanded (worker mode) | Empty for `Generalist` |
| `{WORKER_SKILLS}` | Injected skill names and bodies (worker mode) | Empty when no skills are injected |
| `{REQUEST}` | Worker task text (raw trimmed value) in worker mode | Direct value |
| `{USER_INFO}` | Optional main-only `{APP_HOME}/user/user-info.md` `[USER INFO]` section content (raw trimmed value) under the template `[USER INFORMATION]` heading | Missing or trimmed-empty resolves empty; template heading still renders; existing-file read errors fail the build |
| `{USER_RULES}` | Optional main-only `{APP_HOME}/user/user-info.md` `[USER RULES]` section content (raw trimmed value) under the template `[USER RULES]` heading | Missing or trimmed-empty resolves empty; template heading still renders; existing-file read errors fail the build |
| `{AGENTS_CONTENT}` | Optional project directives (`AGENTS.md`, else `CLAUDE.md`) after variable expansion (raw) | Missing or empty resolves empty; template `[PROJECT DIRECTIVES]` heading still renders |
| `{SKILL_DIR}` | Per-skill directory expansion before `load_skill` returns a body | Real disk directory for global/project skills; empty for builtin skills |
| `{PROJECT_STORAGE_DIR}` | Blaze storage dir for the current work dir (`{APP_HOME}/projects/<sanitized work dir>`, from `Builder.WorkDir`) | Computed only when the placeholder appears; app-home errors fail the build |
| `{SESSION_DIR}` | Current session folder from `Builder.Session.Folder`, snapshotted once per build at `Build`/`BuildRuntimePart` entry (folder renames during a build not reflected) | `NULL` when no session is bound or its folder is empty |

Required embedded sources are `sysprompt.md` and the selected
main-runtime transport prompt. Missing
required sources or required runtime values fail prompt construction. Optional
source files, optional dynamic data, and optional extra template values resolve
to empty content; template headings/labels still render. The builder does not
generate `NULL` sentinels for optional semantic sections; this does not claim
that the literal token `NULL` can never occur elsewhere.

## Placeholder Rules

Escaped `\{`, `\}`, `\[`, and `\]` render as literal `{`, `}`, `[`, and `]`.
Unknown placeholders remain unchanged. An unescaped known placeholder is
replaced by its resolved value; an optional known value that is empty remains
empty rather than becoming an optional-section sentinel.

## Files

- `sysprompt.md`: universal main prompt layout.
- `worker.md`: worker child prompt layout.
- `transport.console.md`, `transport.telegram.md`, `transport.daemon.md`: transport-specific prompt fragments.
- `compaction.main.md`: main-session summarization prompt.
- `compaction.worker.md`: worker-session summarization prompt.
- `compaction.oversized.md`: warning appended to either summarization prompt
  when the stored summary is over twice the size limit.
- `tools/<tool>.md`: tool and parameter descriptions sent to the model; the
  `## <path> (<type>, required|optional)` headings are checked against the Go
  schema (`internal/tools/tool_docs.go`). A section without text sends the
  parameter without a description.

The compaction prompts are not part of the prompt builder: `internal/compaction`
reads them at each compaction and replaces only `{WORD_LIMIT}` (main and worker
prompts), `{PREV_WORDS}` and `{HALF_WORDS}` (oversized warning). Their
`##` headings must match the headings the compaction code validates.
