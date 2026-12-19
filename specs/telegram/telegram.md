# Telegram bridge

WHAT: Opt-in transport: one process = one bot = one chat = one agent, started with `-telegram <instance>`.
HOW: Long polling; a single turn at a time runs in its own goroutine while polling continues; commands are handled locally and never reach the LLM; sudo is never allowed (planned change: [Sudo approval](#-sudo-approval)).

## Scope
Bridge instances, polling and turn control, commands, streaming output. Photos: [images](../tools/images.md).

## Requirements

### [X] Instance model and startup
`app_home/telegram/<instance>/`: `bridge.json` {`bot_token`, `allowed_chat_id` (positive user, negative group), `workdir` (absolute existing directory), `max_context_tokens` (positive compaction threshold)}, all required; `state.json` {selected_model, pending_stage, pending_provider, pending_models} (atomic, 0600); `session/session.json` (single fixed session, load-or-create). Startup: config → state → session → agent (transport `telegram`) → `RebuildForResume` → `SetModelLocal(state)` → bot client → publish bot commands → polling. The `blazeai`-managed `telegram-bridge-crud` skill documents instance edits.
Sources: `internal/telegram/config.go`, `internal/telegram/state.go`, `internal/telegram/telegram.go`, `skills/telegram-bridge-crud.md`

### [X] Polling, input, and turn control
- `getUpdates` long poll 30 s; pending updates are drained at startup; transient network errors retry after a fixed 2 s; auth or invalid-response failures terminate.
- One turn at a time (`turnLoop`); agent and state are touched only by the turn goroutine while it runs. During a turn `/stop` cancels via the runtime abort path (`ErrTurnAborted`, abort marker) and replies `Turn stopped.`; any other input (text, photo, commands, model replies) gets `Busy: a turn is running. Send /stop to cancel it.` and is dropped. `/stop` when idle replies `No active turn.`.
- Text runs a turn. A photo message downloads the largest variant (`GetFile` + in-memory `Download`, 20 MB cap) and saves the original bytes to `<session>/images/<file_unique_id>.jpg`, then runs a text turn (caption when present, then the saved path) that the model loads via `read_file`; intake failures reply `error: ...` and start no turn; other non-text messages are ignored. No direct multimodal attach.
Sources: `internal/telegram/telegram.go`

### [X] Commands
`/help`, `/start`; `/model` staged interactive selection (provider → model, persisted in `state.json`) or a direct id; `/ctx [n|nk]` shows or sets the threshold (10000–400000), saving `max_context_tokens` to `bridge.json` atomically (0600, other fields kept) before applying it; `/new` resets; `/exit` closes the session while the bridge stays online. An `@botname` suffix is stripped; commands are published via `setMyCommands`.
Sources: `internal/telegram/commands.go`

### [X] Streaming handler
`OnContent` is buffered and flushed every 500 ms (the first flush sends, later ones edit; an edit failure sends a new message); messages split at 3500 characters (at the last newline); typing action every 4 s. Tool activity is one "🛠 Activity" message whose pending lines complete with ✅/❌/⏱/⚠️ (❌ carries no error text; ⏱ and ⚠️ keep detail). `OnUsage` is stored; `OnSystem` and maintenance callbacks are no-ops; `RequestSudoApproval` always returns false (planned change: [Sudo approval](#-sudo-approval)).
Sources: `internal/telegram/handler.go`

### [ ] Sudo approval
Description: `bridge.json` optional `sudo_password`. When set, startup refuses a file readable by group or others and validates the password (`tools.ValidateSudoPassword`); invalid stops startup. When absent, `RequestSudoApproval` returns error `sudo is not configured for this Telegram bridge: set sudo_password in <path>`. A sudo command sends `🔐 sudo` + command with inline buttons `✅ Yes`, `❌ No`, `♾ Always`; the callback from the allowed chat on that message decides, the message is edited to the result without buttons. Yes/Always return the configured password; Always skips buttons for later sudo commands (one `🔐 sudo ✓ auto: <command>` message) until `/new` or `/exit`. `/stop` while waiting cancels the turn; stale or foreign callbacks are answered and ignored. The password is never typed in chat; secrets stay declined on Telegram.
Acceptance: yes/no/always flows, always skip and reset, `/stop` cancel, missing password error, permission check, stale callback ignored; `telegram-bridge-crud` documents `sudo_password`.
Rationale: a password typed in chat would be stored by Telegram; a 0600 config on the bridge host keeps it local, like API keys.
