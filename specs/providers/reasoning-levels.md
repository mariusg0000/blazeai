# Reasoning levels

WHAT: Select only reasoning levels explicitly declared by the chosen model adapter.
HOW: Levels are declared verbatim in the adapter (declared order is cycling order); the active level lives in memory only, resets on model switch, and is lowered per dialect only when set. Nothing is guessed or mapped.

## Scope
Console transport only. Telegram has no reasoning surface. Compaction never carries the interactive level. Reasoning output display (`ShowReasoning`) is not part of this feature.

## Requirements

### [X] Catalog and adapters declare per-model levels
`reasoning_levels` is an optional per-model list in the catalog and in user adapters; absent or empty means no selectable levels. One validator (`validateReasoningLevelDeclaration`) covers every source (catalog composition, user adapters, cache reload): levels require `reasoning: true`; at most 8 entries; each non-empty, at most 32 characters, lowercase `[a-z0-9_-]`, unique. Violations are explicit errors; no clamping or silent drop. Models without a declaration surface `model <id> does not support reasoning levels` on Ctrl+]. Curation is manual in the catalog repository ([catalog](../catalog/catalog.md)); declarations come from provider documentation or an explicit user statement, not from models.dev `reasoning_options`.
Sources: `internal/config/model_catalog.go`, `internal/config/config.go`

### [X] In-memory level, reset on model switch
`Agent.ReasoningLevel` is the active value, empty at startup; nothing is persisted (not in `config.json`, no agents state). `applyModel(modelID, level)` is the single model-application point: the level is kept only when declared by the new model, else it becomes the empty default (`normalizeReasoningLevel`). `SetModel` and `NextFavoriteModel` (Ctrl+\) reset it; `SetModelLocal` (Telegram) resets in memory.
Sources: `internal/runtime/runtime.go`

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

### [X] Console surface
Status bar order is `model | reasoning | workDir | CTX ...`; the reasoning segment is bold orange (`\033[1;38;5;208m`) on the shared background; an empty level renders four blank characters to reserve width. Ctrl+] cycles (failure: `Reasoning level error: <err>` on the red notify lane); Ctrl+\ switches to the next favorite model (failure: `Model switch error: <err>`); success only refreshes the status bar. There is no `/reasoning` command.
Sources: `internal/console/console.go`

### [X] Compaction on the main client
One default model (`default_model`) and one provider client per agent; the compactor uses the same client, so summarization runs on the current model with the interactive level. `applyModel` rebuilds the client for both `Agent.Provider` and `Compactor.Provider` ([default model](model-roles.md)).
Sources: `internal/runtime/runtime.go`, `internal/compaction/compaction.go`

### [ ] Persist model and effort pairs
Description: Save the console manual model and effort together. Save favorite effort independently. An omitted effort means the adapter default.
Acceptance: Startup restores the manual pair. Favorite cycling applies the saved favorite effort. An unsupported explicit effort does not replace the active selection.

## Constraints
- An undeclared requested level is silently normalized to the empty default when the agent is created or the model applied (approved reset-on-invalid behavior).
- Each Ctrl+] rebuilds the provider client via `applyModel` (prompt-cache key, Responses identity, raw capture, OAuth handling); heavier than a value update, consistent with model switching.
- Raw-mode rendering and the TTY read loop are not unit-tested; handlers are verified directly.
