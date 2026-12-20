# Skill CRUD

Create or modify skills only on explicit user request, never from a correction or inferred pattern; at most mention a recurring pattern in one sentence and wait.

Format:
- One folder per skill: `<name>/skill.md`, plain text; loader parses nothing, whole file = body returned by load_skill.
- Scripts: `<name>/scripts/`, referenced as `\{SKILL_DIR\}/scripts/<file>`; run via shell; Python via `\{APP_HOME\}/scripts/venv/bin/python`.
- Dependencies: needs another skill, external helper binary/tool, or MCP server not bundled in its folder → `## Dependency` section right after Trigger: one bullet per dependency, exact name first token + short role. Solo skill (incl. own `scripts/` only, copied with folder) → no section.
- Secrets (passwords, API keys): never ask in chat, never print. A shell call that references `$BLAZEAI_SECRET` makes the user type a value hidden (console only); it reaches only that process's environment, output shows `[secret]`. Use it to write the value into a 0600 file the script reads. Declined: ask the user.
- Variables: `\{APP_HOME\}` (data root), `\{WORK_DIR\}` (current project), `\{PROJECT_STORAGE_DIR\}` (Blaze storage for current project), `\{SKILL_DIR\}` (empty for builtins), `\{SESSION_DIR\}` (current session folder). Unknown placeholders stay literal.
- Session-only files: `\{SESSION_DIR\}/<skill>/`; deliverables in `\{WORK_DIR\}`, reusable scripts in `\{APP_HOME\}/scripts/tasks/`.

Name: folder name = skill ID = only description in the prompt; must say what the skill covers.
- Max 4 lowercase keywords joined by hyphens (`my-network`, `wake-on-lan`); 1-2 exact keywords fine when unambiguous (`pdf`, `docx`).
- Keywords name domain, system, or task; no generic roles (`manager`, `helper`, `tool`) unless they are the domain. No underscores.
- Needs more than 4 keywords: narrow the skill.

Content: LLM-only text: English, telegraphic, short, procedural. Cover as needed: trigger (user's words, may stay in user's language), workflow (what to try first), pitfalls, reference data. No inventories, credentials, logs, changelogs. User-supplied text: rewrite to this style; keep every instruction, value, condition.

Location:
- Global `{APP_HOME}/skills/<name>/skill.md`: reusable across projects; personal tools, preferences.
- Project `{PROJECT_STORAGE_DIR}/skills/<name>/skill.md`: this codebase; build, deploy, conventions, project paths.
- Unsure: ask user. Never a flat `.md` in the skills root.
- Modify: read file first, then write full updated file.

Builtins `skill-crud`, `blazeai-help-config`, `user-info-crud`, `daemons-crud`, `telegram-bridge-crud`, `mcp-crud`: embedded in binary, immutable from disk; change in BlazeAI source, rebuild. Disk skill with a builtin name is ignored.

Related:
- BlazeAI config (providers, keys, models, roles, compaction, flags, console commands) → `blazeai-help-config`
- scheduled or headless tasks, daemons → `daemons-crud`
- Telegram bridge → `telegram-bridge-crud`
- MCP server as a skill → `mcp-crud`
- explicitly dictated personal facts or standing rules → `user-info-crud`

## Skill depot

- Depot: `https://github.com/mariusg0000/blazeai-skill-depot`; this section sole depot source in Blaze. Catalog `catalog.md` in repo root: one line/skill `name | description | keywords`; skills at `<name>/skill.md` (+ optional `<name>/scripts/`). Catalog URL `{SKILL_CATALOG_URL}` from settings key `skill_catalog_url` (default this depot).
- Trigger only: explicit user request new/find/install skill. Never startup; no auto-update/polling.
- Search first, directly in remote catalog by shell term(s), OR semantics (e.g. `curl -fsSL {SKILL_CATALOG_URL} | rg -i 'term1|term2'`): 1–3 English request terms (+ English synonyms only). No local catalog copy/clone for search (no stale versions/overwrites). Shortlist = candidate names+descriptions only; read full skill only chosen ones.
- Depot = inspiration source, never refusal gate: no/weak match, candidate rejected by user, or user asks adapt/combine/from-scratch → create/adapt locally freely; never refuse/block request because depot lacks match. Search unavailable/fails/dead URL → say so, continue locally per user choice.
- Before install/use: compatibility check (Blaze placeholders only, available tools, portable paths `{SKILL_DIR}` for scripts, no secrets/personal paths/machine values); state adaptations. Never execute depot scripts during search; inspect candidate scripts before running.
- Install only per user choice: ask scope each time (global `{APP_HOME}/skills/<name>/` or project `{PROJECT_STORAGE_DIR}/skills/<name>/`); copy chosen folder intact incl. `scripts/` (search downloads nothing; installation copies).
- After install: dependency check — installed `skill.md` `## Dependency` (when present) lists required skills, external helpers, MCP servers. Missing skill → install from depot at same scope (confirm with user) before use; missing helper/server → offer setup/install or check presence. Declined or unavailable → state which part is degraded.
- Never push/PR/promote local/personalized skill to depot without separate explicit approval; depot additions: sanitized generic compressed variants (README criteria). Secrets never in skill files; first-use setup in installed skill handles user values/env separately.
