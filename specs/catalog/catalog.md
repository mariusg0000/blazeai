# Remote model adapter catalog

WHAT: Protocols, endpoints, capabilities, and reasoning levels of every model come from a curated remote catalog published as JSON, cached validated on disk.
HOW: Strict all-or-nothing validation; per-model protocol; catalog endpoints compose into the model definition. The only silent fallback in the project is reuse of the last validated cache after a failed update.

## Scope
Catalog schema, sync, cache, resolution, and the procedure to add models. User adapters and config validation: [config](../platform/config.md). Protocol clients: [protocols](../providers/usage.md).

## Requirements

### [X] Mandatory dependency
BlazeAI has no builtin provider or model list. Catalog models resolve only through a valid catalog (fresh fetch or cache); user adapters in `model_adapters.json` (local servers, custom endpoints) resolve without it. No embedded catalog, seed, or guessed capabilities; protocols are never negotiated or switched on error.
Rationale: error-driven capability probing cannot prove capabilities and violates the no-fallbacks rule; a curated catalog can.
Sources: `internal/config/model_catalog.go`, `internal/config/model_catalog_sync.go`, `internal/config/config.go`

### [X] Source and schema
- Source: optional `catalog_url` in `config.json`; default `config.DefaultCatalogURL` = `https://raw.githubusercontent.com/mariusg0000/model-adapters/main/model_adapters.json`. Explicit `null`/empty/blank is an error. URL rules: https, hostname required, no userinfo, no fragment; redirect targets are revalidated.
- Strict schema (`ParseModelCatalog`; unknown fields and trailing JSON rejected): `{schema_version: 1, revision > 0, providers: {name → {auth_type, default_protocol, openai_chat?, responses?, anthropic?, models, title?, endpoints?, session_header?, client_version?}}}`. Provider names are non-blank without whitespace, `/`, `*`. `auth_type` is `api_key` or `oauth`; `default_protocol` is one of the five protocols; OAuth requires `openai-responses`. Models are exact names (no `*`) with required `tools`/`reasoning` booleans, optional protocol override, optional options, optional `reasoning_levels`, and optional `context_tokens` (declared context window, a positive integer when present; an explicit `0` or negative value is a schema error).
- Options resolve per option from the model override then the provider default; a missing required option errors; unrelated variants are not inherited across a protocol override.
- Provider `endpoints` (per protocol, absolute https, no userinfo/query/fragment) and `session_header` carry no credentials. `client_version` (no whitespace) is the Codex client version BlazeAI reports to the ChatGPT backend; it is optional in the schema, but a ChatGPT request without it is an error ([Codex route](../providers/usage.md)). Provider keys are matched to local accounts through their effective upstream ([aliases](../providers/aliases.md)).
Sources: `internal/config/model_catalog.go`

### [X] Composition and resolution
`RemoteModelCatalog.Resolve` matches the canonical local provider name and exact model name; the local auth contract must match the catalog `auth_type`; the composed definition is validated against the local provider. The effective protocol's catalog endpoint is composed in with `{model}` replaced by the bare model name (a missing endpoint for the protocol is an explicit error), together with `session_header` and `client_version`. `NewClient` adopts the definition endpoint for catalog-resolved models, so the catalog decides where credentials are sent; user-adapter definitions with an empty endpoint keep the local provider endpoint, and a user adapter is the escape hatch for custom bases. `SaveTo` writes only user overrides, never the catalog. `ReloadModelAdapters` reloads from disk without network.
Rationale: one curated catalog serves several consumers; per-model filtering of unsupported entries was rejected because disappearing models are a silent failure, and the catalog is repairable at source. Catalog endpoints remove the mismatch where one local provider entry cannot name per-protocol bases.
Model menus (`/model`, Telegram, `/connect`) list a catalog provider's models from the catalog (`Config.CatalogModelNames`: catalog entries plus exact user adapters of the same upstream), never from the provider; providers without a catalog entry (local, custom) list `GET <endpoint>/models`.
Rationale: a provider's own list contains models without an adapter, and the ChatGPT list depends on the reported client version; every listed model must resolve. Accepted drawback: the list may contain models the account cannot use.
Sources: `internal/config/model_catalog.go`, `internal/config/config.go`, `internal/provider/provider.go`, `internal/runtime/runtime.go` (`ListProviderModels`)

### [X] Sync, cache, and failure policy
- `SyncModelCatalog` runs once at startup after Bootstrap (a missing config file uses the default URL; any other config error stops); `-sync-models` runs the same update and exits. No periodic updater.
- One update: HTTPS GET with `If-None-Match` when a validated same-source snapshot with an ETag exists; 10 s bound; 64 MiB body cap; 304 reuses the matching cache; a lower revision than the cached same-source revision is rejected; flock `model_catalog.lock`; atomic temp (0600) rename publish of `model_catalog_cache.json` `{source_url, etag, catalog}`. A changed source drops the previous ETag. Requests carry no credentials.
- The cache is fully re-validated on load. Any update failure silently reuses the last validated cache (no warning); without one, see offline startup below. `LoadFrom` and `ReloadModelAdapters` are disk-only; `LoadModelCatalog` errors on a missing or invalid cache.
Sources: `internal/config/model_catalog_sync.go`

### [X] Offline startup without a catalog
A failed update with no validated cache (missing or invalid) returns an error wrapping `ErrModelCatalogUnavailable`; startup continues silently on it, while `-sync-models` still reports it and other errors still stop startup. With no catalog loaded, resolving a model that no user adapter matches fails with `model <id> needs the model catalog, which is unavailable (no network and no validated cache)` (matches `ErrModelCatalogUnavailable`, never reported as a missing catalog entry). Config validation therefore fails with that error when a configured model role needs the absent catalog. Loading and saving config do not resolve persisted favorites. Attempting to select an unresolved favorite reports an error and leaves the current model unchanged. First-run and `/connect` hide the catalog path when none is loaded ([connect](../providers/connect.md)).
Rationale: a local model must be usable without internet; the catalog stays mandatory for the models it describes, never guessed or embedded.
Sources: `internal/config/model_catalog_sync.go`, `internal/config/config.go`, `internal/provider/provider.go`, `main.go`, `firstrun.go`

## Constraints

### Adding or updating a catalog adapter (procedure)
The catalog lives in the public repository `mariusg0000/model-adapters` (`main`, root `model_adapters.json`) and changes independently of BlazeAI. Entries are never guessed; an unknown model stops with `ModelCatalogEntryMissingError`.
1. **Check the source.** Look up `<provider>/<model-id>` in `https://models.dev/api.json`; the exact id must exist under the same provider. Read `tool_call` → `tools`, `reasoning` → `reasoning`. For a pattern request, add only ids found in the source and ask about the rest.
2. **Choose the protocol.** Inherit the provider default; override only for a documented exception. Anthropic needs a documented or approved positive `max_tokens`.
3. **Choose `reasoning_levels`.** Declare only from provider documentation or an explicit user statement; otherwise omit (Ctrl+] then reports the model does not support levels).
4. **Edit** `overrides.json` in `mariusg0000/model-adapters` and regenerate `model_adapters.json` (its `CLAUDE.md`): required `tools`/`reasoning` booleans, next to related models. `schema_version` stays 1; `revision` may stay or increase, never decrease.
   New ChatGPT models: also set `client_version` of `openai-chatgpt-oauth` to the latest Codex CLI release.
5. **Keep BlazeAI in step.** Copy the catalog to `testdata/model_adapters.json` and update the revision assertion (and any provider count or model id the tests name) in `internal/config/model_catalog_test.go`.
6. **Verify.** `go test -count=1 ./internal/config/...` and `go vet ./...`.
7. **Publish.** New commit pushed to `main` of the catalog repository (no amend or force-push).
8. **Activate.** `blazeai --sync-models` on each machine. A model still missing after sync means the push or revision check failed.
Limit: `tools`/`reasoning` come from models.dev or user assignment, not verified against the live provider.

## Open Questions
- Live-provider verification is not claimed for newer providers (no credentials available); `openrouter` and `kie` keep `include_stream_usage=false` and `include_reasoning_content=false` in the catalog until live tests justify otherwise.
