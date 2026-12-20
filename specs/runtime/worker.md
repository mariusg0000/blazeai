# Worker delegation

WHAT: Delegation is one tool, `worker`, which launches a generalist one-shot child; the child's final report is saved as a numbered memory file and only status, outcome, and path return to the main agent.
HOW: The child runs through the same agent construction as main (own compaction) from the embedded, non-editable `prompts/worker.md`; its model and reasoning level come from config `worker_model`/`worker_reasoning` when set, otherwise the parent agent's current model and level at launch, including after main model switches. Specialization is skill-based (see [skill-based specialized sub-agents](#x-skill-based-specialized-sub-agents)); multi-agent definitions do not exist.

## Scope
The `worker` tool, child sessions and resume, turn budget, completion protocol, memory files.

## Requirements

### [X] One agent, one worker tool
- The main agent always has `worker`. Children get the base tools minus `worker` and `load_skill`, plus `worker_done` (and `append_note`). The prompt is built from `prompts/worker.md` alone: no skill name list, transport prompt, `AGENTS.md`/`CLAUDE.md`, or user-info is injected.
- `worker` parameters: `purpose`, `task`, optional `session_id`, optional `skills` ([worker skills](#x-worker-skills)), optional `timeout` (minutes, default 20, allowed 5–120; outside it `error: timeout must be between 5 and 120 minutes; the worker was not started`). An empty task is `error: task is required`; nothing launches. The task text is self-contained; no `context` and no parallel `tasks[]` exist.
- Model: config `worker_model`/`worker_reasoning` when set, otherwise the parent's current model and reasoning level at launch, including after main model switches (a configured reasoning level is normalized against the final model at spawn); an unresolvable model fails the launch explicitly.
- One worker per response: tool calls of a response run sequentially and only the first `worker` call executes; later ones get `error: one worker per response; launch it after this worker's result`. The count resets each response.
Rationale: the multi-definition agent system was unused complexity; specialization survives in skills, task text, and the generalist child prompt, while resumable child sessions stay.
Sources: `internal/runtime/agent_orchestration.go`, `internal/tools/worker_tools.go`, `prompts/worker.md`

### [X] Worker skills
`worker` takes optional `skills` (array of strings): skill names from the main `[SKILLS]` list the child needs. Names resolve like `load_skill` (`skills.Resolve` over `skills.DiscoverAll`) before any session folder is created or changed and, for `background: true`, before the job is registered; an unknown name returns `error: unknown skill "<name>"; use a name from [SKILLS]` (undecorated, no session, no job; a resumed session's stored set unchanged). Resolved ids persist in `<sub-session>/skills`, one per line (absent file = none), written atomically only when the set changes. Resume: absent or already stored names leave the set unchanged; new ones append in first-seen order, deduplicated by resolved id. On every child LLM call the stored skills are rediscovered and rendered in a `[SKILLS]` section of `prompts/worker.md` (after `[PROFILE RULES]`, before `[REQUEST]`): per skill its display name (as in the main list) then its expanded body (`RenderSkillBody`, incl. `{SKILL_DIR}`), blank-line separated; without skills the section and heading are absent. A stored id no longer discoverable fails the call with `skill "<id>" of this worker no longer exists`. Children still get no `load_skill` tool and no skill name list.
Rationale: the system prompt is rebuilt per call and never compacted, so skills survive compaction and resume without compaction changes and stay in the prompt cache prefix; the delegator already knows which skills apply, so the child needs no skill list or loading tool.
Sources: `internal/tools/worker_tools.go` (`WorkerArgs`), `internal/runtime/agent_orchestration.go` (`resolveWorkerSkills`, `readWorkerSkills`, `persistWorkerSkills`, `runChildCore`), `internal/runtime/jobs.go` (`startBackgroundCall`), `internal/prompt/prompt.go` (`buildWorkerSkillsSection`), `prompts/worker.md`, `prompts/tools/worker.md`

### [X] Skill-based specialized sub-agents
Specialization is composition, not configuration: the delegating agent passes named skills ([worker skills](#x-worker-skills)) and the generic child runs specialized by their bodies in its prompt. No agent types, definition files, registry, or per-agent config exist; the same child construction, tools, model resolution, and turn budget apply to every worker. A skill's text may declare related skills and the rule for passing them per domain, so a specialized sub-agent is a named set of skills plus that delegation rule, applied per launch and persisted on resume like any worker skills set. This mirrors MCP integration: servers become plain skills ([skills](../prompts/skills.md#x-mcp-skills-mcp-crud-builtin)) instead of runtime protocol code.
Rationale: one generic mechanism keeps the runtime small; composition lives in editable plain-text skills, costs no standing prompt tokens until delegated, and survives compaction and resume through the stored skills set.
Sources: `internal/tools/worker_tools.go` (`WorkerArgs`), `internal/runtime/agent_orchestration.go`, `prompts/worker.md`, `prompts/tools/worker.md`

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
