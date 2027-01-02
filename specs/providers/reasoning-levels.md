# Reasoning levels

WHAT: Select only reasoning levels explicitly declared by the chosen model adapter.
HOW: Adapters declare levels in cycling order. The console saves manual and favorite selections separately. The active level is lowered per provider protocol only when set.

## Scope
Interactive reasoning selection in the console. Telegram has no manual reasoning control. Reasoning output display is out of scope.

## Requirements

### [X] Catalog and adapters declare per-model levels
`reasoning_levels` is an optional per-model list in the catalog and in user adapters; absent or empty means no selectable levels. One validator (`validateReasoningLevelDeclaration`) covers every source (catalog composition, user adapters, cache reload): levels require `reasoning: true`; at most 8 entries; each non-empty, at most 32 characters, lowercase `[a-z0-9_-]`, unique. Violations are explicit errors; no clamping or silent drop. Models without a declaration surface `model <id> does not support reasoning levels` on Ctrl+]. Curation is manual in the catalog repository ([catalog](../catalog/catalog.md)); declarations come from provider documentation or an explicit user statement, not from models.dev `reasoning_options`.
Sources: `internal/config/model_catalog.go`, `internal/config/config.go`

### [X] Persist model and effort pairs
The console starts with `default_model` and optional `default_reasoning_level`. The ordered `favorite_models` list is unchanged; `favorite_reasoning_levels` stores optional effort by exact favorite ID. An absent or empty effort uses the adapter default. An explicit effort the adapter does not declare is an error; startup fails or a running selection remains unchanged. Telegram's manual model switch remains instance-scoped and uses the adapter default.
Sources: `internal/config/config.go` (`Config`), `internal/runtime/runtime.go` (`NewAgent`, `applyModel`, `SetModel`, `SetModelLocal`)

### [X] Wire mapping, only when set
`provider.Request.ReasoningLevel` is filled from `Client.ReasoningLevel`; `Client.ReasoningLevels()` exposes the declaration. An empty level adds nothing to the request:
- OpenAI Chat: `reasoning_effort` (omitempty).
- API-key Responses: `"reasoning":{"effort":"<level>"}` (pointer, nil when empty).
- ChatGPT OAuth Responses: `chatGPTReasoning` `Effort` (and `Context` for lite, `all_turns`); an empty level still serializes `"reasoning":{}`, preserving prior bytes.
- Anthropic: `output_config.effort`; Google: `generationConfig.thinkingConfig.thinkingLevel` with `includeThoughts` always requested ([usage](usage.md), [anthropic](anthropic.md)).
Sources: `internal/provider/protocol.go`, `internal/provider/openai_chat_protocol.go`, `internal/provider/openai_responses_api.go`, `internal/provider/openai_responses.go`

### [X] Cycling and explicit set
`CycleReasoningLevel` cycles the declared levels (`""` → first → … → last → `""`) in memory; with none declared it returns `model <id> does not support reasoning levels` and leaves state unchanged. `SetReasoningLevel` treats `default` (case-insensitive) as clear; a non-empty value must be declared, else an error lists the valid levels; it has no console caller.
Sources: `internal/runtime/runtime.go`

### [X] Compaction on the main client
One default model (`default_model`) and one provider client per agent; the compactor uses the same client, so summarization runs on the current model with the interactive level. `applyModel` rebuilds the client for both `Agent.Provider` and `Compactor.Provider` ([default model](model-roles.md)).
Sources: `internal/runtime/runtime.go`, `internal/compaction/compaction.go`

## Constraints
- Console controls and status display are documented in [console](../console/console.md).
- Each Ctrl+] rebuilds the provider client via `applyModel` (prompt-cache key, Responses identity, raw capture, OAuth handling); heavier than a value update, consistent with model switching.
- Raw-mode rendering and the TTY read loop are not unit-tested; handlers are verified directly.
