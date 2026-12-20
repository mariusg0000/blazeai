# Runtime core

WHAT: One fixed main agent runs the turn loop: prompt rebuild, provider streaming, usage, compaction check, tool dispatch, sudo approval, model switching, and transport callbacks.
HOW: Every LLM call rebuilds the full prompt; tool results are appended as-is and earlier messages are never rewritten, which keeps the provider prompt cache valid. Worker delegation: [worker](worker.md).

## Scope
Main agent construction, turn loop, sudo approval, model switching, transport handler contract. Worker children: [worker](worker.md).

## Requirements

### [X] Agent construction and identity
There is one main agent; no agent definitions or per-agent state exist. `NewAgent` resolves the model from `default_model` (a persisted session model overrides it), builds one provider client (it also serves compaction), the prompt builder, the compaction manager, and the tool registry (shell, load_skill, replace_block, read_file, write_file, worker, compact). One stable identity derived from the session folder (`session.CacheKeyForSession`) is given to the client via `SetPromptCacheKey` and `SetResponsesIdentity`, plus the raw-capture folder; model-switch clients re-derive it. It is what opencode-go requires as `x-opencode-session`.
Sources: `internal/runtime/runtime.go`

### [X] RunTurn loop
Per iteration: `sanitizeSession` (a removal count is reported via `OnSystem`) → `Builder.Build` → `prompt.json` dump when `debugPrompt` (0600; failure fails the turn) → `StreamWithPhase` → `RecordUsage` + `OnUsage(prompt, cached, uncached)` → assistant message built (persisted after the compaction check; the abort path persists it immediately when it has content, reasoning, or tool calls) → compaction check on reported usage (over the limit and not size-gated: compact the exact sent payload before persisting the assistant message, see [compaction](../sessions/compaction.md); provider or validation errors persist the assistant message and fail the turn without executing tools) → no tool calls: return → tool dispatch → loop.
- Abort (`provider.ErrAborted`): persist the partial assistant message, append `aborted before execution by user` results for unexecuted calls, append the abort-marker user message, return `ErrTurnAborted`.
- Dispatch: shell with sudo → `RequestSudoApproval` (declined: `error: the user rejected this sudo command; try an alternative approach`); unknown tool → `error: unknown tool: <name>`; `OnToolCall` → `Execute` → `OnToolResult` → persist; `worker_done` in a worker child with `Completion` set returns; cancellation follows abort handling.
- Tool errors, timeouts, and non-zero shell results return to the model as ordinary results; no recovery skill is injected.
Sources: `internal/runtime/runtime.go`

### [X] Sudo pipeline
`containsSudo` matches `sudo` or `<path>/sudo` as a standalone word anywhere (delimited by start/end, whitespace, `;`, `&`, `|`, `(`, `)`, `{`, `}`, backtick, `$(`, or quotes), covering wrapped forms (`timeout 10 sudo`, `env X=1 sudo`, `bash -c 'sudo …'`); a plain argument mention also asks for approval. Undetected forms fail fast (no controlling terminal, no password). An approval with an empty password counts as declined on every transport. An approved password rides only the call's context (`tools.WithSudoPassword`) and is never persisted in session or prompt.
Sources: `internal/runtime/runtime.go`

### [X] Shared sudo password validation
`tools.ValidateSudoPassword(ctx, password)` runs `sudo -k -S -p '' true` with the password on stdin in a new session without controlling terminal (same setup as the shell tool, never prompts on a tty, ignores cached credentials); exit 0 means valid, otherwise an error starting `sudo password validation failed` without the password. The per-call approval path and the `Handler.RequestSudoApproval` contract are unchanged; per-session "always" state lives in each transport ([console](../console/console.md#x-sudo-and-secret-prompts), [Telegram](../telegram/telegram.md#x-sudo-approval)).
Sources: `internal/tools/sudo_validate.go` (`ValidateSudoPassword`)

### [X] Secret input
A `shell` command referencing `BLAZEAI_SECRET` as a standalone word (`containsSecret`) calls `Handler.RequestSecret(ctx, command)` after the sudo step. Console shows the command in a secret block and reads the value masked ([console](../console/console.md#x-sudo-and-secret-prompts)); Telegram, worker children, and daemons (run log `secret: denied: <command>`) return empty. Empty value: the command does not run; result `error: the user declined the secret input; ask the user how to proceed`. Errors follow sudo handling (cancellation aborts the turn). The value travels in the call context (`tools.WithSecret`) and reaches only that process as env `BLAZEAI_SECRET`; it is never put in the command text, session, or prompt. `redactSecret` replaces it with `[secret]` in the result before bounding, display, and persistence. Documented only in the `skill-crud` builtin.
Rationale: passwords and API keys needed by skills and scripts reach their files without passing through the LLM provider or session history. Not a barrier against the agent itself, which can read the files it wrote.
Sources: `internal/runtime/runtime.go` (`containsSecret`, `redactSecret`), `internal/tools/shell.go` (`WithSecret`), `internal/console/console.go` (`RequestSecret`), `internal/telegram/handler.go`, `internal/daemons/runlog.go`, `internal/runtime/agent_orchestration.go`, `skills/skill-crud.md`

### [X] Model switching
`SetModel` applies via `applyModel` only (validate format, `provider.NewClient` with one `ReloadModelAdapters` retry on a missing catalog entry; failure leaves state unchanged). `SetModelLocal` is the Telegram path. `NextFavoriteModel` cycles `favorite_models` through `SetModel` (Ctrl+\). `SetWorkDir` validates the directory; `ResetConversation` clears summaries, `prompt.json`, and messages. Switches are in-memory ([reasoning levels](../providers/reasoning-levels.md)).
Sources: `internal/runtime/runtime.go`

### [X] Handler contract
`Handler`: `OnContent`, `OnToolCall`, `OnToolResult`, `OnUsage`, `OnSystem`, `OnMaintenanceCall`, `OnMaintenanceResult`, `RequestSudoApproval` (approved, password), `RequestSecret` (value). Optional extensions by type assertion: `StreamPhaseHandler.OnStreamPhase` (connecting, waiting_first_event, hidden_reasoning, streaming) and `AgentActivityHandler.OnAgentActivity`. Sequence: content chunks during the stream; per tool call `OnToolCall` → execute → `OnToolResult`; `OnUsage` once per LLM response; `OnMaintenance*` for internal operations such as OAuth refresh.
Sources: `internal/runtime/runtime.go`
