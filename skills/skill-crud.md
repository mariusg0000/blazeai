# Skill CRUD

Create or modify skills only on explicit user request, never from a correction or inferred pattern; at most mention a recurring pattern in one sentence and wait.

Format:
- One folder per skill: `<name>/skill.md`, plain text; loader parses nothing, whole file = body returned by load_skill.
- Scripts: `<name>/scripts/`, referenced as `\{SKILL_DIR\}/scripts/<file>`; run via shell; Python via `\{APP_HOME\}/scripts/venv/bin/python`.
- Secrets (passwords, API keys): never ask in chat, never print. A shell call that references `$BLAZEAI_SECRET` makes the user type a value hidden (console only); it reaches only that process's environment, output shows `[secret]`. Use it to write the value into a 0600 file the script reads. Declined: ask the user.
- Variables: `\{APP_HOME\}`, `\{WORK_DIR\}`, `\{OS_INFO\}`, `\{SKILL_DIR\}` (skill folder; empty for builtins), `\{GLOBAL_SKILLS_DIR\}`, `\{PROJECT_SKILLS_DIR\}`.

Name: folder name = skill ID = only description in the prompt; must say what the skill covers.
- Max 4 lowercase keywords joined by hyphens (`my-network`, `wake-on-lan`); 1-2 exact keywords fine when unambiguous (`pdf`, `docx`).
- Keywords name domain, system, or task; no generic roles (`manager`, `helper`, `tool`) unless they are the domain. No underscores.
- Needs more than 4 keywords: narrow the skill.

Content: LLM-only text: English, telegraphic, short, procedural. Cover as needed: trigger (user's words, may stay in user's language), workflow (what to try first), pitfalls, reference data. No inventories, credentials, logs, changelogs. User-supplied text: rewrite to this style; keep every instruction, value, condition.

Location:
- Global `{GLOBAL_SKILLS_DIR}/<name>/skill.md`: reusable across projects; personal tools, preferences.
- Project `{PROJECT_SKILLS_DIR}/<name>/skill.md`: this codebase; build, deploy, conventions, project paths.
- Unsure: ask user. Never a flat `.md` in the skills root.
- Modify: read file first, then write full updated file.

Builtins `skill-crud`, `blazeai-help-config`, `user-info-crud`, `daemons-crud`, `telegram-bridge-crud`, `mcp-crud`: embedded in binary, immutable from disk; change in BlazeAI source, rebuild. Disk skill with a builtin name is ignored.

Related:
- BlazeAI config (providers, keys, models, roles, compaction, flags, console commands) → `blazeai-help-config`
- scheduled or headless tasks, daemons → `daemons-crud`
- Telegram bridge → `telegram-bridge-crud`
- MCP server as a skill → `mcp-crud`
- explicitly dictated personal facts or standing rules → `user-info-crud`
