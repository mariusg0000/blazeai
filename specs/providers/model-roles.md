# Default model

WHAT: Which configured model each internal LLM call uses.
HOW: Single required `default_model` serves the main agent and compaction (same client and model); worker children use the parent agent's current model at launch; `blazeai exec` defaults to `default_model` (profile `model` overrides). No worker model setting exists.

## Scope
Default model configuration and the client each LLM call uses. Reasoning levels: [reasoning levels](reasoning-levels.md).

## Requirements

### [X] Single default model; compaction uses the main client
`default_model` is required. The runtime builds one main provider client; compaction always uses it with the same model and reasoning level, including after model switches. Worker children inherit the parent agent's current model at launch, including after main model switches; no separate worker model exists. `blazeai exec` defaults to `default_model`; a profile `model` overrides it. Config rejects unknown fields.
Rationale: one model and one reasoning level for the agent and its compaction is simpler than a separate summarization model; workers and exec follow the same configured model unless a profile overrides it.
Sources: `internal/config/config.go`, `internal/runtime/runtime.go`, `internal/compaction/compaction.go`, `internal/runtime/agent_orchestration.go`, `internal/headless/profile.go`
