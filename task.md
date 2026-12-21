# Named worker definitions

## Request
Named worker definitions in `{APP_HOME}/workers/<name>.md` (frontmatter + prompt body) replacing `blazeai exec` profiles, with a `required_skills` launch gate against the delegating main session: at launch, check whether the delegating main session has the required skills loaded in context; if not, clear error with a load recommendation.

## Decisions
- `name` optional: ad-hoc workers without `name` unchanged.
- Old profiles abandoned: `exec -p` reads worker definitions; `profiles/*.json` + `*.md` no longer read.
- Definition skills ∪ call skills (`skills` param / `-skill` flags).
- Definition body replaces only the rules section of the standard worker prompt (`{PROFILE_RULES}` substitution); variables in the body are substituted.
- Definition reread on every launch and resume.
- No mandatory frontmatter keys: unset `model`/`effort` inherit snapshot values, unset `max_turns` uses config default.
- Validate only the selected definition, at launch, before session creation; available names listed in the main prompt `[WORKERS]` section.
- `required_skills` gate applies only to `worker`-tool launches; `exec` skips it (no delegating session).
- Gate error literal (tool adds `error: ` prefix): `worker "<name>" requires skills not loaded in this session: ...; load them with load_skill first`. No session folder or job is created on this error.
- Execution workflow: `coding-refactor-fix-implement-software` stays in the main session only, never passed to workers. Code workers: `Coder` (coding-style rules in its body only, never passed/loaded as a skill); specs-only steps only `specs-crud`. Every worker contract has six sections (Goal, Files, Steps, Tests, Verify, Stop if). `task.md` first, specs design recorded as planned sections, base commit (`task.md` + specs only), compact, then tasks in order, each reviewed vs diff, findings back to the same worker session (max 3 rounds), commit code + `task.md`, specs rewritten `[X]`/`[~]`, compact.
- Pre-existing uncommitted daemon-retention changes (`internal/daemons/run.go`, `internal/daemons/run_test.go`, `specs/daemons/daemons.md`) are unrelated: never discard, stash, or include in feature commits.

## Tasks
### [X] 1. Restart setup per coding workflow (no code changes)
- Scope: this `task.md`; planned sections in `specs/runtime/worker.md`, `specs/runtime/exec.md`, `specs/prompts/prompts.md`; index marks in `specs/specs.md`. Out: code, daemon changes.
- Acceptance: tasks 2-6 unchecked and detailed enough to write contracts after compaction without discussion; planned sections describe desired behavior only; affected index entries marked `[~]`; base commit contains only `task.md` + the three spec files + `specs/specs.md`; daemon changes untouched.
- Specs: themselves.

### [X] 2. Worker definition loader package (depends on 1)
- Scope: new `internal/workerdef/workerdef.go`, `internal/workerdef/workerdef_test.go` only. Out: runtime, prompt, headless wiring.
- API: `Definition{Name, Path, Model, Effort string; MaxTurns *int; Skills, RequiredSkills []string; Body string}`, `ValidName` (`^[A-Za-z0-9_-]+$`), `Dir(appHome)`, `Load(appHome, name)`, `Parse(name, content)`, `List(appHome)`, `(Definition).Check(cfg, effectiveModel)`.
- Format: optional `---` frontmatter; keys only `model`, `effort`, `max_turns`, `skills`, `required_skills`; unknown/duplicate/malformed/missing-close = error; `max_turns` positive int; lists comma-separated, trimmed, deduped, empty entries dropped; empty scalar/list = unset; CRLF normalized; no frontmatter = body-only; empty body allowed; body trimmed. `List`: missing dir → `nil, nil`; only regular files with valid-name `.md`, sorted. `Check`: set `model` != effective model = error; set `effort` must be in the effective adapter's `ReasoningLevels`.
- Acceptance: table tests over `Parse`/`ValidName`/`List`/`Check` for every rule above, including: no frontmatter → body only, all fields unset; frontmatter without closing `---` → error; unknown and duplicate keys → errors naming key; `max_turns` 0/negative/non-numeric → error; list parsing trims/dedupes/drops empties; empty scalar/list = unset; CRLF input parses as LF; `List` on missing dir → `nil, nil`, skips invalid names, non-`.md`, directories, subfolders; `Check` rejects model mismatch and effort outside `ReasoningLevels`, accepts unset model/effort.
- Specs: `specs/runtime/worker.md` planned "Named worker definitions".

### [X] 3. Runtime launch integration (depends on 2) — `worker` name launch, inheritance, union skills, and required_skills gate delivered and verified
- Scope: `internal/tools/worker_tools.go` (+test), `internal/runtime/agent_orchestration.go`, `internal/runtime/jobs.go`, new `internal/runtime/worker_definition.go` (+tests). Out: exec, prompt builder.
- `WorkerArgs` gains `Name string \`json:"name,omitempty"\`` + schema property. Load definition in `runChildCore` before session open, reread on every launch/resume (foreground and the background goroutine); validate via `Check` before session creation (errors undecorated like `unknownSkillError`, new typed error acceptable; tool result is exactly `error: ` + message). appHome via `platform.AppHome()` at load time.
- Inheritance: `def.Model` overrides snapshot model; `def.Effort` overrides snapshot reasoning; `def.Model` set + effort unset → reasoning `""` (model default); model unset → keep snapshot reasoning; `def.MaxTurns` overrides, else `parent.workerMaxTurns` (from `cfg.WorkerMaxTurns`).
- Skills: incoming = union(definition skills, call skills), passed through existing `resolveWorkerSkills`/`persistWorkerSkills`.
- `required_skills` gate (`worker` tool only): resolve each required name (unknown = `unknownSkillError`-style error, no session/job); loaded set = `rebuildSkillSuggestState(session.Messages, discovered).loaded` snapshotted into `childParent.loadedSkills` at `childParent()` (`childParent` gains `loadedSkills map[string]bool`); missing → approved literal above, no session folder or job. Background: `startBackgroundCall` pre-loads definition + gate + union-skill resolution synchronously before registering the job (error = no job/folder); the job still rereads the definition.
- Acceptance: no `name` → behavior identical to before; invalid/missing definition → error before any session folder; each inheritance combination above (model/effort/max_turns set and unset, model-set-effort-unset → `""`); union skills persisted, deduped by resolved id, resume appends only new; gate passes when all required skills loaded (including via resume epoch after compaction rebuild), fails with the exact literal listing the missing names when not, unknown required name → unknown-skill error; background with gate failure creates no job, background success rereads a definition changed between registration and run; field changes reload on resume.
- Specs: `specs/runtime/worker.md` planned "Named worker definitions" + "Required skills gate".

### [X] 4. Main prompt + tool description + rules rendering (depends on 2; after 3) — `[WORKERS]` list, rules variable expansion, and `name` tool docs delivered and verified
- Scope: `prompts/sysprompt.md`, `internal/prompt/prompt.go` (+test), `prompts/tools/worker.md`. Out: loader logic, exec.
- sysprompt: `{WORKERS_AVAILABLE}` placeholder after the skills block; builder `buildWorkersSection()` via `workerdef.List(platform.AppHome())`, value `"[WORKERS]\n\n- <name>\n..."` or `""` when dir missing/empty; non-worker (main) mode only.
- Worker rules: in `BuildRuntimePart`'s worker branch, render `b.Rules` through `injectTemplateVariables` with `HOST_HELPERS_AVAILABLE` as extra before insertion, so variables in a definition body expand; keep `{PROFILE_RULES}` placeholder and `[PROFILE RULES]` heading; update `TestBuildRuntimePartWorkerProfileRules` semantics from verbatim to variable-expanded.
- `prompts/tools/worker.md`: document the `name` parameter (definition file, optional, union/gate/inheritance in one line each).
- Acceptance: main prompt with definitions lists exactly the valid sorted names, with none the section is absent (no `[WORKERS]` heading residue); worker prompt never carries `[WORKERS]`; a `{HOST_HELPERS_AVAILABLE}` (and a built-in such as `{APP_HOME}`) inside definition rules expands in the child prompt; unknown placeholders in rules stay unchanged; tool description documents `name`.
- Specs: `specs/prompts/prompts.md` planned "Workers list in main prompt"; `specs/runtime/worker.md` planned "Named worker definitions" (body rendering).

### [X] 5. `blazeai exec` on definitions (depends on 2) — `exec -p` loads worker definitions, JSON profiles abandoned, delivered and verified
- Scope: `internal/headless/profile.go` → definition settings (rename/replace; drop `profileFile`/`readProfile` JSON incl. `timeout`/`max_context_tokens` keys), `internal/headless/run.go`, `args.go` help text, tests in same package; `main.go` wiring only if `Args` fields are renamed. Out: workerdef internals, runtime gate.
- `-p <name>` loads `workers/<name>.md` via `workerdef.Load`. Defaults: model `worker_model` else `default_model`; reasoning `worker_reasoning` else `""`; `MaxTurns` = `cfg.WorkerMaxTurns`; timeout 20m; max context = config default. Definition overrides with the task-3 inheritance rule (model set + effort unset → `""`). `Settings` gains `Skills` (= definition skills) and `Rules` = raw definition body. `Evaluate` unions `Settings.Skills` + `Args.Skills`. `required_skills` ignored (no delegating session). Missing/invalid definition = exit 1 before session creation. Old `profiles/` files ignored, never read.
- Acceptance: no `-p` → defaults as today (`worker_model`/`default_model`, `worker_reasoning`/`""`); `-p` with each field set/unset → inheritance matrix as task 3; unknown frontmatter key (incl. legacy `timeout`, `max_context_tokens`, `reasoning`) → exit 1 naming file/key, no session created; `-skill` + definition skills union order/dedupe as `worker`; `required_skills` in definition does not block exec; body reaches child as rules; `-p` naming a missing definition → exit 1; files under `profiles/` have no effect.
- Specs: `specs/runtime/exec.md` planned "Worker definitions replace profiles".

### [X] 6. Final review and specs delivered state (depends on 3, 4, 5) — full feature diff reviewed, delivered sections [X], CLAUDE.md orientation updated (local, gitignored)
- Scope: review of the full feature diff vs request/specs; `specs/runtime/worker.md`, `specs/runtime/exec.md`, `specs/prompts/prompts.md`, `specs/specs.md` index; `CLAUDE.md` only if orientation text (profiles in the headless entry) is affected. Out: new behavior.
- Acceptance: every finding from per-task reviews resolved or reported to the user; delivered sections rewritten `[X]` (fully delivered + verified) or `[~]` with remaining part explicitly `[ ]`; superseded profile sections in exec spec deleted, conflicting `[X]` lines in worker spec ("no definition files") revised, `Sources:` on every `[X]`; index marks match document state, entry keywords still exactly ten; no canceled/superseded content left in `specs/`; this `task.md` fully checked.
- Specs: themselves.
