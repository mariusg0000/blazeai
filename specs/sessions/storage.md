# Session storage

WHAT: Persist portable conversation history and provider-owned continuation metadata, one folder per session.
HOW: Signed native blocks stay immutable and separate from scalar reasoning; protocol lowering decides same-model replay. Every write is atomic ([atomic writes](../platform/atomic-writes.md)).

## Scope
Session folder layout, message format, sanitization, resume and naming, usage records.

## Requirements

### [X] Session folder and message format
- One folder per session: `app_home/projects/<project>/sessions/<YYYYMMDD-HHMMSS>-<4-byte hex>/session.json` (folders 0700, file 0600, indefinite retention). `Session{messages, closed_cleanly}`.
- `Message` JSON: role, content, reasoning_content, reasoning_encrypted_content, tool_calls, tool_call_id, name, and optional model-scoped replay blocks: `reasoning_details` {model_id, items} (OpenAI Chat), `responses_replay` {model_id, items}, `anthropic` {model_id, content}, `google` {model_id, parts}. `Message.Name` stays persisted; OpenAI Chat lowering drops it only from its outbound copy.
- Replay blocks are raw provider values stored with the producing model; they are never edited, and lowering resends them only for the same model ([usage](../providers/usage.md), [anthropic](../providers/anthropic.md)). A Google-only or metadata-only response counts as persistable output. Sessions without these fields need no migration.
- Every append saves the full file (JSON, no HTML escaping, indented). `Close()` sets `closed_cleanly`; `Reset()` (Telegram `/new`) empties messages; console `/new` closes the session and the next message creates a new one.
Sources: `internal/session/session.go`

### [X] Sanitization
At the start of every `RunTurn` iteration: orphan tool messages are dropped; for each assistant with tool calls only matching, non-duplicate results are kept; a missing expected result truncates history from that assistant onward. Whole messages and complete tool rounds are kept or removed; native payloads are never edited.
Sources: `internal/session/session.go` (`Sanitize`)

### [X] Resume and auto-naming
- `-c` resumes the newest session with `closed_cleanly` (`ErrNoCleanSession`); `-r` the newest regardless (`ErrNoSessions`); by folder mtime.
- Auto-naming (`Session.AutoName`, no LLM call): right after the first assistant message with text or a tool `purpose` of a fresh or reset session is persisted (never on resume or after compaction), a `<YYYYMMDD-HHMMSS>-<hex8>` folder becomes `…-<slug>`. Slug = first non-empty line of the first user message + that assistant text (else the tool-call `purpose`; with neither, wait for the next assistant message), lowercased, letters and digits kept, other runs → `-`, cut at 48 runes (fits the 75-char splash resume line), edge dashes trimmed. No rename when the line is empty or starts with `/`, the slug is empty, or the folder is not a random-name folder (workers, daemons). After Telegram `/new` the next first message replaces the slug. On rename the old folder path is rewritten in message text and tool-call arguments (not in replay blocks) and the provider identity and raw-capture folder are re-derived.
Sources: `internal/session/session.go`, `internal/runtime/runtime.go` (`nameSession`)

### [X] Usage report and cache identity
`token-usage.json`: per-session aggregate per model (requests; prompt, completion, total, cached, cache_write, reasoning, uncached tokens; cache hits/misses/unknown; last_updated); temp + rename write; a parse error is an error, not a reset; for personal inspection only, never used for runtime decisions. `CacheKeyForSession` hashes the folder path with SHA-256 after removing the auto-naming slug from a random main-session folder name. The prompt-cache and provider session identity stays stable across auto-naming and resume without exposing filesystem details. Other folder names are hashed unchanged.
Sources: `internal/session/usage.go`

### [ ] Opinion mark on messages
Description: `Message` gains an optional `opinion` object `{model, final, followup}` marking an advisor second opinion stored as a user message ([second opinion](../runtime/second-opinion.md)). The text stays raw; markers are a prompt-build concern, never stored. Absent on every other message; sessions written before the field load with the mark absent and need no migration.
Acceptance: a session round-trip preserves the mark exactly; messages without it serialize without the field.
