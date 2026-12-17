# Context window in the console status bar
Status: completed

## Request
Status bar CTX shows `12k/40k/128k`: current, threshold, maximum. Current
clean white, threshold green, maximum red, all bold. Unknown maximum is not
shown. Threshold warning when too close to the maximum.

## Scope
Done: server kind persisted on local providers, live context probe for
llama.cpp, vLLM, Ollama, LM Studio; status bar display with colors and
threshold warning; `M` formatting at or above 1M.
Not done: context window for cloud/catalog models; changes to the `/connect`
context check; Telegram or daemons.
Acceptance: see `[ ]` sections in `specs/console/console.md` (Context window
in the status bar) and `specs/providers/connect.md` (Live server context
probe).

## Decisions
- Server kind stored as `Provider.Server` (`server` JSON, omitempty), set by
  `/connect` presets; provider names are editable, so no guessing by name or by
  trying endpoints.
- Probe is live (startup, before each prompt read, after favourite shortcut
  switch) with a 2 s timeout, cached per model ID; a saved value would go stale
  when the server restarts with another context.
- Ollama: `/api/ps` `context_length` (loaded model only); `/api/show`
  `context_length` is the training context, not the configured one, so unused.
- LM Studio: `GET /api/v0/models/<model>` `loaded_context_length` (loaded
  only).
- Probe failure or unknown → `/max` hidden, no message (display only).
- Warning: threshold > 80% of max → threshold bold yellow.
- Colors: used `\033[1;97m`, threshold `\033[1;92m`, warning `\033[1;93m`,
  max `\033[1;91m`.
- Existing local config provider `llamacpp` gets `"server": "llamacpp"` only
  when the new binary is deployed locally: config loading rejects unknown
  fields, so the old deployed binary would fail on it. NAS and node have no
  keyless providers.

## Tasks
- [X] 1. Context window display — CTX used/threshold/max with live local probe
  - [X] 1.1 Server kind field and live context probe — bab44fd
  - [X] 1.2 Status bar max display and threshold warning (depends on 1.1)

## Contracts
### 1.1 Server kind field and live context probe
Goal: local providers record their server kind and `provider.LocalContextWindow` reports the active model's live server context.
Files: `internal/config/config.go`, `internal/config/config_test.go`, `internal/connect/local.go`, `internal/connect/*_test.go`, `internal/provider/local_server.go`, `internal/provider/local_server_test.go`
Steps:
1. `config.Provider` gains `Server string` with JSON tag `server,omitempty`, documented (local server kind, set by `/connect` presets).
2. `validateProviders`: a non-empty `Server` must be one of `llamacpp`, `ollama`, `lmstudio`, `vllm` and requires `auth_type: none`; otherwise an error naming the provider and value.
3. `/connect` local path: a newly created provider stores `Server = preset.name` (empty for Other). A reused existing provider is left unchanged.
4. `internal/provider/local_server.go`: add `OllamaLoadedContext(ctx, root, model)` reading `GET <root>/api/ps` `models[]` (`name`/`model`, `context_length`): returns 0, nil when the model is not listed; error when listed without a positive `context_length`. Add `LMStudioLoadedContext(ctx, root, model)` reading `GET <root>/api/v0/models/<model>` `loaded_context_length`: 0, nil when absent or 0 (not loaded).
5. Add `LocalContextWindow(ctx context.Context, cfg *config.Config, modelID string) (int, error)`: resolves the provider via `config.SplitModelID` + `cfg.ProviderByPrefix`; unknown provider is an error; empty `Server` returns 0, nil; dispatches by kind to `LlamaCppContext`, `VLLMMaxModelLen` (endpoint), `OllamaLoadedContext`, `LMStudioLoadedContext` (root via `LocalServerRoot`). Document with WHAT/HOW.
Tests:
- config: provider with `server: "llamacpp"` and `auth_type: none` validates; `server: "foo"` fails; `server: "ollama"` with an API key provider fails.
- connect: local preset flow (existing test harness) saves `server` equal to the preset name; Other saves none.
- provider (httptest): Ollama `/api/ps` with the model loaded returns its `context_length`; model absent returns 0; listed without `context_length` errors. LM Studio loaded returns `loaded_context_length`; not loaded returns 0. `LocalContextWindow` dispatches llamacpp `/props`, vllm `/models`, and returns 0 for a provider without `server`; unknown provider prefix errors.
Do NOT: change the `/connect` context check or its prompts; add retries or fallbacks; touch console code.
Verify: `go build ./... && go vet ./internal/config/ ./internal/connect/ ./internal/provider/ && go test ./internal/config/ ./internal/connect/ ./internal/provider/`
Stop if: the connect test harness cannot observe the saved provider without refactoring; `ProviderByPrefix` semantics do not match model IDs created by `/connect`.

### 1.2 Status bar max display and threshold warning
Goal: the console status bar CTX field shows `used/threshold/max` with the agreed colors and threshold warning, hiding max when unknown.
Files: `internal/console/console.go`, `internal/console/status_test.go`
Steps:
1. Console state: cached max context and the model ID it belongs to. `refreshContextMax()` calls `provider.LocalContextWindow` with a 2 s timeout for `c.Agent.ModelID`; an error or 0 stores 0 (unknown); no message printed.
2. Call it at the start of each loop iteration in `runTTY` before `ReadLine` (covers startup, turns, slash-command model switches) and after a successful `shortcutNextFavoriteModel` switch before the lane repaint.
3. `buildStatusBar`: CTX tail is `CTX <used>/<threshold>` plus `/<max>` only when the cached max is > 0 and its model ID equals `c.Agent.ModelID`. Width accounting includes the extra field.
4. Colors, all bold: used `\033[1;97m`, threshold `\033[1;92m`, max `\033[1;91m`; threshold `\033[1;93m` instead when max is shown and threshold > 80% of max (`threshold*5 > max*4`). `CTX ` label and `/` separators keep the current dim style.
5. `formatStatusTokens`: values ≥ 1,000,000 render as millions with one decimal, trailing `.0` dropped (`1M`, `1.5M`); smaller values unchanged.
Tests:
- `formatStatusTokens`: 1000000 → `1M`, 1500000 → `1.5M`, 128000 → `128k`, 9500 → `9.5k`.
- status bar with cached max 128000 for the active model: visible text contains `CTX 12k/40k/128k`, threshold colored green, max red.
- threshold 110000, max 128000: threshold colored yellow.
- cached max 0, or cached for another model ID: visible text ends with `CTX 12k/40k`, no third field.
- `refreshContextMax` against an httptest llama.cpp `/props` stores its `n_ctx`; against a closed server stores 0 with no output.
Do NOT: change Telegram, daemons, the end-of-turn separator, or other status bar fields; add new config.
Verify: `go build ./... && go vet ./internal/console/ && go test ./internal/console/`
Stop if: model switches happen on paths not covered by step 2 in a way that leaves a stale max shown for the wrong model.

## Current
Task: 1
Subtask: 1.2
Stage: close
Coder session: none
Next action: none; set "server": "llamacpp" on local provider llamacpp at next deploy local.

## Issues
- none
