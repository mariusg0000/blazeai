# Contract: `blazeai exec` help and usage hints

## Goal
`blazeai exec -h` / `-help` prints the exec usage text on stdout and exits 0; argument errors end with a hint pointing to it.

## Files
- `internal/headless/args.go`
- `internal/headless/args_test.go`
- `main.go`

## Steps
1. In `internal/headless/args.go`, add an exported string constant `Usage` whose value is exactly the text below (it ends with one newline after the last line):

   ```text
   Usage: blazeai exec [-p <profile>] [-session <id>] [-dir <path>] [<prompt>]

   Runs one worker task and prints its result. The prompt is the single
   argument, or stdin when no argument is given.

   Flags:
     -p <profile>     load {APP_HOME}/profiles/<profile>.json
     -session <id>    resume an existing exec session
     -dir <path>      working directory (default: current directory)
     -h, -help        show this help

   Profile keys (all optional; a missing key uses the configured default):
     model, reasoning, max_context_tokens, timeout, max_turns

   Output: progress on stderr, "--- result ---" block on stdout.
   Exit codes: 0 done, 3 followup, 1 error.
   ```

2. `Parse` must return an error for which `errors.Is(err, flag.ErrHelp)` is true when `-h` or `-help` appears among the flags (alone or with other flags). Other `Parse` behavior is unchanged.
3. In `main.go` `runExec`: when `Parse` returns a help error, print `headless.Usage` to stdout unchanged and return 0, before any bootstrap, config load, or other startup step.
4. In `main.go` `runExec`: for any other error from `headless.Parse` and for any error from `headless.ReadPrompt`, print to stderr exactly these two lines and return 1 (`<message>` is the error text):

   ```text
   error: <message>
   run 'blazeai exec -h' for usage.
   ```

   All other exec errors keep the current single line `error: <message>` and exit 1.
5. Update the doc comments of the changed functions per the project's WHAT/HOW convention.

## Tests
In `internal/headless/args_test.go`, 4 cases (table or separate tests):
1. `Parse([]string{"-h"})` → `errors.Is(err, flag.ErrHelp)`.
2. `Parse([]string{"-help"})` → `errors.Is(err, flag.ErrHelp)`.
3. `Parse([]string{"-p", "coder", "-h"})` → `errors.Is(err, flag.ErrHelp)`.
4. `Parse([]string{"-bogus"})` → non-nil error, `errors.Is(err, flag.ErrHelp)` is false, and the message contains `-bogus`.

Existing tests in `internal/headless/` and the repository must keep passing.

## Do NOT
- Do not change `internal/headless/profile.go`, `run.go`, `retention.go`, or the runtime.
- Do not change exec behavior other than the help path and the hint line: same flags, same error texts, same exit codes, same stdout result block.
- Do not alter the `Usage` text (wording, spacing, line breaks).
- Do not add flags, dependencies, or fallbacks; do not refactor unrelated code.
- No Git writes.

## Verify
Run from the working directory:

```sh
test -z "$(gofmt -l .)"
go vet ./...
go test -race ./internal/headless/ .
go build -o /tmp/blazeai-bench-$(basename "$PWD") .
/tmp/blazeai-bench-$(basename "$PWD") exec -h; echo "exit=$?"
/tmp/blazeai-bench-$(basename "$PWD") exec -bogus; echo "exit=$?"
```

Expected: no gofmt output, vet and tests pass; `exec -h` prints the `Usage` text and `exit=0`; `exec -bogus` prints the two-line error with the hint and `exit=1`.

## Stop if
- `flag` package behavior prevents `-h` from yielding `flag.ErrHelp` through `Parse`.
- Meeting a step requires editing a file outside `Files`.
