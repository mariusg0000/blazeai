# Connect

WHAT: One interactive flow, `/connect`, adds a model source at any time: a catalog provider (API key or ChatGPT OAuth), a custom OpenAI-compatible endpoint, or a local model server, which works without internet.
HOW: `internal/connect` drives first-run and the console command through one `Prompter` interface (print, line, secret, choose); local servers are probed for models, declared capabilities, and context size, and a local model is verified with one real streaming request before the config is saved.

## Scope
The `/connect` console command, first-run reuse of the same flow, local server presets and probing, the verification request, and how connected sources persist. Not covered: Telegram and daemon transports (no interactive setup there), the `-auth-openai` CLI flag (unchanged), per-model reasoning levels for local models, offline catalog handling ([catalog](../catalog/catalog.md)).

## Requirements

### [X] `/connect` command and first-run
`/connect` (no arguments; any argument → `usage: /connect`) is a console command available at any time; `/auth` no longer exists. `connect.Run` shows the menu: Provider from the catalog (listed only when a validated catalog is loaded, otherwise the line `Catalog unavailable (offline): catalog providers are hidden`), Local server, Custom endpoint. Every menu (source, catalog provider with its endpoint as detail, model, local server, ChatGPT account) goes through `Prompter.Choose`, which the console and first-run implement with the console picker ([console](../console/console.md#x-slash-commands-and-shortcuts)): invalid input re-asks; a cancel returns `connect.ErrCancelled`, which `/connect` ends silently and first-run reports as `setup cancelled`. Endpoint model lists print `Fetching models…` first. Every path adds the model to the favorites, saves the config, and returns the display model id; the console then asks `Switch to <model> now? [Y/n]` (yes switches and persists it as the default model like `/model`). First-run builds a default config, attaches the catalog cache when present (missing cache ignored, invalid cache is an error), runs `connect.Run`, and sets `default_model` to the returned model.
- Catalog, API key: catalog providers sorted by name; an already configured provider asks `Replace API key? [y/N]` (anything but yes cancels with no change); the key is read as a secret; the key is checked with `GET <endpoint>/models` (a failure saves nothing); the model is picked from the catalog models ([catalog](../catalog/catalog.md#x-composition-and-resolution)), in alphabetical order ignoring case.
- Catalog, ChatGPT OAuth: account targeting as in [aliases](aliases.md#x-multi-account-chatgpt-oauth-targeting), then the browser flow; the model is picked from the catalog models; all of them become favorites and the picked one is returned.
- Custom: name (unique, no whitespace, `/`, `|`, `*`), endpoint, required API key, model from the endpoint; saved with the wildcard adapter `<provider>/*` (`openai-chat`, tools, no reasoning, `include_stream_usage`, idle 600 s).
Rationale: one entry point replaces two divergent flows (first-run and `/auth`), and adding a source later no longer requires editing JSON by hand. Menus re-ask instead of aborting so a typo does not discard flow progress; `Tools?`/`Reasoning?` keep no default because they set model capabilities.
Sources: `internal/connect/connect.go`, `internal/connect/catalog.go`, `internal/console/console.go`, `firstrun.go`

### [X] Local server presets and discovery
Presets: llama.cpp `http://127.0.0.1:8080/v1`, Ollama `http://127.0.0.1:11434/v1`, LM Studio `http://127.0.0.1:1234/v1`, vLLM `http://127.0.0.1:8000/v1`, Other (URL entered). An empty endpoint answer keeps the preset. Models come from `GET <endpoint>/models` without credentials; one model per run; an unreachable server or empty list is an error naming the endpoint. Provider name: the preset name (`llamacpp`, `ollama`, `lmstudio`, `vllm`) or one entered for Other; an existing keyless provider with the same name and endpoint is reused, any other collision asks for a new name.
Sources: `internal/connect/local.go`, `internal/provider/provider.go`

### [X] Declared capabilities, never guessed
Ollama: `POST <root>/api/show` `capabilities` sets `tools` (`tools`) and `reasoning` (`thinking`); a response without `capabilities` is an error. Other servers: the user answers `Tools?` and `Reasoning?` (`y`/`n`, no default; anything else prints `Answer y or n.` and re-asks). Without tools the flow states that the model works as chat only.
Sources: `internal/connect/local.go`, `internal/provider/local_server.go`

### [X] Server context check
Read from llama.cpp `GET <root>/props` (`default_generation_settings.n_ctx`) and vLLM `max_model_len` of the model in `/models`; entered by the user for Ollama (prompt names `OLLAMA_CONTEXT_LENGTH`), LM Studio, and Other. A context below `compaction.maxContextTokens` is an error naming both values and the remedies (raise the server context, or lower the threshold with `/ctx`). Probes use a 10 s timeout, no retries.
Rationale: a server that truncates silently is the failure the project forbids; the threshold only protects the session if the server holds at least that much.
Sources: `internal/connect/local.go`, `internal/provider/local_server.go`

### [X] Verification request
For a local model, a copy of the config with the new provider and adapter sends one real stream through `provider.NewClient`: a one-line user message, plus one trivial tool when `tools` is declared. Failure (including missing usage, see [usage](usage.md)) stops the path with nothing saved; a rejected request with tools adds `llama.cpp: start the server with --jinja`. Catalog and custom paths send no verification request.
Sources: `internal/connect/local.go`

### [X] Persistence of local providers
A local provider is saved with `auth_type: none`: the validator accepts it only with an empty `api_key` and no OAuth credentials, and requests carry no `Authorization` header. The model gets the exact user adapter `<provider>/<model>`: `openai-chat`, declared capabilities, `include_stream_usage: true`, `include_reasoning_content: false`, `idle_timeout_seconds: 600`. Other models of the same server need their own `/connect` run.
Rationale: local models differ in capabilities, so an exact adapter per model records what was declared for that model; 600 s covers long prompt processing on local hardware ([timeouts](timeouts.md)).
Sources: `internal/connect/local.go`, `internal/config/config.go`, `internal/provider/provider.go`, `internal/provider/openai_responses_api.go`

### [X] Live server context probe
A keyless provider created by a local preset stores its server kind (`server`: `llamacpp`, `ollama`, `lmstudio`, `vllm`; omitted for Other); the validator rejects other values and a `server` without `auth_type: none`. `provider.LocalContextWindow` returns the context the active model is served with now: llama.cpp `/props` `n_ctx`, vLLM `max_model_len`, Ollama `GET <root>/api/ps` `context_length` of the loaded model, LM Studio `GET <root>/api/v0/models/<model>` `loaded_context_length`. A provider without server kind, a model not loaded, or an LM Studio 404 returns 0 without error; an unknown provider prefix is an error. Used for display ([status bar](../console/console.md#x-context-window-in-the-status-bar)) as the preferred max over the adapter's declared `context_tokens`; the `/connect` context check is unchanged.
Rationale: provider names are user-editable, so the kind is recorded, not guessed from the name or by trying endpoints; Ollama `/api/show` reports the training context, not the configured one.
Sources: `internal/provider/local_server.go` (`LocalContextWindow`, `OllamaLoadedContext`, `LMStudioLoadedContext`), `internal/config/config.go` (`Provider`, `validateProviders`), `internal/connect/local.go` (`applyLocal`)

## Constraints
- Interactive only: Telegram and daemons never prompt; the console reads through its auxiliary `/dev/tty` input.
