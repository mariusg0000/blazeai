# Prompts

WHAT: The system prompt is rebuilt for every LLM call from immutable embedded templates plus disk-backed project and user sources; nothing is cached.
HOW: Builder-injected values are raw content; the templates own every heading and delimiter. Optimized for the lowest token cost.

## Scope
Prompt templates, assembly order, variables, host helpers, behavioral prompt rules, debug artifact. Skills: [skills](skills.md); tool descriptions: [tools](../tools/tools.md).

## Requirements

### [X] Templates and assembly
- Embedded and immutable: `sysprompt.md` (universal), `transport.console.md`, `transport.telegram.md`, `transport.daemon.md` (unattended runs), `worker.md` (worker children), `tools/<tool>.md` ([tools](../tools/tools.md)), `compaction.*.md` ([compaction](../sessions/compaction.md)), `prompts/readme.md` (semantic contract).
- Order: universal sysprompt (required) → transport prompt (required, main runtime only) → host helpers → skills section (`DiscoverAll` + compat diagnostics) → project directives from the work dir: exact-name `AGENTS.md`, else `CLAUDE.md` only when `AGENTS.md` does not exist, else none; existence decides, a blank file still wins (optional, main only, variables injected) → `user/user-info.md` (main only, optional; split at `[USER INFO]`/`[USER RULES]` into the template's `[USER INFORMATION]`/`[USER RULES]`). `Build(sess)` = the runtime part as one `system` message plus session messages. Missing required templates fail the build; missing or empty optional sources omit their whole section; read errors on existing files are fatal.
- Builder values carry no generated labels or BEGIN/END markers. Templates own headings: `[TRANSPORT POLICY]`, helper lines, `[SKILLS — use load_skill when …]` (main only), `[USER INFORMATION]`, `[USER RULES]`, `[PROJECT DIRECTIVES]`, `[REQUEST]` (worker). Empty values leave the heading with no content. Data-versus-directive semantics come from the headings and one prompt-injection line in `[CORE POLICY]`.
Rationale: generated classification labels cost ~25–30 tokens per block on every call, while the semantics are already carried by headings; raw values make templates the single readable source of prompt structure.
Sources: `internal/prompt/prompt.go`, `prompts/sysprompt.md`, `prompts/transport.console.md`, `prompts/transport.telegram.md`, `prompts/transport.daemon.md`, `prompts/worker.md`, `prompts/readme.md`

### [X] Variables
Pattern `{NAME}`; escapes `\{ \} \[ \]`; unknown placeholders stay unchanged; single-pass substitution (injected content is never rescanned). Built-ins: APP_HOME, GLOBAL_SKILLS_DIR, PROJECT_SKILLS_DIR, WORK_DIR, OS_INFO, OS, SKILL_DIR, TRANSPORT_PROMPT. Template values: HOST_HELPERS_AVAILABLE/OPTIONAL, SKILLS_AVAILABLE, TRANSPORT_NAME, AGENTS_CONTENT, USER_INFO, USER_RULES, REQUEST (worker prompt only).
Sources: `internal/prompt/prompt.go`

### [X] Host helpers
Bare name lists only: `installed: <names>` and `not installed: <names>` (plus install-guidance lines when core helpers are missing, unless dismissed via `helperSetup`); no descriptions or advisory block. Config-driven project file injection (`inject_files`) does not exist; `AGENTS.md`/`CLAUDE.md` (`[PROJECT DIRECTIVES]`) covers project directives.
Rationale: helper descriptions cost ~65 words per call for facts every model knows; name lists keep the actionable signal at near-zero cost.
Sources: `internal/helpers/helpers.go`, `internal/prompt/prompt.go`

### [X] Behavioral prompt rules
- Writing style: the main prompt asks for concise plain text in the user's language for user-facing text (replies, text between tool calls, `purpose`, requested files) and telegraphic English for LLM-only text (worker tasks, skills, user info); the worker prompt asks for telegraphic English throughout.
- Workers section (main): only short actions (a command, a small extract) are done directly; reading or analysing code or several files goes to workers. Multi-step work first gathers what the plan needs (scope, sources, constraints, open questions settled with the user) with short actions or an inventory worker, since the summary sees only messages; when nothing is left to decide, main states the intended split in one line and compacts before the first work step so the summary holds the plan. One worker per response; one worker = one Plan step with a concrete synthesis, never the user's request or a whole analysis. Main states plan progress explicitly (`<n> done: <result>`, `1.3 split into …`, `drop 1.4`, `add 1.6 …`) for the compaction to apply, and compacts after restructuring the plan. Worker reports are saved to the session `memory/` and cited as `M<n>`; a report is read only when its details are needed.
- Worker prompt: `worker_done` with status and a one-line outcome for `done`; the final report is the `worker_done` answer (the runtime saves it; report files are forbidden); `[OPEN QUESTIONS]` tells the child to ask through `followup` instead of guessing and to finish with `followup`, never `done`, when work is unfinished.
- Output limits: both prompts state the spill and refusal limits and tell the model to check sizes against the context marker first ([context limits](../sessions/context-limits.md)).
Sources: `prompts/sysprompt.md`, `prompts/worker.md`

### [X] Debug artifact
`config.debugPrompt` writes `prompt.json` into the session folder before each LLM call (post-build, pre-directive-injection, pre-lowering); deleted by `ResetConversation`.
Sources: `internal/runtime/runtime.go`

## Open Questions
- Both prompts carry a MANDATORY conclusion rule (after tool results, before the next tool call, one short sentence stating only what the results showed); its evaluation is undecided: [compaction](../sessions/compaction.md#open-questions).
