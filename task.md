# Configurable terminal width and wrapped tool lines
Status: active

## Request
Tool lines run past the 100-column text and look odd. Wrap them at spaces with a hanging indent like prose. Make the cap configurable: config `terminal_width`, default 100, documented in blazeai-help-config.

## Scope
Done: config `terminal_width` (default 100, min 40, replaces `maxProseWidth`); console prose, rules, splash and tool lines use min(terminal-1, terminal_width); tool lines (main and worker, call and appended result) wrap at spaces with hanging indent; help skill updated.
Not done: wrapping of other rows; changing terminal detection; a 0/unlimited value.
Acceptance: see the `[ ]` sections in specs/console/console.md and specs/platform/config.md.

## Decisions
- Wrap tool lines like prose (same `proseRow`), not a separate cap.
- Absent key = 100 (default object); no migration (development status; optional key).
- Min 40 so hanging indents never leave no room.

## Tasks
- [X] 1. Config `terminal_width` and help skill — field, validation, help skill
  - [X] 1.1 config field, default, validation, tests, help skill — see git log
- [ ] 2. Console: configurable width and wrapped tool lines (depends on 1)
  - [X] 2.1 use config width and wrap tool lines, tests — see git log

## Contracts
### 1.1 Config terminal_width
Goal: Add config key `terminal_width` (default 100, min 40) with validation and help text.
Files: internal/config/config.go, internal/config/*_test.go, skills/blazeai-help-config.md
Steps:
1. Add `TerminalWidth int` with json `terminal_width` to `Config`, default 100 in the default config constructor (next to `MaxImageLongSize`).
2. Validation: below 40 returns error `terminal_width must be at least 40`.
3. skills/blazeai-help-config.md: add `"terminal_width": 100` to the example config and a bullet: `terminal_width` (default 100, min 40): max wrap width of console text and tool lines; effective width is min(terminal columns - 1, terminal_width); raise it on wide terminals, lower it for narrow reading width. Keep telegraphic style.
Tests: absent key loads as 100; 40 valid; 39 and 0 fail with the exact error; existing max_image_long_size tests are the pattern.
Do NOT: touch internal/console; add migrations or fallbacks; change other defaults.
Verify: go build ./... && go test ./internal/config/ ./
Stop if: config loading does not start from the defaults object (absent key would become 0).

### 2.1 Console width and wrapped tool lines
Goal: Console wraps prose and tool lines at min(terminal columns - 1, Agent.Config.TerminalWidth) and never lets a tool line run past that width.
Files: internal/console/console.go, internal/console/width.go, internal/console/*_test.go
Steps:
1. `proseWidth()` (console.go) uses `c.Agent.Config.TerminalWidth` instead of const `maxProseWidth`; remove the const. Tests that build a Console without Agent config set TerminalWidth 100 in their helper; no nil fallback in production code.
2. Tool lines wrap with `proseRow`: main `renderToolCall` ("  ▸ " + args + " …"), `appendToOpenToolLine` (" " + args + " …"), worker `tool_call` in `OnAgentActivity` ("  │ ▸ " + text + " …") and its compaction append, and the result part in `renderToolResultLine` (` ✓` + detail + ` ctx <n>k`, ` ✗ detail`, ` ! detail`, plus the TIMEOUT extra row if it can exceed the width). Break only at spaces; hanging indent = 4 columns for main (2 margin + width of "▸ "), the worker gutter plus the same offset for worker rows (dim gutter on continuation rows). Keep the open tool line column in Console state (like `proseCol`/`proseStart`) so appended text and the result continue from the current column; reset it when the line ends.
3. SGR sequences stay zero width; colors unchanged; short lines render byte-identical to now.
4. Update the doc comments of the changed functions (WHAT/HOW).
Tests: purpose of 250 chars at width 100 breaks at spaces, every row ≤ width, continuation rows start with the hang; result ` ✓  ctx 34k` appended to a line near the limit wraps to a new hung row; worker rows keep the `│ ` gutter on continuation; width 100 cap on terminal 200 and terminal 80 giving 79; short lines unchanged (existing tests pass).
Do NOT: change prose wrapping of non-tool rows, the status bar, the line editor, or terminal detection; add config keys; reflow already written rows.
Verify: go build ./... && go vet ./... && go test -race ./internal/console/ ./
Stop if: a tool line is written from a place that cannot share the open-row state without a larger restructure.

## Current
Task: 2
Subtask: 2.1
Stage: specify
Coder session: c3eeb0
Next action: rewrite console and config spec sections to [X], close task 2, deploy local

## Issues
- none
