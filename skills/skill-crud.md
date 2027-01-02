# Skill CRUD

Create, modify, find, or install only on explicit user request; a recurring pattern: mention it in one sentence at most.

New skill: first search the depot (Skill depot), before any question or creation; one generic request word is enough.

Format:
- One folder/skill: `<name>/skill.md`, plain text; loader parses nothing, whole file = body returned by load_skill.
- Scripts: `<name>/scripts/`; reference `\{SKILL_DIR\}/scripts/<file>`; run via shell. Python via `\{APP_HOME\}/scripts/venv/bin/python`.
- Related skills: references another skill → `## Related skills — load before use` section immediately after title: one bullet/skill, exact name only; only some steps need them → heading `## Related skills — load when a step names it`. Solo skill (incl. own `scripts/` only, copied with folder) → no section.
- Related workers: references/delegates to a named worker → `## Related workers — check if exists` section immediately after title (after Related skills section when both present): one bullet/worker, exact name only. Worker definition = `\{APP_HOME\}/workers/<Name>.md`; builtin `Generalist` never listed (reserved name, no definition file). Solo skill (no named worker) → no section.
- Worker specialization: domain skill (delegated to workers, or references other skills) → propose to user: related-skills section + delegation rule in text (related skills passed via `worker` `skills` per domain; named worker in text → also related-workers section). Add only on acceptance.
- Secrets (passwords, API keys): never ask in chat, never print. Shell call referencing `$BLAZEAI_SECRET` → user types value hidden (console only), reaching only that process environment; output shows `[secret]`. Use to write value into 0600 file script reads. Declined: ask the user.
- Variables: `\{APP_HOME\}` data root; `\{WORK_DIR\}` current project; `\{PROJECT_STORAGE_DIR\}` Blaze storage for current project; `\{SKILL_DIR\}` empty for builtins; `\{SESSION_DIR\}` current session folder. Unknown placeholders stay literal.
- Session-only files: `\{SESSION_DIR\}/<skill>/`; deliverables in `\{WORK_DIR\}`; reusable scripts in `\{APP_HOME\}/scripts/tasks/`.

Name: folder name = skill ID = only description in prompt; must say what skill covers.
- Detection: runtime compares every name keyword with every word of user messages, assistant text, tool-call `purpose` (English). Match: one starts with the other, both at least 3 letters, case, diacritics, doubled letters ignored. Match → `[skill suggestion: <name> - load if appropriate]` on the last message, once per skill until compaction. Endings `-crud`, `-connector` are not compared.
- Keywords: domain, system, task words the user types in such requests, in the user's language; add the English word when it starts differently. Shortest unambiguous form, singular: `account` matches `accounts`, `accounting`; `accounting` misses `accounts`.
- Exclude words frequent in unrelated requests (`file`, `server`, `info`) and generic roles (`manager`, `helper`, `tool`) unless domain. Ending `-connector`: only per `connector-crud`.
- Max 5 lowercase hyphen-joined keywords, no underscores; 1-2 exact keywords fine if unambiguous (`pdf`, `docx`). Needs more: narrow skill.
- Before proposing a name: write 3 requests the user would type for this skill; each must contain a matching word, else change keywords.

Content: LLM-only text: English, telegraphic, imperative. Start with instructions or data: the name already served as description and trigger; no trigger, "when to use", purpose, or introduction text. Cover: workflow (what to try first), pitfalls, reference data. Keep a line only if removing it changes behavior; one general rule instead of several small ones; positive form, negation only for hard prohibitions; verifiable conditions. No inventories, credentials, logs, changelogs. User-supplied text: rewrite to this style; keep every instruction, value, condition.

Model stages: define entry, exact favorite ID, exit, and next stage or `user`. Call `model_change` alone before entering; wait for success. On failure, stop, list favorites, ask for a replacement, then resume the same stage. Edit permanent choices only with authorization; reload and follow the latest skill.

Location:
- Global `{APP_HOME}/skills/<name>/skill.md`: reusable across projects; personal tools/preferences.
- Project `{PROJECT_STORAGE_DIR}/skills/<name>/skill.md`: this codebase; build/deploy/conventions/project paths.
- Unsure: ask user. Never flat `.md` in skills root.
- Modify: read file first, then write full updated file.

Builtins (`skill-crud`, `blazeai-help-config`, `user-info-crud`, `daemons-crud`, `telegram-bridge-crud`, `mcp-crud`, `connector-crud`, `workers-crud`): embedded in binary, immutable from disk; change BlazeAI source, rebuild. Disk skill with builtin name ignored.

## Skill depot

- Depot: `https://github.com/mariusg0000/blazeai-skill-depot`; sole depot source in Blaze: this section. Catalog `catalog.md` repo root: `## Skills` and `## Workers` sections, each grouped by `### <Domain>/` subsections; one line/item `name | description | keywords` (name = skill folder / worker file basename). Skills `skills/<Domain>/<name>/skill.md` (+ optional `<name>/scripts/`); workers `workers/<Domain>/<Name>.md`. Catalog URL `{SKILL_CATALOG_URL}` from settings key `skill_catalog_url` (default this depot).
- Search first, directly in remote catalog by shell term(s), OR semantics (e.g. `curl -fsSL {SKILL_CATALOG_URL} | rg -i 'term1|term2'`): 1–5 English request terms (+ English synonyms only). Search the remote catalog only, no local copy or clone. Shortlist = candidate names+descriptions only (either section); read full chosen item only.
- Depot = inspiration source, never refusal gate: no/weak match, candidate rejected by user, or user asks adapt/combine/from-scratch → create/adapt locally freely. Search unavailable/fails/dead URL → say so; continue locally per user choice.
- Before install/use: check compatibility vs local config (Format rules: placeholders/variables, available tools, portable `{SKILL_DIR}` script paths, venv Python, secret handling, no personal paths/machine values); adapt installed copy to local config; state adaptations. Adaptation impossible/unsafe → do not install/use; report why. Never execute depot scripts during search; inspect candidate scripts before running.
- Install only per user choice: ask scope each time (global `{APP_HOME}/skills/<name>/` or project `{PROJECT_STORAGE_DIR}/skills/<name>/`); copy chosen `skills/<Domain>/<name>/` folder incl. `scripts/`, flattened across domains (search downloads nothing; installation copies); worker: copy `workers/<Domain>/<Name>.md` flattened to `{APP_HOME}/workers/<Name>.md` (app-home only); apply adaptations to installed copy before first use. Keep the depot name when importing/adapting a depot skill or worker, unless the user explicitly requests a rename or the name conflicts locally; renaming breaks references (e.g. `required_skills`, related-skills/workers sections).
- After install: related-skills check — installed `skill.md` `## Related skills — …` (when present) lists required skills. Missing skill → install from depot at same scope (confirm with user) before use. Declined or unavailable → state which part degraded.
- After install: related-workers check — installed `skill.md` `## Related workers — check if exists` (when present) lists named workers the skill delegates to (definitions `{APP_HOME}/workers/<Name>.md`). Missing definition → install flattened from depot `workers/<Domain>/<Name>.md` (confirm with user) before delegating to that worker. Declined or unavailable → state degradation (delegate to `Generalist` or execute directly).
- Never push/PR/promote local/personalized skill to depot without separate explicit approval; depot additions: sanitized generic compressed variants (README criteria; workers: never `Generalist.md`, no personal `model`/`effort` pinned). Secrets: never in skill files. First-use setup in installed skill handles user values/env separately.
