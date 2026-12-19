# Worker skills

## Request
Worker has no skill access but may need skills. Tool `worker` gets new param `skills` (string array): delegator names needed skills. Skill bodies injected at session start, after system prompt, before summary; survive compaction. Also for `blazeai exec`.

## Decisions
- Skill bodies rendered in worker system prompt, new section `[SKILLS]` in `prompts/worker.md`: system prompt never compacted, stable for prompt cache; no compaction code change.
- Worker session stores only resolved skill ids; bodies rendered every LLM call via `Builder.RenderSkillBody` (prompt rebuilt from disk, nothing cached).
- No skills → no `[SKILLS]` section (no heading).
- Validation before run: unknown name → tool returns clear error naming the skill so main can fix; new worker session not created. Exec: same error, exit 1.
- Stored skill missing at a later call → error stops worker (no fallback).
- Resume: `skills` absent → stored set unchanged; same names → no change; new names → appended to stored set (order: first-seen, deduplicated by resolved id).
- Worker keeps no `load_skill` tool and no `[SKILLS]` name list.
- Exec: repeatable flag `-skill <name>`, same semantics as tool param (per run, merge on `-session` resume). No profile key.

## Tasks
### [X] 1. Worker tool `skills` param — skills rendered in worker system prompt
- Scope: `internal/tools/worker_tools.go` (WorkerArgs.Skills, schema, FormatArgs unchanged unless needed), `prompts/tools/worker.md`, `prompts/worker.md`, `internal/runtime/agent_orchestration.go` (childCall, runChildCore, WorkerRequest.Skills field added but exec wiring in task 2), `internal/prompt/prompt.go` (worker `[SKILLS]` section), worker session persistence file in worker folder, tests. Out: `internal/headless`, compaction code.
- Tool description literal (`prompts/tools/worker.md`):
  ```
  ## skills (array, optional)
  Skill names from [SKILLS] the worker needs; only those. Resume: adds new ones.
  ```
- Persistence: worker folder file `skills`, one resolved skill id per line; absent = none. Written only when set changes.
- Errors (literal): unknown name → `unknown skill "<name>"; use a name from [SKILLS]`; stored skill gone at render → `skill "<id>" of this worker no longer exists`.
- Acceptance:
  - new worker with `skills:["a"]` → system prompt contains `[SKILLS]` section with rendered body of `a` ({SKILL_DIR} etc. expanded); `skills` file lists `a`.
  - no skills → no `[SKILLS]` heading in worker prompt; no `skills` file.
  - unknown name → tool result is the literal error; no worker session folder created; for resume, stored file unchanged.
  - resume with skills absent → unchanged; same names → file unchanged; `["a","b"]` on stored `a` → `a`,`b`.
  - after compaction, skill body still in system prompt (system prompt built from stored ids).
  - stored skill deleted → next worker LLM call fails with literal error.
  - schema test updated with `skills` array of strings; main tool `worker` invalid type (non-array) rejected by JSON decode error as today.
  - project and builtin skills resolve like `load_skill` (`skills.Resolve`).
- Specs: specs/runtime/worker.md (Worker skills), specs/prompts/skills.md (Skills for worker children).

### [X] 2. Exec `-skill` flag — skills passed to exec worker runs
- Scope: `internal/headless/args.go`, `internal/headless/run.go`, tests; pass names to `runtime.WorkerRequest.Skills`. Out: profiles.
- Acceptance:
  - `blazeai exec -skill a -skill b "task"` → worker prompt has both bodies; session `skills` file lists them.
  - `-session <id> -skill c` → appended; no `-skill` on resume → unchanged.
  - unknown skill → stderr error with the literal message from task 1, exit 1, no session created on new run.
  - usage/help text of exec lists `-skill` (if exec has usage text).
- Specs: specs/runtime/exec.md (Exec skills).
