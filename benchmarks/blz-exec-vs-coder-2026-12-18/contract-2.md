# Contract: `blazeai exec -list`

## Goal
`blazeai exec -list` prints the exec sessions under `{APP_HOME}/exec/workers`, newest first, with their time, state, and task summary, and exits 0.

## Files
- `internal/headless/args.go`
- `internal/headless/args_test.go`
- `internal/headless/retention.go`
- `internal/headless/list.go` (new)
- `internal/headless/list_test.go` (new)
- `main.go`

## Steps
1. `Parse` accepts a boolean flag `-list`, exposed as `Args.List`. `-list` combined with `-session` or with any positional argument is a `Parse` error with exactly this message:

   ```text
   -list takes no prompt and no -session
   ```

2. Session ranking is shared: `PruneSessions` and the list use one function that reads the session folders under a root and orders them newest first by `session.json` modification time, folders without `session.json` last (stable among themselves in directory-read order). Retention behavior must not change.
3. In new `internal/headless/list.go`, add `ListSessions(root string, w io.Writer) error` that writes one line per session folder, in the shared order:

   ```text
   <id>  <time>  <state>  <task>
   ```

   - `<id>`: folder name.
   - `<time>`: `session.json` mtime in local time, Go layout `2006-01-02 15:04`; `-` when `session.json` is missing.
   - `<state>`: `running` when the folder's `run.lock` is held by another holder (non-blocking try-lock fails), else `idle`. A lock taken only to probe must be released before returning.
   - `<task>`: the first non-empty line of the folder's `task.md`, trimmed; longer than 80 runes → its first 79 runes followed by `…`; `-` when `task.md` is missing or has no non-empty line.
   - Fields separated by exactly two spaces; no header; no padding.
   - Missing root: writes nothing, returns nil. Any other read or stat error: returned, naming the session.
4. In `main.go` `runExec`: when `parsed.List` is set, resolve the app home with `platform.AppHome()` and call `headless.ListSessions` on `{APP_HOME}/exec/workers` writing to stdout; return 0 on success, `execFail(err)` on error. It runs before `platform.Bootstrap`, the MCP client install, config load, and prompt reading; nothing is created on disk.
5. Doc comments per the project's WHAT/HOW convention; new file opens with a short header.

## Tests
`internal/headless/args_test.go`, 3 cases:
1. `Parse([]string{"-list"})` → no error, `List` true.
2. `Parse([]string{"-list", "x"})` → error with the exact message from Step 1.
3. `Parse([]string{"-list", "-session", "abc"})` → error with the exact message from Step 1.

`internal/headless/list_test.go`, 6 cases (temp dir as root; set mtimes with `os.Chtimes`; expected output as literal strings built with the expected time text):
4. Three sessions with different `session.json` mtimes → lines newest first, exact line text.
5. A folder without `session.json` → listed last with time `-`.
6. A session whose `run.lock` is held by a `flock` in the test → `running`; the others `idle`; after `ListSessions` the test's lock is still held and a session listed `idle` can be locked by the test (probe lock released).
7. `task.md` missing, and `task.md` with only blank lines → task `-`; `task.md` starting with blank lines then `  fix it  ` → `fix it`.
8. A first line of 100 runes including multi-byte runes → 79 runes + `…`; exactly 80 runes → unchanged.
9. Missing root → no output, nil error.

Existing tests (including the retention tests in `run_test.go`) must keep passing.

## Do NOT
- Do not change `run.go`, `profile.go`, or the runtime; do not change retention results (`maxRetainedSessions`, ranking, lock skip).
- Do not change behavior of non-`-list` exec runs: flags, error texts, exit codes, output.
- Do not create, modify, or delete anything on disk when listing.
- Do not add dependencies (use the existing `github.com/gofrs/flock`), flags other than `-list`, or fallbacks; no unrelated refactors.
- No Git writes.

## Verify
Run from the working directory:

```sh
test -z "$(gofmt -l .)"
go vet ./...
go test -race ./internal/headless/ .
go build -o /tmp/blazeai-bench2-$(basename "$PWD") .
/tmp/blazeai-bench2-$(basename "$PWD") exec -list | head -5; echo "exit=${PIPESTATUS[0]}"
/tmp/blazeai-bench2-$(basename "$PWD") exec -list x; echo "exit=$?"
```

Expected: no gofmt output; vet and tests pass; `exec -list` prints session lines in the Step 3 format and `exit=0`; `exec -list x` prints `error: -list takes no prompt and no -session` and `exit=1`.

## Stop if
- Sharing the ranking would change retention behavior.
- Meeting a step requires editing a file outside `Files`.
