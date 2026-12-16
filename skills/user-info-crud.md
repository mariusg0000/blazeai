# User Info CRUD

Maintains `{APP_HOME}/user/user-info.md`, injected into every main prompt.

Format: exactly two sections, in this order, each opened by its marker line; nothing before `[USER INFO]`:

[USER INFO]
key: value

[USER RULES]
one rule per line

- `[USER INFO]`: short `key: value` lines: identity, addressing, tone, sex, birth date (age derived from it), other entries the user asks to keep.
- `[USER RULES]`: mandatory standing rules; one imperative sentence per line (e.g. `Back up before deleting anything.`).
- Write English, telegraphic; keep every fact, condition, and exact value (names, addresses, numbers) unchanged. Show or review: present in the user's language.

When to write:
- Only content the user explicitly dictates or approves in this conversation; never implicit candidates or inferences.
- Never store credentials or secrets (passwords, API keys, tokens, private keys, recovery codes), even on request.
- Sensitive personal data only when explicitly dictated.
- Ambiguous fact, key, rule, or operation: ask one focused question.
- Claim saved only after the write succeeds; surface tool errors.

Operations (read_file, write_file, replace_block; absolute `{APP_HOME}` path):
- Read the file first when it exists. Create it only for the triggering request, with both markers, when saving the first entry.
- Same key: replace value. Same rule: replace, never duplicate. "Forget" removes only the matching entry; both markers stay even if a section is empty.
- Keep unrelated lines unchanged; never reorder sections.
- Extremely concise: keys and one-line rules only; no inventories, logs, prose.
- Project or codebase facts: suggest `AGENTS.md` or `specs/` instead; an explicit instruction to store them here overrides.

Related:
- BlazeAI config (providers, keys, models, roles, compaction, flags, console commands) → `blazeai-help-config`
- scheduled or headless tasks, daemons → `daemons-crud`
- disk skills → `skill-crud`
- Telegram bridge → `telegram-bridge-crud`
