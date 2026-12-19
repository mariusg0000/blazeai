# Worker delegation

WHAT: Delegation is one tool, `worker`, which launches a generalist one-shot child; the child's final report is saved as a numbered memory file and only status, outcome, and path return to the main agent.
HOW: The child runs through the same agent construction as main (own compaction) from the embedded, non-editable `prompts/worker.md`; its model is `roles.worker` or the main agent's current model. Multi-agent definitions do not exist.

## Scope
The `worker` tool, child sessions and resume, turn budget, completion protocol, memory files.

## Requirements

### [X] One agent, one worker tool
- The main agent always has `worker`. Children get the base tools minus `worker` and `load_skill`, plus `worker_done` (and `append_note`). The prompt is built from `prompts/worker.md` alone: no skills section, transport prompt, `AGENTS.md`/`CLAUDE.md`, or user-info is injected.
- `worker` parameters: `purpose`, `task`, optional `session_id`, optional `timeout` (minutes, default 20, allowed 5–120; outside it `error: timeout must be between 5 and 120 minutes; the worker was not started`). An empty task is `error: task is required`; nothing launches. The task text is self-contained; no `context` and no parallel `tasks[]` exist.
- Model: `roles.worker` when set, else the parent's current model at launch (including after main model switches); an unresolvable model fails the launch explicitly.
- One worker per response: tool calls of a response run sequentially and only the first `worker` call executes; later ones get `error: one worker per response; launch it after this worker's result`. The count resets each response.
Rationale: the multi-definition agent system was unused complexity; specialization survives in skills, task text, and the generalist child prompt, while resumable child sessions stay.
Sources: `internal/runtime/agent_orchestration.go`, `internal/tools/worker_tools.go`, `prompts/worker.md`

### [ ] Worker skills
Description: `worker` takes optional `skills` (string array): skill names from the main `[SKILLS]` list the child needs. Names resolve like `load_skill` (`skills.Resolve`); the resolved ids persist in `<sub-session>/skills`, one per line (absent file = none; written only when the set changes). On every child LLM call the stored skills' expanded bodies (`RenderSkillBody`, incl. `{SKILL_DIR}`) are rendered in a `[SKILLS]` section of the `prompts/worker.md` system prompt; without skills the section and its heading are omitted. Children still get no `load_skill` tool and no skill name list. Resume: `skills` absent or already stored → set unchanged; new names → appended in first-seen order, deduplicated by resolved id. An unknown name returns `unknown skill "<name>"; use a name from [SKILLS]` before any session is created or changed, so main can correct the call. A stored skill no longer discoverable fails the next child call with `skill "<id>" of this worker no longer exists`.
Acceptance: new worker with a skill has its body in the system prompt and the `skills` file; no skills → no `[SKILLS]` heading, no file; unknown name → literal error, no folder created, stored file unchanged on resume; resume merge cases as described; the body is still in the system prompt after compaction; a deleted stored skill fails the next call with the literal error.
Rationale: the system prompt is rebuilt per call and never compacted, so skills survive compaction and resume without compaction changes and stay in the prompt cache prefix; the delegator already knows which skills apply, so the child needs no skill list or loading tool.

### [X] Sub-sessions and resume
Each run executes in `<main-session>/workers/<session_id>`. An absent `session_id` creates a sub-session; a found one resumes it (`RebuildForResume` restores the summary, as for a main resume); present but missing is `worker session not found: <id>`, never a silent create. The task is persisted as `<sub-session>/task.md` (the prompt's `{REQUEST}`): a resume appends `\n\n[UPDATE]\n` plus the new task text, so the parent sends only answers and instructions; a missing or unreadable `task.md`, or a write failure, is an error and the child does not run.
Sources: `internal/runtime/agent_orchestration.go`

### [X] Turn budget
A child run gets `worker_max_turns` LLM iterations (default 60), counted per run (a resume starts a fresh budget; main is unlimited). Tool results persisted in the last 5 iterations carry the suffix `[<remaining> from <max> turns remaining. prepare for final answer.]`, and the last allowed iteration carries `[ATTENTION !!!! no more tool call allowed. use worker_done tool to finish.]` (except on `worker_done`'s own result). After expiry only `worker_done` is offered and any other call is refused with `error: turn budget exhausted; call worker_done to finish`.
Sources: `internal/runtime/runtime.go`

### [X] Completion protocol and memory files
- `worker_done` takes `status` (`done`, `followup`), `answer`, and for `done` a one-line `outcome` with at least one letter or digit; an invalid call returns an error to the child and does not complete it. Unfinished work, blockers, or questions are `followup` (completed work with verification, what remains, open questions; the parent resumes the same session with answers and an instruction to continue or report now). The final report is telegraphic.
- The parent's result starts with `worker session id: <id>`, then `status: followup` plus the answer inline, or for `done` `status`, `outcome`, and `report: <path>`; a `notes: <path>` line is added when the child wrote notes. Without `worker_done`, the last assistant answer returns inline with a warning.
- The runtime writes the report atomically to `<main-session>/memory/NNN-<slug>.md` (NNN = highest existing numeric prefix + 1, three digits; slug = first 10 lowercase `[a-z0-9]` words of `outcome` joined by `-`); content is `status`, `outcome`, blank line, answer. Directory or write failures are resumable worker errors. Every session has a folder, so reports are never inline for `done`.
- After compaction, the synthetic summary message ends with a runtime-generated memory files list ([compaction](../sessions/compaction.md)).
Rationale: contexts are small (24–40k); an inline report costs hundreds to thousands of tokens, while status plus outcome lets the main agent decide without reading. Details stay on disk, so compaction loses nothing, and the runtime writes the file to guarantee path and name. The number prefix makes names unique and recency visible and allows short `M<n>` references.
Sources: `internal/runtime/agent_orchestration.go`, `internal/tools/worker_tools.go`
