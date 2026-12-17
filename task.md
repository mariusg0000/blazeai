# Unified console pickers for /model, /connect, /search
Status: completed

## Request
Analyze the /model and /connect menus; apply the proposed unified, modern,
ergonomic picker style (user: "ok").

## Scope
Done: one picker (render + input) used by /model (provider and model steps),
/search, and the /connect flow (all `choose` menus and the ChatGPT account
menu), in the console and in first-run; retry on invalid input; ESC cancels
everywhere a picker is shown; model lists in columns.
Not done: type-to-filter model lists (deferred); the meaning or defaults of
y/n questions (`Replace API key? [y/N]`, `Switch ... [Y/n]`, `Tools?`,
`Reasoning?` stay as specified); splash, status bar, conversation output.
Acceptance: same look in all pickers; an invalid number re-asks without
losing flow progress; ESC/0/Ctrl+C cancel silently; current item marked;
palette rule (SGR 0/1/2/22/39, fg 31-36); CI checks pass.

## Decisions
- Picker lives in internal/console as an exported function so first-run
  (package main) uses the same look; connect.Prompter gains a Choose method
  instead of connect rendering menus itself.
- Empty Enter selects the current (✓) item when there is one, else re-asks:
  keeps the ChatGPT single-account "Enter selects it" behavior and makes
  "keep current" one key in /model.
- y/n questions keep their specified defaults; `Tools?`/`Reasoning?` re-ask
  on invalid input instead of aborting (deviation from the proposal's
  "[y/N] everywhere": those answers set model capabilities and must stay
  explicit).
- Type-to-filter for long model lists: deferred (new feature).

## Tasks
- [X] 1. Unified pickers — console.Pick used by /model, /search, /connect, first-run
  - [X] 1.1 Console picker; /model and /search use it — 0d4b015
  - [X] 1.2 connect.Prompter.Choose; /connect and first-run use the picker (depends on 1.1) — d219012

## Contracts
### 1.1 Console picker; /model and /search use it
Goal: One exported picker in internal/console renders numbered choices in the
new style and reads a selection with retry and ESC; /model and /search use it.

Files: internal/console/picker.go (new), internal/console/console.go,
internal/console/columns.go, internal/console/*_test.go

Steps:
1. API (exported, used by first-run in 1.2):
   `type PickItem struct { Label, Detail string }`;
   `var ErrPickCancelled = errors.New("cancelled")`;
   `func Pick(out io.Writer, readLine func() (string, error), title string, items []PickItem, current int, width int) (int, error)`
   returning the zero-based index, or ErrPickCancelled. `current` is the
   index of the active item, -1 for none. `width` is the block width
   (callers in the console pass the prose width, min(terminal-1, 100)).
2. Render: one blank row, then the title in bold blue (1;34); then items.
   Each item: 1-column marker (`✓` green 32 for current, else space), space,
   number cyan (36) right-aligned to the widest number, two spaces, label
   (default fg). Items with any Detail: one item per row, labels padded to the
   widest label, two spaces, Detail dim. Items without Detail: column-major
   columns at `width` (reuse the formatColumns layout; refactor it into a
   width-taking package helper if needed, keeping the Console method behavior).
   Then a dim hint row: `number + Enter · ESC cancels`, or when current >= 0
   `number + Enter · Enter keeps ✓ · ESC cancels`. Then the prompt `❯ `
   (same style as the editor prompt).
3. Input: on a terminal, raw byte reads as readInteractiveSelection does
   today (ESC exits immediately, Ctrl+C and Ctrl+D on empty input cancel,
   backspace edits); otherwise the given readLine. `0` cancels. Empty input
   selects `current` when current >= 0, else re-prompts. A non-number or
   out-of-range value prints red (31) `invalid choice: enter 1-<N>, or ESC`
   and re-prompts (`❯ ` again) without re-rendering the list.
4. /model (interactiveSelectModel): provider step = Pick with Label provider
   name, Detail endpoint, current = provider of the active model (or -1);
   `Fetching models from <name>…` printed dim; model step = Pick with labels
   only, current as today. Cancel returns nil with no output, as today.
5. /search: Pick with labels `duckduckgo`/`brave`/`serper`, Detail `no key`
   for duckduckgo, current = configured backend; title `Search backend`.
   Cancel returns nil silently.
6. Remove the old "0. (ESC) Exit" rows, "> " current marker and "> " prompt
   from these menus; readInteractiveSelection is removed or reduced to what
   Pick uses; no dead code left (staticcheck clean).

Tests:
- Render with 3 items with details, current=1, width 80: rows (SGR stripped):
  blank, `Select provider`, `  1  a      http://a`, `✓ 2  bbb    http://b`,
  ... aligned details; hint with `Enter keeps ✓`; prompt `❯ `.
- 30 labels without detail at width 80: column-major, every row ≤ 80 columns.
- Input sequence `x`, `9`, `2` (readLine seam, non-TTY) with 3 items → error
  line printed twice, returns index 1.
- Empty input with current=2 → returns 2; empty input with current=-1 then `1`
  → re-prompt, returns 0.
- `0` → ErrPickCancelled.
- Palette invariant over the rendered picker: no 38;5/38;2, backgrounds,
  30/37/90-97.
- Existing /model and /search tests updated to the new format only.

Do NOT: change model switching/persistence, search backend saving, the
connect package, first-run, lineedit, or the splash.

Verify:
- `gofmt -l internal/console` (empty)
- `go vet ./...`
- `go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...` (clean)
- `set -o pipefail; go test -race ./... 2>&1 | tail -20`

Stop if: raw TTY reading cannot be shared between /model and /search without
changing lineedit or the turn input watcher.

### 1.2 connect.Prompter.Choose; /connect and first-run use the picker
Goal: Every menu in the connect flow goes through a new Prompter.Choose
implemented by the console and first-run with console.Pick, so /connect and
first-run look and behave like /model.

Files: internal/connect/*.go, internal/console/console.go, firstrun.go,
internal/connect/*_test.go, internal/console/*_test.go, firstrun_test.go
(if present)

Steps:
1. `connect.Prompter` gains `Choose(title string, items []Choice, current int) (int, error)`
   with `type Choice struct { Label, Detail string }` in package connect;
   returns the zero-based index or `connect.ErrCancelled`.
2. connect.choose and selectChatGPTAccount use Choose. Titles without the
   trailing colon (`Connect a model source`, `Provider`, `Model`,
   `Local server`, `ChatGPT account`). ChatGPT: accounts then
   `Register new account`; with exactly one account it is `current` (Enter
   selects it, as today); with several, current = -1.
3. `Retrieving models...` becomes `Fetching models…`.
4. `Tools?` / `Reasoning?`: invalid answers re-ask instead of returning an
   error; `y`/`n` still required (no default). Other y/n questions unchanged.
5. Console prompter: Choose maps to console.Pick (prose width, readLine =
   readInteractiveLine); ErrPickCancelled → connect.ErrCancelled. The /connect
   handler returns silently (no error output) on connect.ErrCancelled.
6. First-run prompter: Choose maps to console.Pick with its out writer, a
   readLine over its bufio reader, and width min(terminal-1, 100) (80 when
   unknown); cancel → connect.ErrCancelled, which first-run reports as
   `setup cancelled` and exits like other first-run errors.
7. Test fakes implementing Prompter get a scripted Choose.

Tests:
- connect: Run with a fake Prompter whose Choose returns given indexes walks
  the local/custom/catalog paths as before (existing tests adapted).
- connect: Choose returning ErrCancelled → Run returns ErrCancelled, nothing
  saved.
- ChatGPT account: one account → Choose called with current 0; two → -1;
  last item `Register new account`.
- Tools? with answers `maybe`, `y` → re-asks once, tools = true.
- Console: /connect cancelled → no error text in output.
- First-run: cancel → error `setup cancelled`.

Do NOT: change provider/model saving, catalog logic, OAuth flow, y/n defaults
other than step 4, or console.Pick's look (1.1).

Verify:
- `gofmt -l .` (empty)
- `go vet ./...`
- `go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...` (clean)
- `set -o pipefail; go test -race ./... 2>&1 | tail -20`

Stop if: first-run cannot call console.Pick without an import cycle.

## Current
Task: 1
Subtask: 1.2
Stage: close
Coder session: none
Next action: none (completed); deploy local requested by user

## Issues
- none
