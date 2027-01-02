# Telegram bridge

WHAT: Opt-in transport: one process = one bot = one chat = one agent, started with `-telegram <instance>`.
HOW: Long polling; a single turn at a time runs in its own goroutine while polling continues; commands are handled locally and never reach the LLM; sudo is approved with inline buttons using a password configured on the bridge host.

## Scope
Bridge instances, polling and turn control, commands, streaming output. Photos: [images](../tools/images.md).

## Requirements

### [X] Instance model and startup
`app_home/telegram/<instance>/`: `bridge.json` {`bot_token`, `allowed_chat_id` (positive user, negative group), `workdir` (absolute existing directory), `max_context_tokens` (positive compaction threshold)}, all required, plus optional `sudo_password` ([Sudo approval](#x-sudo-approval)); `state.json` {selected_model, pending_stage, pending_provider, pending_models} (atomic, 0600); `session/session.json` (single fixed session, load-or-create). Startup: config → state → session → agent (transport `telegram`) → `RebuildForResume` → `SetModelLocal(state)` → bot client → publish bot commands → polling. The `blazeai`-managed `telegram-bridge-crud` skill documents instance edits.
Sources: `internal/telegram/config.go`, `internal/telegram/state.go`, `internal/telegram/telegram.go`, `skills/telegram-bridge-crud.md`

### [X] Polling, input, and turn control
- `getUpdates` long poll 30 s; pending updates are drained at startup; auth or invalid-response failures terminate.
- Network errors, HTTP client timeouts, 429, and 5xx retry without a limit every 2 s (longer when `Retry-After` says so) for `getUpdates`, `setMyCommands` at startup, and every message whose loss would stop the bridge or fail the turn (answers, replies, sudo prompts); the first failure and the recovery are logged. Typing, activity, notices, and edits are not retried. Accepted drawback: a message whose request timed out may arrive twice.
- Errors never contain the bot token: the request URL is replaced by the method name.
- One turn at a time (`turnLoop`); agent and state are touched only by the turn goroutine while it runs. During a turn `/stop` cancels via the runtime abort path (`ErrTurnAborted`, abort marker) and replies `Turn stopped.`; any other input (text, photo, commands, model replies) gets `Busy: a turn is running. Send /stop to cancel it.` and is dropped. `/stop` when idle replies `No active turn.`.
- Text runs a turn. A photo message downloads the largest variant (`GetFile` + in-memory `Download`, 20 MB cap) and saves the original bytes to `<session>/images/<file_unique_id>.jpg`, then runs a text turn (caption when present, then the saved path) that the model loads via `read_file`; intake failures reply `error: ...` and start no turn; other non-text messages are ignored. No direct multimodal attach.
Sources: `internal/telegram/telegram.go`

### [X] Commands
`/help`, `/start`; `/model` staged interactive selection (provider → model in alphabetical order, persisted in `state.json`) or a direct id; `/ctx [n|nk]` shows or sets the threshold (10000–400000), saving `max_context_tokens` to `bridge.json` atomically (0600, other fields kept) before applying it; `/new` resets; `/exit` closes the session while the bridge stays online. An `@botname` suffix is stripped; commands are published via `setMyCommands`.
Sources: `internal/telegram/commands.go`

### [X] Streaming handler
`OnContent` is buffered and flushed every 500 ms (the first flush sends, later ones edit; an edit failure sends a new message); messages split at 3500 characters (at the last newline); typing action every 4 s. Tool activity is one "🛠 Activity" message whose pending lines complete with ✅/❌/⏱/⚠️ (❌ carries no error text; ⏱ and ⚠️ keep detail). `OnUsage` is stored; `OnSystem` and maintenance callbacks are no-ops; sudo approval: [Sudo approval](#x-sudo-approval).
Sources: `internal/telegram/handler.go`

### [X] Sudo approval
`bridge.json` optional `sudo_password`. When set, loading refuses a file with group or other permission bits (mode 0600 required) and validates the password with `tools.ValidateSudoPassword`; invalid stops startup naming the file. When absent, `RequestSudoApproval` returns error `sudo is not configured for this Telegram bridge: set sudo_password in <path>` (the turn fails). A `sudo_shell` call sends `🔐 sudo` + command with one row of inline buttons `✅ Yes`, `❌ No`, `♾ Always`; `getUpdates` requests `callback_query`, and polling routes callbacks to the handler without starting a turn. Only a callback on the pending approval message from the allowed chat decides: it is answered and the message is edited to the result (`✅ approved`, `❌ declined`, `✅ approved · always for this session`) without buttons; other callbacks are answered `expired` and ignored. Yes/Always return the configured password; Always makes later `sudo_shell` calls send `🔐 sudo ✓ auto: <command>` without buttons until `/new` or `/exit`. Cancellation (`/stop`) while waiting edits the message to `⏹ stopped` and aborts the turn. The password is never typed in chat; secrets stay declined.
Rationale: a password typed in chat would be stored by Telegram; a 0600 config on the bridge host keeps it local, like API keys.
Sources: `internal/telegram/config.go` (`LoadBridgeConfigFrom`), `internal/telegram/handler.go` (`RequestSudoApproval`, `HandleCallbackQuery`, `ClearSudoAlways`), `internal/telegram/telegram.go` (`handleUpdate`, `SendMessageWithKeyboard`, `EditMessageRemoveKeyboard`, `AnswerCallbackQuery`), `internal/telegram/commands.go`, `skills/telegram-bridge-crud.md`
