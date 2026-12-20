# User Info CRUD

Maintain `{APP_HOME}/user/user-info.md`; injected into every main prompt.

Format: exactly two sections, in order, each opened by marker line; nothing before `[USER INFO]`:

[USER INFO]
key: value

[USER RULES]
one rule per line

- `[USER INFO]`: short `key: value` lines: identity, addressing, tone, sex, birth date (age derived from it), other entries user asks to keep.
- `[USER RULES]`: mandatory standing rules; one imperative sentence per line (e.g. `Back up before deleting anything.`).
- Write English, telegraphic; keep every fact, condition, exact value (names, addresses, numbers) unchanged. Show/review: present in user's language.

When to write:
- Only content user explicitly dictates or approves in this conversation; never implicit candidates or inferences.
- Never store credentials/secrets (passwords, API keys, tokens, private keys, recovery codes), even on request.
- Sensitive personal data: only when explicitly dictated.
- Ambiguous fact/key/rule/operation: ask one focused question.
- Claim saved only after write succeeds; surface tool errors.

Operations (read_file, write_file, replace_block; absolute `{APP_HOME}` path):
- Read file first when exists. Create file only for request saving first entry, with both markers.
- Same key: replace value. Same rule: replace, never duplicate. "Forget": remove only matching entry; both markers stay even if section empty.
- Keep unrelated lines unchanged; never reorder sections.
- Extremely concise: keys, one-line rules only; no inventories, logs, prose.
- Project/codebase facts: suggest `AGENTS.md` or `specs/` instead; explicit instruction to store here overrides.

Related:
- BlazeAI config (providers, keys, models, default model, compaction, flags, console commands) → `blazeai-help-config`
- scheduled/headless tasks, daemons → `daemons-crud`
- disk skills → `skill-crud`
- Telegram bridge → `telegram-bridge-crud`
