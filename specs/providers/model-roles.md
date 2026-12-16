# Model roles

WHAT: Which configured model each internal LLM call uses.
HOW: `roles.default` serves the main agent and compaction; the optional `roles.worker` serves worker children (absent inherits the main agent's current model). Compaction runs on the agent's main provider client with the same model and reasoning level; no separate summarization or advisor model exists.

## Scope
Role configuration and the client each LLM call uses. Reasoning levels: [reasoning levels](reasoning-levels.md).

## Requirements

### [X] Single default role; compaction uses the main client
`Roles` has `Default` (required) and `Worker` (optional). The runtime builds one main provider client; compaction always uses it, including after model switches. No other role exists; config rejects unknown fields.
Rationale: one model and one reasoning level for the agent and its compaction is simpler than a separate summarization model.
Sources: `internal/config/config.go`, `internal/runtime/runtime.go`, `internal/compaction/compaction.go`
