# Professional console output
Status: completed

## Request
The console output does not look professional. Analyze it and make it look
good, modern, and ergonomic (user approved the proposal with "go").

## Scope
Done: conversation output of the console transport (user message, assistant
text and Markdown, tool and worker lines, system lines, spinner, status bar,
session replay) restyled; word wrapping of assistant prose.
Not done: startup splash, /model and /connect menus, notify line,
approval/secret prompts, Telegram, tables (stay flattened; the console prompt
already tells the model to avoid them).
Acceptance: theme-adaptive palette only; monochrome glyphs; no context marker
in replayed user text; prose wraps at word boundaries with hanging indents;
code blocks never wrap; existing behavior otherwise unchanged; CI checks pass.

## Decisions
- Pure console, append-only scrollback: no redraw of committed rows; tool
  results stay appended to the open tool line.
- Theme-adaptive palette: SGR 0/1/2/3/22/39 and foreground 31-36 only; no
  256-color, truecolor, background, 30/37/90-97. Reason: fixed colors break
  when the terminal theme changes (light/dark).
- Monochrome glyphs instead of emoji (text color applies, one column wide,
  no U+FE0F width ambiguity): `❯ ● ▸ ✓ ✗ ! • │ ┌ └`, braille spinner.
- User message: `❯ ` prompt, bold text; no `──── user`/`──── blaze` rules.
- Assistant: 2-column margin, `● ` on the first row of each text block.
- Status bar: no background, ` · ` separators, CTX right-aligned; reasoning
  field omitted when unset.
- Word wrap: width min(terminal-1, 100); prose only; tradeoff accepted:
  copied text contains the inserted breaks, committed rows do not reflow.
- Tables: out of scope (prompts/transport.console.md:6 avoids them).

## Tasks
- [X] 1. Restyle and wrap console conversation output — delivered
  - [X] 1.1 Restyle: palette, glyphs, prompt, margins, status bar, replay marker — restyled
  - [X] 1.2 Word wrap of assistant prose with hanging indents — wrapped

## Contracts
### 1.1 Restyle console conversation output
Goal: Console conversation output uses a theme-adaptive palette, monochrome
glyphs, a `❯` user prompt, a `●`-marked 2-column assistant margin, and a
background-free status bar.

Files: internal/console/console.go, internal/console/jobs.go,
internal/console/*_test.go

Steps:
1. Palette: everything the elements below write uses only SGR 0, 1, 2, 3,
   22, 39 and foreground 31-36: no 256-color or truecolor, no background
   colors, no 30/37/90-97. Startup splash, /model and /connect menus, the
   notify line, and approval/secret prompts keep their current look.
2. User message: the line editor gets the prompt `❯ ` in bold green (1;32)
   and no header row; submitted text is bold with the default foreground.
   Session replay prints the same `❯ ` + bold text. Replay strips a trailing
   context marker (`\n\n[context: ...]`, as written by runtime
   writeContextMarker) from user text before printing.
3. Spacing: one blank line between the submitted user message and the first
   assistant output of the turn; after every turn (user or wake) exactly one
   blank line before the next prompt. Replay uses the same spacing.
4. Assistant content: the `──── blaze` label is removed. Every content row
   starts with a 2-column margin; the first non-empty row of each content
   block (first text after turn start, or after tool/worker lines) starts
   with `● ` (yellow 33) instead of the margin. Live and replay identical.
5. Markdown rows, after the margin: headings bold blue (1;34), H1 no longer
   uppercased; bullets `- `/`* ` keep the source leading indentation, then
   `• `; numbered items keep the source leading indentation, then `N. `;
   inline code cyan (36), not bold, backticks removed as now; links
   `text (url)` with `(url)` dim; code block rows dim `│ ` then the raw line
   without inline styling, fence lines still produce a blank row; table rows
   keep the flattened format; bold and italic unchanged.
6. Tool lines (main agent): margin + dim `▸ <purpose> …` while open; the
   result is appended on the same line: success ` ✓` green (32); error ` ✗`
   red (31), with the detail in red where shown today; timeout and LARGE
   ` ! <detail>` yellow (33); context, where shown today, as two spaces plus
   dim `ctx <formatCompactInt>`; success detail (maintenance results) dim. A
   result without an open line: margin + dim `▸` + the same result part. The
   timeout detail continuation row is indented 4 columns. The worker tool
   call line still ends with a newline and no `…`. The console no longer
   calls tools.ToolEmoji (Telegram still does; leave it).
7. Worker activity: `started` → margin + yellow `┌ Worker <agent> started`
   plus `: <text>` when present; `completed` and error status → margin +
   yellow `└ Worker finished: <text>` (texts as today); child tool rows →
   margin + dim `│ ` + the step 6 tool-line format; other activity kinds →
   margin + dim `│ ` + yellow `! <today's text without ⚡>`.
8. OnSystem: margin + yellow `! <message>` (no `⚡ System: ` prefix).
9. Spinner: frames `⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏`; line = margin + frame + space + label +
   countdown, all dim; erasing uses display width, not bytes.
10. Status bar (pinned bar, idle lane, plain fallback line): no background.
    Left: model (green 32) ` · ` reasoning (yellow 33) ` · ` workdir
    (blue 34), separators dim; the reasoning field and its separator are
    omitted when no level is set. Right part ends one column before the
    terminal width: dim `CTX ` + used (bold, default fg) + dim `/` +
    threshold (bold green 1;32; bold yellow 1;33 above 80% of max) +, when
    max is known, dim `/` + max (bold red 1;31). At least two spaces between
    left and right parts. Truncation rules (model front-truncation, workdir
    tail-truncation, budget order) unchanged; budgets account for the new
    separators.
11. Session summary block in replay: header unchanged; each summary row is
    prefixed with dim `│ ` instead of the margin; no `●` inside the block.

Tests:
- Update existing tests that assert old literals (labels, emoji, badges,
  status bar layout) to the new format; never drop a case or weaken an
  assertion beyond the literal change.
- Text turn: first row `● ` + text, next rows start with two spaces; after a
  tool group the next text block starts with `● ` again.
- Tool success with last prompt tokens 28000 → `▸ <purpose> … ✓  ctx 28k`
  (ignoring SGR); error → ` ✗`; timeout → ` ! <detail>`.
- `- a`, `  - b`, `10. c` → `  • a`, `    • b`, `  10. c` (ignoring SGR).
- Code fence row with `**x**` → `  │ **x**`, no bold applied.
- Replay of a user message ending with
  `\n\n[context: ~28k/70k tokens used, ~127 KB free]` → `❯ ` + text without
  the marker.
- Status bar at width 100, with and without a reasoning level: no `\x1b[48`,
  visible width 99 with CTX ending at column 99, ` · ` separators, reasoning
  field omitted when empty.
- Palette invariant: the output of a replayed or simulated turn with text,
  Markdown, tool success/error/timeout, a worker block, a system message,
  and the status bar contains no `38;5`, `38;2`, background codes (40-49,
  100-107), foreground 30, 37, or 90-97.
- Worker block: rows start with `┌ Worker`, `│ ▸`, `└ Worker finished`
  after the margin.
- Spinner: a frame wider in bytes than in columns is fully erased with
  exactly its display width.

Do NOT: change message wording; change the splash, menus, notify line,
approval prompts, Telegram, or tools.ToolEmoji; change lineedit cursor math;
add dependencies; implement word wrapping (subtask 1.2).

Verify:
- `gofmt -l internal/console` (empty)
- `go vet ./...`
- `set -o pipefail; go test -race ./... 2>&1 | tail -30`

Stop if: removing the editor header row requires lineedit.go changes;
an existing test asserts behavior (not just literals) that conflicts with
this contract.

### 1.2 Word wrap of assistant prose
Goal: Assistant prose rows wrap at word boundaries to
min(terminal columns - 1, 100) with hanging indents, live and in replay.

Files: internal/console/console.go, internal/console/width.go,
internal/console/*_test.go

Steps:
1. Applies to assistant content rows: paragraphs, headings, bullet and
   numbered items, flattened table rows, in live streaming and replay, and
   to session summary rows. Not to code block rows, tool and worker lines,
   user text, system lines, or the status bar.
2. Width W = min(terminal columns - 1, 100), read when each row is
   written; rows already written are never re-laid out. A test seam for the
   column count may follow the existing statusBarHeightFn pattern.
3. Break only at spaces; the whitespace at a break is dropped; whitespace
   between words on the same row is kept as in the source. A word wider than
   the available width is split at the width (rune-safe, display-width
   aware).
4. Continuation rows start with the row prefix (two-space margin, or the dim
   `│ ` summary gutter) plus spaces equal to the visible width of the item
   marker including source indentation (`• `, `N. `). The `● ` mark appears
   only on the first row.
5. SGR sequences are zero-width and never split; no reset is inserted at a
   break.
6. Streaming: a partial line flushed before its newline continues wrapping
   from the current column; the trailing incomplete word (text after the
   last space) stays buffered until more text, a newline, or the turn-end
   flush. The remainder of an already started source line is inline text
   only: it is never parsed as a heading, bullet, numbered item, fence, or
   table row.

Tests:
- A 250-character paragraph at 80 columns: every row ≤ 79 visible columns,
  no word split, continuation rows start with two spaces.
- A long bullet: continuation rows align under the text after `• `; nested
  bullet aligns under its own text; `10. ` item continuation indented 4
  columns past the margin.
- A word longer than W is split across rows at W.
- A code block line longer than W is written unwrapped.
- Terminal width 200 → rows wrap at 100 columns.
- The same line streamed in chunks split mid-word yields output identical
  to the unsplit line.
- Bold spanning a break: SGR not counted in width, row widths ≤ W.
- After a partial flush, a remainder chunk starting with `- ` is not
  rendered as a bullet.
- Replay of a long assistant message wraps the same as live.
- Summary block row longer than W: every row starts with `│ `.

Do NOT: wrap code blocks, tool, worker, system, or user rows; redraw
written rows; change Markdown recognition other than step 6; change 1.1
styles; add dependencies.

Verify:
- `gofmt -l internal/console` (empty)
- `go vet ./...`
- `set -o pipefail; go test -race ./... 2>&1 | tail -30`

Stop if: the line editor or status bar pinning needs changes to keep
wrapped output correct.

## Current
Task: 1
Subtask: 1.2
Stage: close
Coder session: none
Next action: none

## Issues
- none
