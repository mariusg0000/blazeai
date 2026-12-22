# Workers CRUD

## Related skills — load before use
- `skill-crud`
- `blazeai-help-config`

Create or modify only on explicit user request. New named worker: search the depot first (Depot). Modify: read complete file first, preserve unrelated keys/body, write full updated file, re-read to verify.

## Format

- Location only: `{APP_HOME}/workers/<name>.md`. No project scope, no folder per worker; create `workers/` directory on first definition if missing.
- Name: basename without `.md` = worker ID = only description in `[WORKERS]` list; must say what worker covers. Single clear role word, capital first letter (e.g. `Coder`); no generic roles (`manager`, `helper`, `tool`) unless domain. Loader validity broader: `^[A-Za-z0-9_-]+$`; invalid-name, non-`.md`, and non-regular files are skipped in listings.
- `Generalist`: reserved builtin worker — unmodifiable, no definition file, no `Generalist.md` permitted (`Parse`/`Load` error `worker name "Generalist" is reserved for the builtin worker` when such a file exists). Catalog = `Generalist` + on-disk definitions. Create a new named worker only for a recurring need with its own rules/model/gate; punctual (one-off) specialization via the `worker` tool `skills` param on `Generalist`, not a new definition.
- Frontmatter optional: `---` line opens, next `---` line closes; no frontmatter = whole file is body. Keys only: `model`, `effort`, `max_turns`, `max_context_tokens`, `skills`, `required_skills`. Unknown key, duplicate key, malformed line, missing closing `---` = parse error.
- `model`/`effort`: single value each; empty = unset. `max_turns`: positive integer. `max_context_tokens`: positive integer, child compaction threshold in tokens. `skills`/`required_skills`: comma-separated lists, trimmed, deduplicated.
- Body: trimmed text after frontmatter (or whole file when no frontmatter). Empty body allowed.
- Body style: `skill-crud` Content rules.

## Semantics

- Launch by name: `worker` tool `name` param (required — never omit; no fitting definition => `Generalist`), or `blazeai exec -w <name>` (without `-w` = `Generalist` implicit). Body replaces only the rules section (`[PROFILE RULES]`) of the standard worker prompt; variables in body expand once at prompt build (built-ins plus `HOST_HELPERS_AVAILABLE`); unknown placeholders stay literal.
- Unset `model`/`effort`/`max_turns` inherit normal worker settings (config `worker_model`/`worker_reasoning`/`worker_max_turns`, else delegating session; exec base likewise). `model` set in definition: unset `effort` stays empty (model default), not inherited reasoning. `max_context_tokens` set replaces child compaction threshold; unset: parent live threshold (`worker` tool), config compaction default (`exec`).
- Validation before session creation: file parses; if `model`/`effort` set, effective model must resolve to an adapter and `effort` must be one of its declared reasoning levels. Missing/invalid/unresolvable = launch error, no session/job created. Never invent model ids or levels.
- `skills`: skills loaded into the **worker child session**. Union of this list + call-time list (`worker` tool `skills` param; `exec -skill`), resolved and persisted in child session as usual. Unknown skill name = launch error, no session created. Does not require delegating main session to have them loaded.
- `required_skills`: **not** loaded into worker, **not** loaded by launch. Precondition on the delegating main session only (`worker` tool launches): main must have already loaded each listed skill via `load_skill` in current epoch (after last compaction summary) before launching this named worker. Missing any = error naming missing skills, recommending `load_skill` first; no session/job created. `exec` ignores `required_skills` completely, with or without `-w` (no delegating session).
- Same skill name may appear in both lists: `skills` loads it into worker; `required_skills` demands main already loaded it. Independent meanings, different target sessions.
- Named definition re-read on every launch and resume; edits apply next launch, no restart needed. Resume only with the same `name` as launch: the effective name is persisted in the child session folder (`worker` file) at creation; a resume with a different name, or a missing/empty persisted name, is an error and the child does not run.
- Main prompt `[WORKERS — …]` section lists valid names sorted, always including `Generalist`; missing/empty directory = heading with only `Generalist`. Worker prompts never carry the list.

## Exec

- `blazeai exec -w <name>` reads the same definition file; `-w Generalist` or no `-w` = builtin `Generalist` implicit (no definition file read, config defaults, `Settings.Name` = `Generalist`). Missing definition = `LoadSettings` error before any session. Resume (`-session`) only with the same worker name as launch (persisted `worker` file; mismatch/missing = error).
- No frontmatter key for timeout: timeout stays fixed default with or without `-w`. `max_context_tokens` optional: set overrides compaction threshold, unset = config compaction default.

## Remove

- Delete the file: name leaves `[WORKERS]` at next prompt build; launches by that name then fail as missing definition.

## Depot

`skill-crud` Skill depot rules apply (catalog, search, adaptation, promotion). For workers:

- Candidates: `## Workers` section of the catalog.
- Before install: name not `Generalist`; strip or adjust personal `model`/`effort`; `skills`/`required_skills` resolvable; state adaptations.
- Install: copy `workers/<Domain>/<Name>.md` to `{APP_HOME}/workers/<Name>.md`; apply adaptations before first launch.
- After install: missing `skills` entry: install it from the depot (confirm with user). `required_skills`: installed, then loaded in the main session before a `worker` launch. Declined or unavailable: state which part is degraded.
- Secrets: never in definition files.
