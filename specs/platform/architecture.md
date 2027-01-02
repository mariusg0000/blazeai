# Architecture

WHAT: Compose the agent runtime, transports, tools, and declared provider protocols into one Linux binary.
HOW: Native protocol translation stays at the provider boundary and persistence in sessions; no protocol negotiation. Remote model adapter catalog is a mandatory external dependency.

## Scope
Process composition, package responsibilities, dependency direction, per-turn dataflow, build, versioning, and release packaging. Details of each subsystem live in its own module.

## Requirements

### [X] Entrypoints and startup
- Single main binary (module `github.com/mariusg0000/blazeai`). `main.go` is the composition root; `embed.go` embeds `prompts/*` and `skills` via `//go:embed`.
- Transports: console (default) and Telegram (opt-in); `-daemons`/`-daemon` are headless runners (see [daemons](../daemons/daemons.md)). No other transport exists.
- Flags: `-c` continue last cleanly closed session (console), `-r` resume most recent session, `-console` (default), `-sync-models` update the catalog and exit, `-auth-openai` ChatGPT OAuth authorization and exit, `-telegram <instance>`, `-daemons` (scheduler), `-daemon <file>` (single headless run; both conflict with the other mode flags). `-sync-models` and `-auth-openai` reject being combined with other arguments. `--version` (or `-version`) as the only argument prints `blazeai <version>` and exits before `run()` ([build and version](#x-build-and-version)).
- Startup order: ignore SIGQUIT → `platform.Detect()` → `platform.Bootstrap()` → `config.SyncModelCatalog` (one conditional update; no periodic updater) → early exit for `-sync-models` and `-auth-openai` → config (`NeedsFirstRun()` → `runFirstRun()`, else `config.Load()`) → builtin asset filesystems → transport dispatch.
- Console: open session (`LastClean` for `-c`, `Last` for `-r`, else `Create`) → `runtime.NewAgent(..., "console")` → `Compactor.RebuildForResume` on resume → console `Run()`. Telegram: `telegram.Run`.
Sources: `main.go`, `embed.go`

### [X] Packages and dependency rules
- `internal/runtime/` turn lifecycle, prompt construction use, tool dispatch, compaction trigger, reasoning-level selection, worker child orchestration.
- `internal/console/`, `internal/telegram/` transports. `internal/images/` image resize to JPEG.
- `internal/tools/` native tools and registry. `internal/prompt/` per-call prompt assembly. `internal/skills/` skill parsing and discovery.
- `internal/config/` configuration, providers, catalog parse/sync/cache. `internal/session/` persistence, usage, raw capture. `internal/compaction/` rolling `summary.md`.
- `internal/provider/` native OpenAI/Anthropic/Google clients, SSE, retry, OAuth, immutable Anthropic replay. `internal/usage/` provider-neutral usage normalization.
- `internal/daemons/` definitions, cron matching, scheduler, headless runs. `internal/atomicfile/` atomic write helper. `internal/buildinfo/` build version. `internal/platform/` OS detection, shell chain, app home. `internal/helpers/` host helper detection.
- Rules: acyclic; `main` → all; runtime → config, session, platform, prompt, tools, compaction, provider, skills, atomicfile; prompt → skills, helpers, platform, session; provider → config, session, tools, usage; compaction → session, provider, config; tools → skills, platform; `platform` has no internal dependencies.
Sources: `internal/runtime/`, `internal/console/`, `internal/telegram/`, `internal/images/`, `internal/tools/`, `internal/prompt/`, `internal/skills/`, `internal/config/`, `internal/session/`, `internal/compaction/`, `internal/provider/`, `internal/usage/`, `internal/daemons/`, `internal/atomicfile/`, `internal/buildinfo/`, `internal/platform/`, `internal/helpers/`

### [X] Per-turn dataflow
user input → session append → `sanitizeSession` → `Builder.Build` (full prompt rebuild, nothing cached) → copy-on-write directive injection → `Provider.StreamWithPhase` (validate/lower → SSE) → usage record → assistant message persist → tool dispatch loop ([sudo approval](../runtime/core.md#x-sudo-pipeline) when required, execute, persist) → `ShouldCompact`/`Compact` → loop until no tool calls.
Sources: `internal/runtime/runtime.go`

### [X] Build and version
- Build: `CGO_ENABLED=0 go build`; targets linux/amd64 and linux/arm64.
- `internal/buildinfo.Version` is stamped with `-ldflags -X github.com/mariusg0000/blazeai/internal/buildinfo.Version=<version>`: the release tag in release builds, `git describe --tags --dirty --always` in other stamped builds; an unstamped build reports `dev`. `--version` and the OpenCode Go `User-Agent` read it; the console splash shows `Short()` (cut at the first `-`, `+` appended).
- Prompt and builtin skill changes need a rebuild (immutable embedded FS).
Sources: `main.go`, `embed.go`, `go.mod`, `internal/buildinfo/buildinfo.go`, `internal/provider/provider.go` (`openCodeGoUserAgent`)

### [~] Release packaging
`scripts/release.sh vMAJOR.MINOR.PATCH` rejects an invalid version, a missing tool, a repository without commits, a branch other than `main`, a dirty working tree, an existing tag, and existing output. It cross-compiles the two Linux targets with `-trimpath -ldflags "-s -w -X .../internal/buildinfo.Version=<tag>"`, packages each binary with `README.md`, `LICENSE`, and `scripts/install.sh` as tar.gz, writes `checksums.txt` (SHA-256) and publishes the set to `dist/<tag>/` only after every build succeeds, then creates the local tag. It does not push, deploy, or publish a GitHub Release.
Verified: version-format and no-commit rejections.
Planned: an end-to-end run on a committed, clean `main` (archives, stamped version, tag).
Sources: `scripts/release.sh`

## Constraints
- No builtin provider or model list exists; protocols, endpoints, and capabilities come from the remote catalog (validated local cache), a mandatory external dependency. See [catalog](../catalog/catalog.md).
