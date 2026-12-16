# User info

WHAT: One optional file, `{APP_HOME}/user/user-info.md`, holds personal facts and mandatory user rules, injected into the main prompt.
HOW: Content is classified by kind (facts vs mandatory rules) and split at render time into `[USER INFORMATION]` and `[USER RULES]`, preserving the precedence between data and subordinate directives. The model never saves anything on its own initiative.

## Scope
The user-info file, its injection into the main prompt, and the builtin skill that maintains it.

## Requirements

### [X] File format and injection
Markers `[USER INFO]` (short `key: value` personal data such as name, addressing, tone, sex, birth date; same-key replacement) and `[USER RULES]` (mandatory rules, one imperative sentence per line). Main prompt only; a missing or empty file omits the sections. Content is extremely concise, no numeric caps, written in telegraphic English with exact values unchanged and shown to the user in their language.
Rationale: one file split by content kind keeps the injected text small and data separate from directives.
Sources: `internal/prompt/prompt.go`

### [X] `user-info-crud` builtin skill
Maintains the file: writes only content the user explicitly dictates or approves (no implicit saves or deductions); credentials and secrets are never stored, sensitive data only when dictated; lazy creation with both markers; read before mutation; conflict replacement plus de-duplication; "forget" removes only the matching entry; project facts belong in project files instead.
Rationale: the user decides what persists.
Sources: `skills/user-info-crud.md`
