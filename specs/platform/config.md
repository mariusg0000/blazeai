# Platform and config

WHAT: Bootstrap the host and load validated explicit provider/model configuration; first-run setup.
HOW: User adapters resolve before the validated remote catalog; protocol options are declared, never guessed. Missing or invalid required configuration stops with an explicit error (no fallbacks).

## Scope
Host bootstrap, `config/` files, validation, first-run. Catalog parsing, sync, and cache: [catalog](../catalog/catalog.md). Provider aliases: [aliases](../providers/aliases.md).

## Requirements

### [X] Platform bootstrap and project scoping
- App home `$HOME/blazeai`. `Bootstrap()` creates 0755 subfolders `skills/`, `scripts/`, `backups/`, `projects/`, `config/`, `telegram/`, `user/`; `scripts/venv/` is created lazily with user approval; the legacy `sessions/` folder is removed. No README files are written. `daemons/` is read by the scheduler, not created.
- Project scoping: `ProjectFolderName(workDir)` = slash-normalized, `/` and `:` → `_`, lowercased, trimmed; `ProjectDir` = `app_home/projects/<name>`; `EnsureProjectDir` creates `sessions/` and `skills/`.
- OS and shell: see [linux-only](linux-only.md).
Sources: `internal/platform/platform.go`

### [X] Config files (`app_home/config/`)
- `config.json` (0600, atomic write): `providers` [{name, alias?, upstream?, endpoint, api_key?, auth_type?, oauth?}], `catalog_url?`, `skill_catalog_url?` (skill depot catalog; omitted = default depot catalog URL `https://raw.githubusercontent.com/mariusg0000/blazeai-skill-depot/main/catalog.md`), `update_repo_url?` (fallback update repository; omitted = not configured, no default assigned to the field; see [auto-update](../runtime/auto-update.md)), `favorite_models`, `default_model` required (main and compaction calls; workers inherit parent current model; exec default), `compaction`, `worker_max_turns` (default 60, ≥ 1), `max_image_long_size` (default 1200, ≥ 1, longest-side bound for incoming images), `debugPrompt`. The obsolete `models_dev_provider` provider field is tolerated on parse and omitted on save.
- `model_adapters.json` (0600, atomic write): user adapter overrides `{"adapters": {...}}`. Each entry declares a protocol (`openai-chat` | `openai-responses` | `openai-responses-api` | `anthropic-messages` | `google-generate-content`) and `capabilities` {tools, reasoning}. Variants: `openai_chat` {include_stream_usage, include_reasoning_content}, `responses` {lite}, or `anthropic` {max_tokens}; only the matching dialect's variant is permitted (API-key Responses and Google permit none). Optional `endpoint` (absolute https URL, optional `{model}`), `session_header`, `client_version` (required by ChatGPT OAuth requests), and `idle_timeout_seconds` (positive; user adapters only; replaces the header wait and stream idle limits; `0` equals omitted). Empty endpoint keeps the local provider endpoint. Patterns: `provider/model` with at most one trailing `*`, including `provider/*`.
- `model_catalog_cache.json` (0600): validated remote catalog snapshot; see [catalog](../catalog/catalog.md).
Sources: `internal/config/config.go`

### [X] Validation
- `DefaultModel` required (`ErrDefaultModelUnassigned`); providers need unique non-empty names and endpoints; API-key providers need `api_key`; OAuth providers need `auth_type: "oauth"` and a non-empty `refresh_token`; aliases may not contain whitespace, `/`, `|`, `*`.
- `skill_catalog_url`, when present: non-empty valid https URL, no userinfo, no fragment (same validation as `catalog_url`); present-but-empty is an error. Omitted loads the default depot catalog URL.
- `update_repo_url`, when present: non-empty, https, host exactly `github.com`, no userinfo, query, or fragment, path `/<owner>/<repo>` (one trailing slash tolerated; segments `[A-Za-z0-9_.-]+`, not `.` or `..`); present-but-empty/null/invalid is a load error. Omitted = not configured (no default assigned). See [auto-update](../runtime/auto-update.md).
- Model IDs are `provider/model_name`; `|` is rejected (`ErrReasoningSuffix`).
- Adapter rules: `openai-chat` needs a non-OAuth provider and the chat variant; `openai-responses` needs an OAuth provider and the responses variant; `openai-responses-api` needs a non-OAuth provider and no variants; `anthropic-messages` needs API-key auth and an explicit positive `anthropic.max_tokens`, prohibits OpenAI variants, and may declare `reasoning_levels`; `google-generate-content` needs API-key auth and no variants. Contradictions and unknown protocols or options are explicit errors.
- Default model and favourites must resolve through a user adapter or the validated catalog; missing metadata is `ModelCatalogEntryMissingError`.
- Resolution order (`ResolveModelAdapter`): user exact → user longest trailing-wildcard prefix (model entries beat `provider/*`) → remote catalog exact (canonical provider name + exact model) → error.
Sources: `internal/config/config.go`, `internal/config/model_catalog.go`

### [X] First-run
- Trigger: config missing or `DefaultModel` empty; malformed config JSON stops with an error.
- Flow: load the validated catalog (unavailable stops first-run; no builtin list) → provider choice from catalog providers sorted by name plus a final Custom option (manual name/endpoint) → auth (API key, or OAuth browser login when the catalog `auth_type` is `oauth`) → model list (catalog models for catalog providers; `/models` for Custom; sorted) → default model → `config.Default()` with single provider, `FavoriteModels=[model]`, `DefaultModel=model`.
- Listing endpoint of a catalog provider: its default-protocol endpoint when free of `{model}`, else the first templating-free endpoint in sorted protocol order; none is an explicit error. The catalog `oauth` provider keeps the `openai-gpt` alias identity.
- Custom provider: a minimal user adapter `<name>/*` is added: `openai-chat`, tools=true, reasoning=false, `include_stream_usage`=true (compaction needs reported usage), `include_reasoning_content`=false, `idle_timeout_seconds`=600 (self-hosted prompt processing can take minutes), no endpoint. Catalog providers get no invented adapters.
- The selected model must resolve through a user adapter or the catalog, else first-run stops (`cannot define first-run model`) before saving. Then `Validate()` and `Save()`.
- `blazeai -auth-openai`: one-shot ChatGPT OAuth authorization replacing/creating the `openai-chatgpt-oauth` credential in an existing valid config; binds `127.0.0.1:1455`; prints the URL and the SSH forwarding hint; does not change the default model or favourites.
- Reconfiguration: builtin `blazeai-help-config` skill.
Sources: `firstrun.go`, `main.go`

### [X] Terminal width
Config `terminal_width` (default 100, min 40) caps the console wrap width; effective width is min(terminal columns - 1, `terminal_width`) ([console](../console/console.md#x-prose-width-and-wrapped-tool-lines)). An absent key loads the default; below 40 fails validation with `terminal_width must be at least 40`. Documented in the `blazeai-help-config` skill.
Sources: `internal/config/config.go` (`Config.TerminalWidth`, `Default`, `Validate`), `skills/blazeai-help-config.md`

### [X] Advisor model configuration
Optional `advisor_model` and `advisor_reasoning`: `advisor_reasoning` without `advisor_model` is an error; the model must be a valid `provider/model` reference resolving through a user adapter or the validated catalog; a set reasoning level must be declared by that model. Empty reasoning means the model's default level. Both fields unset means the advisor is not configured, and `/so` then errors without storing anything ([second opinion](../runtime/second-opinion.md)).
Sources: `internal/config/config.go` (`validateModelReferences`), `skills/blazeai-help-config.md`

### [X] Sleep prevention hook configuration
Optional `awake.state` is `enabled` or `disabled`; `awake.script` is an absolute executable path. `enabled` requires a script path; `disabled` may omit it but preserves a saved path. Omitting the object is valid and leaves behavior unchanged. Load and save reject an unknown state, a relative script path, and `enabled` without a script. Whether the file exists and runs is checked only when the hook starts, never by substituting a backend.
Sources: `internal/config/config.go` (`AwakeConfig`, `validateAwake`)
