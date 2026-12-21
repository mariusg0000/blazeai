# Prompts

WHAT: The system prompt is rebuilt for every LLM call from immutable embedded templates plus disk-backed project and user sources; nothing is cached.
HOW: Builder-injected values are raw content; the templates own every heading and delimiter. Optimized for the lowest token cost.

## Scope
Prompt templates, assembly order, variables, host helpers, behavioral prompt rules, debug artifact. Skills: [skills](skills.md); tool descriptions: [tools](../tools/tools.md).

## Requirements

### [X] Templates and assembly
- Embedded and immutable: `sysprompt.md` (universal), `transport.console.md`, `transport.telegram.md`, `transport.daemon.md` (unattended runs), `worker.md` (worker children), `tools/<tool>.md` ([tools](../tools/tools.md)), `compaction.*.md` ([compaction](../sessions/compaction.md)), `prompts/readme.md` (semantic contract).
- Order: universal sysprompt (required) → transport prompt (required, main runtime only) → host helpers → skills section (`DiscoverAll` + compat diagnostics) → project directives from the work dir: exact-name `AGENTS.md`, else `CLAUDE.md` only when `AGENTS.md` does not exist, else none; existence decides, a blank file still wins (optional, main only, variables injected) → `user/user-info.md` (main only, optional; split at `[USER INFO]`/`[USER RULES]` into the template's `[USER INFORMATION]`/`[USER RULES]`). `Build(sess)` = the runtime part as one `system` message plus session messages. Missing required templates fail the build; missing or empty optional sources omit their whole section; read errors on existing files are fatal.
- Builder values carry no generated labels or BEGIN/END markers. Templates own headings: `[TRANSPORT POLICY]`, helper lines, `[SKILLS — use load_skill when …]` (main only), `[WORKERS — …]` (main only; heading present and the list always contains `Generalist`, even with no on-disk definitions), `[USER INFORMATION]`, `[USER RULES]`, `[PROJECT DIRECTIVES]`, `[REQUEST]` (worker). Empty values leave the heading with no content. Data-versus-directive semantics come from the headings and one prompt-injection line in `[CORE POLICY]`.
Rationale: generated classification labels cost ~25–30 tokens per block on every call, while the semantics are already carried by headings; raw values make templates the single readable source of prompt structure.
Sources: `internal/prompt/prompt.go`, `prompts/sysprompt.md`, `prompts/transport.console.md`, `prompts/transport.telegram.md`, `prompts/transport.daemon.md`, `prompts/worker.md`, `prompts/readme.md`

### [X] Variables
Pattern `{NAME}`; escapes `\{ \} \[ \]`; unknown placeholders stay unchanged; single-pass substitution (injected content is never rescanned). Built-ins: APP_HOME, GLOBAL_SKILLS_DIR, PROJECT_SKILLS_DIR, PROJECT_STORAGE_DIR, WORK_DIR, SESSION_DIR, OS_INFO, OS, SKILL_DIR, TRANSPORT_PROMPT, SKILL_CATALOG_URL. `SKILL_CATALOG_URL` = config `skill_catalog_url` (omitted = default depot catalog URL); empty Builder value renders `NULL`. Template values: HOST_HELPERS_AVAILABLE, SKILLS_AVAILABLE, WORKERS_AVAILABLE, TRANSPORT_NAME, AGENTS_CONTENT, USER_INFO, USER_RULES, REQUEST (worker prompt only).
Sources: `internal/prompt/prompt.go`

### [X] Host helpers
Bare list of installed helpers only: `installed: <names>`; no missing helper names, no install guidance; no descriptions or advisory block. Config-driven project file injection (`inject_files`) does not exist; `AGENTS.md`/`CLAUDE.md` (`[PROJECT DIRECTIVES]`) covers project directives.
Rationale: helper descriptions cost ~65 words per call for facts every model knows; name lists keep the actionable signal at near-zero cost.
Sources: `internal/helpers/helpers.go`, `internal/prompt/prompt.go`

### [X] Workers list in main prompt
Template value `WORKERS_AVAILABLE` feeds a `{WORKERS_AVAILABLE}` placeholder in `prompts/sysprompt.md` under its own `[WORKERS — …]` heading after the skills block (same style as `[SKILLS — …]`: the template owns the heading), main (non-worker) mode only. The builder fills it from `workerdef.List` over `{APP_HOME}/workers/` with one `- <name>` line per valid definition plus the builtin `Generalist`, sorted (`List` always includes `Generalist`; a `Generalist.md` file is skipped as reserved); a missing directory yields only `- Generalist`, so the heading never renders empty, and worker prompts never carry the section. Separately, in the worker branch the rules text (`Builder.Rules`, a worker definition body) is rendered through variable injection with `HOST_HELPERS_AVAILABLE` as an extra value before it is substituted for `{PROFILE_RULES}`, so variables inside a definition body expand once; unknown placeholders stay unchanged, and the surrounding template substitution still never rescans injected content.
Sources: `internal/prompt/prompt.go` (`buildWorkersSection`, `BuildRuntimePart`), `prompts/sysprompt.md`

### [X] Behavioral prompt rules
- Writing style: the main prompt asks for concise plain text in the user's language for user replies and telegraphic English for worker tasks and contracts; the worker prompt asks for telegraphic English throughout.
- Conclusion rule: after tool results, before the next tool call, the main prompt requires one short sentence with the results' conclusions and the next step; the worker prompt requires one sentence stating only what the results showed. The sentence stays in the messages, which the compaction reads even when reasoning is partial or missing.
- Workers section (main): `name` is required on every `worker` call and never omitted — a named definition that fits the task, else `Generalist` (sysprompt bullet: "Worker `name` required, never omit: a named definition fits the task => pass its name; no fit => pass `Generalist`."). Delegation only when it keeps main's context small (multi-step plans, large or noisy output, big sources); other work is done directly. Multi-step work first gathers scope, sources, and constraints (direct reads, commands, or an inventory worker) and settles questions with the user; main then presents the plan (numbered tasks, atomic steps, parallel-safe steps marked), starts only on user approval unless the user said to work alone, and compacts before the first step. That compaction writes each open step's contract under the step (per the Task rule: what to do, limits, what to return; exact paths, decisions, literals; inputs from earlier steps named); later compactions copy open contracts verbatim and drop finished ones, keeping their results. One worker = one step; its task = the step contract plus the earlier results it needs, never the user's request or a whole task. Foreground: one worker per response; independent steps run in parallel as [background jobs](../runtime/background-jobs.md). Main states plan progress (`<n> done: <result>`, `1.3 split into …`, `drop 1.4`, `add 1.6 …`) for the compaction to apply and compacts after restructuring. A deviation from the approved plan (scope, approach, result) stops for the user; when the user said to work alone, main decides (KISS) and reports its decisions at the end. Worker reports are saved to the session `memory/` and cited as `M<n>`; a report is read only when its details are needed.
- Worker prompt: `worker_done` with status and a one-line outcome for `done`; the final report is the `worker_done` answer (the runtime saves it; report files are forbidden); `[OPEN QUESTIONS]` tells the child to ask through `followup` instead of guessing and to finish with `followup`, never `done`, when work is unfinished.
- Output limits: both prompts state the spill and refusal limits and tell the model to check sizes against the context marker first ([context limits](../sessions/context-limits.md)).
Rationale: contracts are written at the first compaction of a plan because only then is the whole session (discussion, direct reads) in context; afterwards only the summary remains.
Sources: `prompts/sysprompt.md`, `prompts/worker.md`, `prompts/compaction.main.md`, `prompts/tools/compact.md`

### [X] Debug artifact
`config.debugPrompt` writes `prompt.json` into the session folder before each LLM call (post-build, pre-directive-injection, pre-lowering); deleted by `ResetConversation`.
Sources: `internal/runtime/runtime.go`
