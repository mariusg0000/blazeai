# Contract: read-only exec workers

## Goal
Every tool declares whether it is read-only, and an exec profile key `read_only: true` runs the worker with only read-only tools.

## Files
- `internal/tools/tools.go`, `internal/tools/tools_test.go`
- `internal/tools/append_note_tool.go`, `internal/tools/append_note_tool_test.go`
- `internal/tools/compact_tool.go`, `internal/tools/compact_tool_test.go`
- `internal/tools/fetch.go`, `internal/tools/fetch_test.go`
- `internal/tools/jobs_tool.go`, `internal/tools/jobs_tool_test.go`
- `internal/tools/read_file.go`, `internal/tools/read_file_test.go`
- `internal/tools/replace_block.go`, `internal/tools/replace_block_test.go`
- `internal/tools/search.go`, `internal/tools/search_test.go`
- `internal/tools/shell.go`, `internal/tools/shell_test.go`
- `internal/tools/skill_tools.go`, `internal/tools/skill_tools_test.go`
- `internal/tools/worker_tools.go`, `internal/tools/worker_tools_test.go`
- `internal/tools/write_file.go`, `internal/tools/write_file_test.go`
- `internal/runtime/agent_orchestration.go`, `internal/runtime/run_worker_test.go`, `internal/runtime/output_bound_test.go`
- `internal/headless/profile.go`, `internal/headless/profile_test.go`, `internal/headless/run.go`
- Any other `_test.go` file whose test type must implement the extended `tools.Tool` interface to compile (report each).

## Steps
1. `tools.Tool` gains a method `ReadOnly() bool`, documented: true when the tool never changes the workspace, never runs commands, and never controls other processes; writing the worker's own session notes or ending/compacting its own run counts as read-only.
2. Every tool implements it with exactly these values:

   | Tool name | ReadOnly |
   |---|---|
   | `read_file` | true |
   | `search` | true |
   | `fetch` | true |
   | `load_skill` | true |
   | `worker_done` | true |
   | `compact` | true |
   | `append_note` | true |
   | `shell` | false |
   | `write_file` | false |
   | `replace_block` | false |
   | `jobs` | false |
   | `worker` | false |

   Test doubles implementing `tools.Tool` return false.
3. In `internal/runtime/agent_orchestration.go`, extract the worker child tool-name selection now inline in `runChildCore` into `workerToolNames(all []tools.Tool, readOnly bool) []string`: same result as today when `readOnly` is false (excludes `worker` and `load_skill`, always includes `worker_done`); when true, additionally excludes every tool whose `ReadOnly()` is false. `runChildCore` uses it.
4. `WorkerRequest` gains `ReadOnly bool`; `RunWorker` passes it to the child (new field on `childParent`). The `worker` tool path always uses false; its behavior must not change.
5. Exec profiles accept an optional boolean key `read_only` (`null` = absent = false); wrong type is an error naming the file and key, like the other keys. `Settings` gains `ReadOnly bool`; `internal/headless/run.go` passes it as `WorkerRequest.ReadOnly`.
6. Doc comments per the project's WHAT/HOW convention for every changed type and function.

## Tests
1. Each tool's existing test file (`append_note_tool_test.go`, `compact_tool_test.go`, `fetch_test.go`, `jobs_tool_test.go`, `read_file_test.go`, `replace_block_test.go`, `search_test.go`, `shell_test.go`, `skill_tools_test.go`, `write_file_test.go`, and `worker_tools_test.go` for both `worker` and `worker_done`): one test asserting the tool's `ReadOnly()` value from the Step 2 table. 12 assertions in 11 files.
2. `run_worker_test.go`: `workerToolNames` with a list containing tools named `read_file`, `shell`, `write_file`, `worker`, `load_skill`, `append_note` (and no `worker_done`):
   - readOnly false → exactly `read_file`, `shell`, `write_file`, `append_note`, `worker_done` (order-insensitive);
   - readOnly true → exactly `read_file`, `append_note`, `worker_done`.
3. `profile_test.go`: `{"read_only": true}` → `Settings.ReadOnly` true; absent → false; `{"read_only": null}` → false; `{"read_only": "yes"}` → error naming the file and `read_only`.

Total: 12 + 2 + 4 = 18 required cases. Existing tests must keep passing.

## Do NOT
- Do not change tool names, parameters, descriptions (`prompts/tools/`), results, or execution behavior.
- Do not change the `worker` tool path or the main agent's tool set.
- Do not add other profile keys, flags, dependencies, or fallbacks; no unrelated refactors.
- No Git writes.

## Verify
Run from the working directory:

```sh
test -z "$(gofmt -l .)"
go vet ./...
go test -race ./internal/tools/ ./internal/runtime/ ./internal/headless/ .
go build -o /tmp/blazeai-bench3-$(basename "$PWD") .
```

Expected: no gofmt output; vet, tests, and build pass.

## Stop if
- A tool implementation exists that is not in the Step 2 table.
- Meeting a step requires editing a non-test file outside `Files`.
