# Sudo and secret prompt restyle; Telegram sudo

## Request
Restyle console sudo approval: clearly visible, delimited by red lines, "Execute with sudo?" separated from command; options yes / no / always (this session); modern, ergonomic, in tone with existing design. Typing a password/secret must show feedback (masked chars). Restyle secret prompt the same way. Telegram: sudo via buttons, password from config.

## Decisions
- "always": approval and password skipped for rest of session; password asked once, validated immediately, kept in process memory only; cleared on /new, session resume, /exit (console) and /new, /exit (Telegram). Later sudo commands still shown as one compact line.
- "always" state lives in the transport handler; runtime `Handler.RequestSudoApproval` contract unchanged.
- Validation helper shared: `tools.ValidateSudoPassword(ctx, password) error`: runs `sudo -k -S -p '' true`, password on stdin, new session without controlling terminal (never prompts on tty); exit 0 = valid. "yes" path unchanged (no pre-validation).
- Masked input: one dim `•` per rune; length visible while typing, cleared from scrollback after Enter.
- Secret block: yellow (sensitive, not root); sudo block: red.
- Telegram: password in `bridge.json` `sudo_password` (file 0600), never typed in chat; inline buttons Yes / No / Always. Absent: sudo approval returns error (no fallback). Secrets stay denied on Telegram (would be typed in chat).

## Tasks
### [X] 1. Console sudo/secret blocks and masked input — delimited blocks, single-key y/n/a, masked input, always cache, ValidateSudoPassword
- Scope: `internal/console/` (console.go `RequestSudoApproval`, `RequestSecret`, /new, resume, /exit; reader.go hidden input and approval key read), `internal/tools/` (`ValidateSudoPassword`), their tests. Out: runtime, Telegram.
- Layout sudo (width = prose width):
  - top rule: `sudo ` bold red + `─` fill fg red; bottom rule `─` fg red.
  - command: indent 2, `$ ` prefix; split before top-level `&&`, `||`, `;`, `|` (never inside quotes, `$(...)`, `(...)`, `{...}`, backticks); continuation and wrap lines indent 4; standalone `sudo` words bold red.
  - dim `┄` separator, indent 2.
  - `  Execute with sudo?  y yes · n no · a always (this session)`: question bold, key letters colored, labels dim.
  - single key, no Enter: y/Y yes; a/A always; n/N/Enter/Esc no; Ctrl+C cancels as today (context.Canceled); other keys ignored.
  - yes/always → `  Password: ` masked. After decision the question+password lines are replaced by one result line: `✓ approved` (green), `✓ approved · always for this session`, `✗ declined`, `✗ wrong password`.
  - always: validate via `tools.ValidateSudoPassword`; invalid → `✗ wrong password`, declined, nothing cached; valid → cached, returned approved.
  - with cache: no block, no prompt; one line `sudo ✓ auto  $ <first command line, truncated to width with …>` (sudo bold red, rest dim), returns cached password.
- Layout secret: same block, label `secret`, bold yellow label, fg yellow rules; `BLAZEAI_SECRET` (`$X`, `${X}`) bold yellow; separator line ends with dim `Enter confirm · Esc cancel`; prompt `  Secret: ` masked; result line `✓ secret provided` or `✗ cancelled`. Empty value = declined (as today); Esc/Ctrl+C = cancel as today.
- Masked input (ReadHiddenInput): dim `•` per rune (UTF-8 aware); Backspace removes whole rune and one `•`; bracketed paste markers `ESC[200~`/`ESC[201~` stripped so paste works; other escape sequences ignored; lone Esc cancels as today.
- Acceptance: tests for command splitting (quote/paren-aware, the `echo "...$([ -f x ] && echo YES || echo NO)"; sudo systemctl ...` case splits only at top-level `;`), sudo highlighting, key mapping, always cache (second call no prompt, returns password; cleared after /new and resume), wrong password not cached, masked echo output, UTF-8 backspace (`ăș` + BS → `ă`), paste markers stripped, secret result lines; existing tests pass.
- Specs: `specs/console/console.md`, `specs/runtime/core.md` (Sudo pipeline, Secret input), `specs/tools/tools.md` (sudo).

### [X] 2. Telegram sudo via buttons — bridge.json sudo_password, Yes/No/Always inline buttons
- Scope: `internal/telegram/` (config.go, handler.go, telegram.go polling, commands.go /new /exit, BotClient: sendMessage with inline keyboard, answerCallbackQuery, edit message markup), `skills/telegram-bridge-crud.md`, tests. Out: console, runtime contract.
- `bridge.json` optional `sudo_password`. Set: startup refuses when file mode has group/other bits, and validates with `tools.ValidateSudoPassword` (invalid → startup error naming the file). Absent/empty: `RequestSudoApproval` returns error `sudo is not configured for this Telegram bridge: set sudo_password in <path>`.
- Approval message: `🔐 sudo` + command, inline buttons `✅ Yes` `❌ No` `♾ Always`. Waits for callback_query from allowed chat on that message id; answers callback; edits message: buttons removed, result `✅ approved` / `❌ declined` / `✅ approved · always for this session`. Yes/Always return config password.
- Always: later sudo → message `🔐 sudo ✓ auto: <command>`, no buttons. Cleared on /new and /exit.
- /stop while waiting → context.Canceled, message edited `⏹ stopped`. Text while waiting → existing Busy reply. Stale or foreign callbacks answered and ignored.
- Secrets remain declined on Telegram.
- Acceptance: tests with fake client: yes/no/always flows, always skips buttons, /new clears, /stop cancels, missing password error, perms check, stale callback ignored; skill documents `sudo_password`.
- Specs: `specs/telegram/telegram.md`, `specs/tools/tools.md` (per-transport gating), `specs/runtime/core.md` if transport list mentioned.
