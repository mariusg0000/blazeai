# Console transport

WHAT: Interactive terminal transport (default): raw-mode line editor, streaming Markdown rendering, a permanently pinned status bar, slash commands, shortcuts, and session resume.
HOW: A self-owned, dependency-free line editor (Linux only, TTY only). Rendering uses relative cursor moves and hidden-cursor frames in one buffered write, with no terminal cursor-position probe.

## Scope
Terminal input, slash commands and shortcuts, status display, rendering, session start and resume. Turn execution: [runtime core](../runtime/core.md).

## Requirements

### [X] Line editing and history
Left/Right, Home/End, Backspace/Delete, Ctrl+A/B/D/E/K/U/W, Enter submit, Ctrl+C `ErrInterrupt`, Ctrl+D EOF on an empty line. In-memory history with Up/Down, consecutive-duplicate suppression, and draft preservation. An empty Enter adds no blank line (`clearFrame` returns to the frame origin and clears, so the prompt re-appears on a clean line). Bracketed paste is armed on raw-mode entry (`ESC[?2004h`) and disarmed on every `ReadLine` return, so multi-line paste works and the terminal is never left paste-armed. Typed or dragged image paths stay plain text; the model loads images itself via `read_file`.
Rationale: a blocking cursor-position probe (`ESC[6n`) on every refresh causes input lag and a vanishing cursor during key repeat.
Sources: `internal/console/lineedit.go`, `internal/console/lineedit_keys.go`, `internal/console/lineedit_unix.go`

### [X] Slash commands and shortcuts
- Commands: `/connect` ([connect](../providers/connect.md)), `/model` (interactive provider/model selection; `+`/`-` add/remove favourite; any argument is `usage: /model`), `/ctx [n|nk]`, `/cd <path>`, `/new`, `/exit`. An unknown `/...` goes to the LLM as a normal message.
- Shortcuts: Ctrl+\ next favourite model, Ctrl+] cycle reasoning level ([reasoning levels](../providers/reasoning-levels.md)), Ctrl+F/Ctrl+R add/remove favourite, ESC abort the active turn, Ctrl+D exit on an empty line.
- `/ctx [n|nk]` shows or sets the compaction threshold (bounds 10000–400000, `config.ParseContextTokens`); Ctrl+Up/Down at idle move it by 1000; changes apply to the agent and save `compaction.maxContextTokens`.
- Abort: a raw-mode watcher polls stdin (10 ms) for ESC during turns; SIGINT also aborts; both cancel the runtime context; `ErrTurnAborted` is suppressed and nothing extra prints.
- Auxiliary input (`/dev/tty`): approvals and hidden input (no echo; Ctrl+C/ESC cancel).
Sources: `internal/console/console.go`, `internal/console/reader.go`, `internal/console/turn_input_unix.go`

### [X] Session start and resume
The startup splash fits the prose width (min(terminal columns - 1, 100)) and uses only the conversation palette (no box, no rules): row 1 is `BlazeAI` (bold yellow), a dim ` — `, the subtitle, and the dim short build version (`buildinfo.Short`: the tag, plus `+` for a build after it or with local changes) right-aligned at the width ([build and version](../platform/architecture.md#x-build-and-version)); row 2 the dim tagline. Sections (Commands, Shortcuts, Skills, Helpers, Session, Resume with <n>) have bold blue headings; command and shortcut keys are cyan in one shared column; skills and helpers are flowing lists joined by dim ` · `, wrapped between names; Session shows a dim label with the model (green, tail-kept) and folder (blue, front-cut with `…`). A fresh start has no session; the first message creates it (named after the first assistant message, [storage](../sessions/storage.md)). `/exit` is a no-op before that. `/new` closes the current session cleanly, keeps it on disk (`Agent.DetachSession`), returns to the no-session state, and shows the splash again. While no session exists the splash lists up to 3 sessions (`Resume with <n>`, newest first by folder mtime, clean or not): `  <i>  <YYYY-MM-DD HH:MM>  <folder slug, dashes as spaces>` (bold index, dim date), the slug cut to the width with `…`. Input exactly `<n>` for a listed entry resumes it (`Agent.ResumeSession`, `RebuildForResume`) and prints `Resuming session: <folder>`; any other input is an ordinary message.
Sources: `main.go`, `internal/console/console.go`, `internal/runtime/runtime.go`

### [X] Status bar and spinner
- Single line, no background, theme-adaptive colors (foreground 31-36, bold, dim): model (green; front-truncated beyond 30 display columns to `...` plus the longest fitting suffix, rune-width aware) · reasoning (yellow; field and separator omitted when no level is set) · workdir (blue; tail-truncated at 30), dim ` · ` separators; then ` · ` dim `CTX` used/threshold[/max] right after the workdir; left-aligned, no padding, within terminal width - 1.
- Permanently pinned to the last terminal row. At idle the editor draws the bar one row below the prompt frame on every render (only when the output height is ≥ 3) and erases it before committing a line, so it never enters scrollback. During a turn a DECSTBM scroll region (`ESC[1;<h-1>r`) pins it on row `h`; phase changes repaint it; `finishStatusBar` resets the region. A resize is picked up at the next repaint whose height differs.
- No status line is printed after a response. When output is not a terminal, the size is unknown, or height < 3, nothing is pinned and the bar prints once as a plain line after the turn (the only printed-line path). The startup splash prints no bar.
- Successful model and reasoning-level switches print no confirmation: slash-command switches show in the next prompt lane, shortcuts repaint the lane in place. Errors print as before; non-switch favourite messages stay visible. The notify line (`SetNotify`) shows shortcut errors in red and non-switch favourite confirmations in green above the prompt, overwritten in place and cleared on submit.
- During a turn a single inline dim spinner line (braille frames, 2-column margin, erased by display width) shows the phase (Connect/Wait/Think/Working/Tool/Ready), the active tool, and a countdown when a deadline exists (the budget arrives with the phase event from the active client, so per-model `idle_timeout_seconds` is shown); it is erased on first output or turn end.
Sources: `internal/console/console.go`

### [X] Context window in the status bar
The CTX field shows `used/threshold/max`, each bold: used default foreground, threshold green, max red. Max is the live context of the active model's local server ([live context probe](../providers/connect.md#x-live-server-context-probe)), cached with the model ID it was probed for and refreshed before each prompt read and after a favourite-model shortcut switch (2 s timeout); a cache for another model ID is not shown. Unknown max (cloud model, provider without server kind, probe failure, Ollama/LM Studio model not loaded) hides `/max` silently. When max is shown and the threshold exceeds 80% of it, the threshold is yellow. Token values at or above 1M render as `1M`, `1.5M`.
Rationale: the threshold only protects the session when the server holds it plus the compaction call (payload, summary prompt, summary) and model output; 20% headroom makes an unsafe threshold visible.
Sources: `internal/console/console.go` (`buildStatusBar`, `refreshContextMax`, `formatStatusTokens`)

### [X] Rendering
Conversation output uses only SGR 0/1/2/3/22/39 and foreground 31-36 (no 256-color, truecolor, or backgrounds) and monochrome glyphs, so it follows the terminal theme; menus, notify line, and approval prompts keep their own look. User input: editor prompt `❯ ` (bold green), submitted and replayed text bold; replay strips the runtime's trailing `[context: ...]` marker. One blank line before a turn's first output and after every turn. Assistant rows: 2-column margin, yellow `● ` on the first row of each content block (turn start, or after tool/worker lines). Markdown subset per line: headings bold blue, bullets `• ` and numbered items keeping source indentation, code block rows dim `│ ` plus the raw line, inline bold/italic, inline code cyan, links `text (url)` with dim url, tables flattened to `cell  -  cell`; partial lines are buffered until unambiguous. Word wrap: prose rows (not code, tool, worker, system, or user rows) wrap at spaces to min(terminal columns - 1, 100), continuation rows hang under the list marker; a streamed trailing word stays buffered until its end is known; written rows never reflow, and copied text keeps the breaks. Tool lines: dim `▸ <purpose> …`, result appended on the same line: ` ✓` green, ` ✗` red (detail only where shown), ` ! <detail>` yellow for timeout and `LARGE` output-bound notices ([context limits](../sessions/context-limits.md)), plus dim `ctx <n>k`. Workers: yellow `┌ Worker <agent> started`, child tool rows under a dim `│ ` gutter, yellow `└ Worker finished: <text>`. System lines: yellow `! <message>`. Session summary rows in replay: dim `│ ` gutter.
Sources: `internal/console/console.go`

### [X] Display width
Dependency-free column arithmetic (`unicode` only): `visibleWidth` (prompt, tab, ANSI aware) and `advanceRunes` (row, column, deferred-wrap state) drive frame cursor math so wrapped input rows are not duplicated. `runeWidth`: combining marks, format controls, variation selectors, and skin-tone modifiers are zero-width; East Asian Wide/Fullwidth plus common emoji (including ⚡ and regional indicators) are two; ANSI CSI escapes are zero; tabs advance to the next multiple of four. Limits: no grapheme clustering (ZWJ and flag sequences are over-counted); terminal size is read once per `ReadLine`.
Sources: `internal/console/width.go`

### [X] Repair contexts
A missing model catalog entry (failed slash command) and a provider HTTP 400/422 with no assistant content create a one-shot pending context prepended to the next user input: recovery instructions, load `blazeai-help-config`, preserve the working model, provider body wrapped in untrusted `<provider-diagnostic>` tags. Consumed exactly once.
Sources: `internal/console/console.go`
