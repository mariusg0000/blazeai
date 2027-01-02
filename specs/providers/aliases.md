# Provider aliases and multi-account upstream

WHAT: One catalog provider (adapter identity) can serve several account entries in `config.json`. The optional `upstream` field links an account to its catalog provider; `name` stays the unique account id.
HOW: Adapter identity (protocol, capabilities, auth contract) is per effective upstream; credentials, endpoint, and OAuth state stay per account entry. Without `upstream`, behavior is unchanged (effective upstream = name).

## Scope
Provider validation, effective-upstream normalization, adapter resolution, request headers, per-account OAuth refresh and targeting, persisted model-ID handling, Telegram display-prefix handling. Not covered: prompt assembly, compaction, automatic migration of persisted config.

## Requirements

### [X] Optional `upstream` and identity split
`Provider.Upstream` (`upstream,omitempty`). `ModelPrefix()` = `alias` if set, else `name`; `upstream` never affects display. `EffectiveUpstream()` = `Upstream` if set, else `Name`. Model IDs are `<display-prefix>/<model>`; adapter resolution converts to `<effective-upstream>/<model>` internally.
Sources: `internal/config/config.go` (`ModelPrefix`, `EffectiveUpstream`)

### [X] Validation
Existing checks stay (non-empty name/endpoint, unique name, non-colliding display prefix). `upstream` when set is non-blank, trimmed, and free of whitespace, `/`, `|`, `*`. Upstream uniqueness is deliberately not required: sharing one upstream is the feature.
Sources: `internal/config/config.go` (`validateProviders`)

### [X] Adapter resolution on effective upstream
`ResolveModelAdapter` maps the display prefix to an account (`ProviderByPrefix`), builds `<effective-upstream>/<model>`, tries user overrides (exact, then longest trailing wildcard), then the remote catalog. User overrides in `model_adapters.json` are keyed only in the effective-upstream namespace; `Validate` rejects a key whose upstream part is not a configured effective upstream. Display aliases are never valid adapter keys and there is no migration for alias-keyed keys. The catalog `Resolve` keys providers on `EffectiveUpstream()`; auth checks stay against the local account. Errors show the display model ID the user typed.
Sources: `internal/config/config.go`, `internal/config/model_catalog.go`

### [X] Client routing and headers
`Client` records `effectiveUpstream` (from the account entry) and separately the account `providerName`, used only for OAuth credential write-back. The opencode-go session identity headers (`x-opencode-session`, `User-Agent: blazeai/1.0`) are gated on `effectiveUpstream == "opencode-go"`, so a renamed sibling still sends them; a missing session identity fails locally before HTTP. Credentials, endpoint, and OAuth refresh stay per account; the `OAuthStore` closure writes back to exactly that entry. The Codex OAuth route is unchanged.
Sources: `internal/provider/provider.go`, `internal/provider/openai_responses_api.go`

### [X] Multi-account ChatGPT OAuth targeting
- `ChatGPTOAuthAccounts` scans providers whose effective upstream is `openai-chatgpt-oauth`, in config order, including the canonical entry with unset upstream.
- `InstallChatGPTOAuthCredential`: an existing account is updated in place keeping name/alias/upstream; a new account is appended with `upstream: openai-chatgpt-oauth`; the canonical name `openai-chatgpt-oauth` keeps `alias: openai-gpt` and unset upstream. The credential is installed only after a successful OAuth flow.
- `/connect` ChatGPT OAuth path: no account → canonical name; one account → picker `ChatGPT account` with the existing one as current item and `Register new account` (Enter selects the existing one); several → the accounts with no current item, plus `Register new account`. Favorites derive from the selected entry's `ModelPrefix()`.
- CLI `-auth-openai`: zero accounts → canonical install; one → that account; several → explicit error directing to `/connect`. Loopback port 1455; one flow at a time.
Sources: `internal/provider/openai_oauth.go`, `internal/connect/catalog.go`, `main.go`

### [X] Telegram display prefix
`State.Validate` resolves the persisted `selected_model` prefix through `ProviderByPrefix`. Model IDs are built and compared with `ModelPrefix()`; `Provider.Name` is used only for credential/model-list lookup and the provider picker label.
Sources: `internal/telegram/state.go`, `internal/telegram/commands.go`

### [X] Persistence without migration, no fallbacks
Model IDs stay persisted with the display prefix (config default model/favorites, Telegram state, usage keys); nothing rewrites them to the upstream namespace. Renaming a display prefix leaves dangling references. A dangling configured model role fails validation at startup with a provider-not-found error; a dangling favorite does not block startup. Catalog miss, unknown auth contract, ambiguous or absent OAuth target, invalid upstream, and alias-keyed overrides are explicit errors; nothing guesses or defaults an account or adapter. First-run creates the single canonical account (`openai-chatgpt-oauth`, alias `openai-gpt`, upstream unset).
Sources: `internal/config/config.go` (`Validate`, `ResolveModelAdapter`), `firstrun.go`

## Constraints
- The catalog carries per-protocol endpoints and `NewClient` adopts a catalog-resolved endpoint ([usage](usage.md)), so the catalog decides where an account's credentials are sent; user-adapter definitions without an endpoint keep the account endpoint.
- The default ChatGPT account's alias is `openai-gpt` but its user adapter overrides must be keyed `openai-chatgpt-oauth/...`.
- `-auth-openai` targets only a sole account. A real browser OAuth round-trip and the several-account `/connect` register branch are not unit-testable end to end (no seam; tests cover exchange functions against HTTP fixtures, enumeration, install, targeting, and error paths).
