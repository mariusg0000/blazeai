# Compaction

WHAT: Replace over-limit history with a rolling summary (`summary.md`) so long sessions continue within small contexts.
HOW: The exact payload sent for the last response, plus a final summarization prompt, goes to the main provider client with the triggering request's tool definitions; the pending response is held out and re-appended verbatim after the summary. Context accounting and output bounds: [context limits](context-limits.md); worker notes: [notes](notes.md).

## Scope
Compaction trigger, summarization flow, output contract, summary size, storage, errors, and resume.

## Requirements

### [X] Threshold and trigger
- The threshold belongs to the agent's compaction manager and is supplied by the transport: console `compaction.maxContextTokens` in `config.json`, Telegram `bridge.json` `max_context_tokens`, daemon frontmatter `max_context_tokens` (all required and positive); worker children inherit the parent's current value; `/ctx` changes it live.
- Trigger, before a call: an estimate exists and reaches the threshold, or the model called the `compact` tool (main agent and each worker child for its own session; no arguments, label `Compacting context`; it only sets a request). Triggers rest on normalized provider usage plus the estimate, not on native-block tokenization.
Sources: `internal/compaction/compaction.go`, `internal/runtime/runtime.go`, `internal/tools/compact_tool.go`

### [X] Summarization flow and tool-call guard
- The baseline payload plus a final user summarization prompt goes to the main client (same model and reasoning level as interactive calls) with that request's tool definitions unchanged (including an expired worker's `worker_done`-only list), so the request prefix matches and the provider prompt cache is reused. A system block headed `=== SESSION SUMMARY ===` is the previous summary, authoritative for the older span it covers.
- The initial prompt forbids tool calls, but any response can carry them: `Compact` mirrors the response back, answers each call with a forbidden-tool result plus a return-only-text instruction, and repeats. A tool-call-free response that fails heading validation is corrected the same way (mirrored back, then a user message listing the required headings). Tool-call and heading corrections share a limit of two per compaction; when exhausted the error is returned and session and `summary.md` stay unchanged.
Rationale: exact-payload requests reuse the cache only when the whole prefix matches, and Anthropic and OpenAI both include tool definitions in the cached prefix; holding the pending response out keeps signed thinking blocks and Responses reasoning items attached to the tool calls that need them. In-band correction keeps the prefix identical, so the repeat reuses the cache, and a failing structure does not discard a threshold-sized summarization.
Sources: `internal/compaction/compaction.go`

### [X] Output contract
- Two prompt sets, selected by the manager's `Worker` flag (set by worker children before any resume rebuild). Initial prompts and the oversized warning are embedded files read at each `Compact` (placeholders `{WORD_LIMIT}`, `{PREV_WORDS}`, `{HALF_WORDS}`; a read error fails the compaction). Headings, correction messages, and orientation lines stay in Go because validation depends on them.
- Required headings, in order, as whole trimmed lines. Main: `## Goal`, `## Constraints`, `## Plan`, `## Findings`, `## Current`, `## Next step`. Worker: `## Plan`, `## Unsaved findings`, `## State`, `## Next step`.
- The prompt states only a word limit (`Limit: ~<limit/9> words.`). Section semantics, the plan checklist format, citations (`M<n>` memory files, `N<k>` notes), and cut order are defined by the prompt files.
Rationale: BlazeAI targets small contexts, so the summary is the only memory of earlier work. Plan tracking lives in the summary because a separate task file was rarely kept and duplicated it.
Sources: `prompts/compaction.main.md`, `prompts/compaction.worker.md`, `prompts/compaction.oversized.md`, `internal/compaction/compaction.go`

### [X] Summary size and oversize handling
Limit: `max(threshold/5, 8000)` bytes (`Compaction.SummaryMaxBytes`, floor `MinSummaryMaxBytes`; 20000 at 100000, 8000 at 40000 and below). One summarization attempt per compaction, no compression retry. Every heading-valid summary is stored whatever its size; above the limit it is reported (`ok summary replaced, oversized: … bytes (limit … bytes)`). When the previous `summary.md` exceeds 2× the current limit, the initial prompt ends with `compaction.oversized.md` filled with the previous word count and half of it: at most half, dropping information from least to most important. The state derives from `summary.md` only, so it survives resume and clears once a summary is within 2×.
Rationale: a compression retry would rewrite the summary without the session messages and could only cut text it can no longer judge; storing the summary and letting the next compaction (which sees the full context) halve it bounds growth without failing the turn.
Sources: `internal/config/config.go`, `internal/compaction/compaction.go`

### [X] Storage, errors, and resume
- Success writes `summary.md` (summary text only, 0644, atomic) and replaces session messages with one synthetic block: marker, summary, end marker, then the set's orientation line (main: the Plan is the task list, do Next step unless `None`, re-read files before editing; worker: save Unsaved findings with `append_note` first, then do Next step, read notes by line range only when needed, re-read files before editing). The block then ends with a runtime-generated `Memory files list from <folder>/memory: <file>, ...` (every regular file directly in `memory/`, directory order; none → no line) and, when `notes.md` exists, the notes index ([notes](notes.md)). Neither is in `summary.md` or model output; a listing error fails the compaction with session and `summary.md` unchanged. The pending message is then appended verbatim and its tools execute. No chunk files, transcript, cut point, or hard cap exist.
- Provider and validation errors append the pending message first, then fail the turn without executing tools; abort-class errors append aborted results and the abort marker and return `ErrTurnAborted`. There is no size failure.
- Resume: `RebuildForResume` strips existing synthetic messages (prefix `=== SESSION SUMMARY ===`) and re-prepends the block rebuilt from `summary.md` with a fresh memory list; no file → no block; a listing error fails the resume. `ClearSummaries` removes `summary.md` on Telegram `/new`.
Sources: `internal/compaction/compaction.go`, `internal/session/session.go`

### [X] Loaded skills line
Compaction deletes `load_skill` results, so skill text silently leaves context. The main synthetic block carries a runtime line right after the orientation line, before the memory and notes lines: `Skills loaded before compaction (text no longer in context): <name>, <name>. Reload with load_skill only if needed for open Plan items or Next step.` Names: first those on this line in the payload's previous synthetic block (read only after the end marker), then each `load_skill` tool message starting with `Skill loaded: ` (name = rest of its first line); failed loads are ignored; deduplicated, first-seen order. None → no line. Not in `summary.md` or model output. `RebuildForResume` reads the line from the existing synthetic message before stripping it and keeps it in the rebuilt block; `LoadSummaryForResume` alone omits it. Worker managers never produce it (workers have no `load_skill`). The main prompt forbids restating skill content in the summary (only session facts the skills produced); the worker prompt has no such rule.
Rationale: an exact runtime list beats a summarizer-written section (no omissions or invented names, no extra heading); "reload those needed" instead of "reload all" avoids paying for skills of finished tasks.
Sources: `internal/compaction/compaction.go` (`loadedSkillsLine`, `syntheticSkillsLine`, `RebuildForResume`), `prompts/compaction.main.md`

### [ ] Second opinion survives compaction
Description: `prompts/compaction.main.md` instructs the summarizer to keep an advisor second opinion as a binding constraint in Constraints, prevailing over conflicting earlier assistant answers; later user messages still override it ([second opinion](../runtime/second-opinion.md)).
Acceptance: a summary produced after a final opinion keeps the opinion binding in Constraints; an opinion superseded by a later user message is not kept as binding.
