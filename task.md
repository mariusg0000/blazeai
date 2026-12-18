# Exec profile rules
Status: active

## Request
Standard rules file per exec profile: `{APP_HOME}/profiles/<name>.md`, loaded
automatically by BlazeAI when present, similar to Claude's coder.md. Ensure
it never enters compaction.

## Scope
Done: optional `<name>.md` beside `<name>.json`, read once at exec start,
rendered into the worker system prompt (`[PROFILE RULES]` before
`[REQUEST]`) on every call, never stored in the session; empty or unreadable
file is an error. Then write `~/blazeai/profiles/coder.md` and deploy local.
Not done: profile folder layout, rules for `worker` tool children, changes to
the stdout report format.
Acceptance: `specs/runtime/exec.md` → "Profile rules".

## Decisions
- Flat `profiles/<name>.md`, not a profile folder: no storage format change.
- Read once at process start: resume is a new process, so it picks up edits.
- System prompt section, not task text: the system message is rebuilt every
  call and never summarized; the compaction payload keeps the cached prefix
  and its prompt forbids restating the system message.
- Heading lives in `prompts/worker.md` (templates own headings), empty when
  no rules, like `[PROJECT DIRECTIVES]` in the main prompt.
- Report format stays the runtime's `--- result ---` block.
- Executor for this plan: blz (`blz-background-coder`).

## Tasks
- [X] 1. Profile rules in exec — code, tests, specs `[X]` — delivered
  - [X] 1.1 Load `<name>.md` and render it in the worker prompt — this commit
- [ ] 2. Write `~/blazeai/profiles/coder.md`, deploy local, smoke run (depends on 1)

## Contracts
### 1.1 Load `<name>.md` and render it in the worker prompt
Goal: `blazeai exec -p <name>` loads optional `{APP_HOME}/profiles/<name>.md` and renders its trimmed content in the worker system prompt on every call, never in session data.
Files: internal/headless/profile.go, internal/headless/profile_test.go, internal/headless/run.go, internal/headless/run_test.go, internal/runtime/agent_orchestration.go, internal/runtime/run_worker_test.go, internal/prompt/prompt.go, internal/prompt/prompt_test.go, prompts/worker.md
Steps:
1. `internal/headless/profile.go`: `Settings` gains `Rules string`. In `LoadSettings`, when a profile is set and its JSON loaded, read `<appHome>/profiles/<name>.md`: not-exist → `Rules` empty; other read error → error naming the file; content empty after `strings.TrimSpace` → error `<path>: profile rules are empty`; else `Rules` = trimmed content. Without `-p` the `.md` is never read.
2. `internal/runtime/agent_orchestration.go`: `WorkerRequest` gains `Rules string`; carry it through `childParent` to the child builder (`child.Builder.Rules`). The `worker` tool path leaves it empty. It must not be added to the stored task (`task.md`) or any session message.
3. `internal/prompt/prompt.go`: `Builder` gains `Rules string` (document it in the field list); template value `PROFILE_RULES` = trimmed `b.Rules`, substituted verbatim without variable rescanning, like `REQUEST`.
4. `prompts/worker.md`: insert before the `[REQUEST]` line exactly:
```
[PROFILE RULES]

{PROFILE_RULES}

```
5. `internal/headless/run.go`: pass `req.Settings.Rules` to `WorkerRequest.Rules`.
6. Update WHAT/HOW doc comments of changed types/functions and the package header of `internal/headless` (profiles now `.json` plus optional `.md`).
Tests:
- profile_test: (a) `.json` + `.md` "  rule A\n" → `Rules` == "rule A"; (b) `.json` without `.md` → `Rules` empty, no error; (c) `.md` whitespace only → error containing the `.md` path and "profile rules are empty"; (d) `.md` is a directory → error containing its path; (e) no `-p` with a stray `.md` present → `Rules` empty.
- prompt_test: worker builder with `Rules: "rule {OS}"` → rendered prompt contains `[PROFILE RULES]\n\nrule {OS}` (no substitution) before `[REQUEST]`; with empty `Rules` the heading is present and its section empty.
- run_worker_test: `RunWorker` with `Rules: "RULE-X"` → the system message sent to the provider contains "RULE-X"; no session message and the stored `task.md` contain "RULE-X"; on resume with `Rules: "RULE-Y"` the system message contains "RULE-Y" and not "RULE-X".
- run_test: Execute passes settings rules to the worker request, if the existing harness exposes the request; otherwise state that it is covered by the tests above.
- Existing tests keep passing.
Do NOT: change the JSON profile keys or their validation; change stdout/stderr formats or exit codes; add rules to `worker` tool children; read the `.md` on every LLM call; add fallbacks.
Verify:
- `test -z "$(gofmt -l .)"`
- `go vet ./...`
- `go test -race ./internal/headless/... ./internal/prompt/... ./internal/runtime/... 2>&1 | tail -20`
- `go build -o /tmp/blazeai .`
Stop if: rules cannot reach the child builder without changing the `worker` tool's behavior; the compaction payload would need to differ from the baseline payload.

## Current
Task: 2
Subtask: none
Stage: implement
Coder session: none
Next action: write `~/blazeai/profiles/coder.md` (agreed content), deploy local, smoke run; then drop the prompt prefix from the global CLAUDE.md Executor section.

## Issues
- none
