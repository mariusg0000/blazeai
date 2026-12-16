# Anthropic Messages

WHAT: Native Anthropic Messages execution for API-key providers.
HOW: The dialect is selected from validated adapter metadata; the common request/response boundary is translated; signed native assistant blocks are stored separately from portable history and replayed immutably for the same model. Shared transport, timeouts, and retry: [usage](usage.md).

## Scope
Adapter contract, request and auth, tool lowering, streaming, native replay, usage. Excludes provider-hosted tools, prices, new dependencies, and live verification.

## Requirements

### [X] Explicit adapter contract
An `anthropic-messages` model requires API-key auth and an `anthropic` option block with a positive integer `max_tokens`, and no `openai_chat` or `responses` variant; other protocols reject the block. Remote options resolve model override, then provider default; a missing value is an error, not a default. Declared `reasoning_levels` are allowed: the selected level is sent as top-level `output_config.effort`, and every request carries top-level `cache_control: {"type": "ephemeral"}`. No `thinking` controls, temperature, or beta headers.
Rationale: Anthropic requires `max_tokens`, and a reasoning flag alone does not establish a supported effort mapping for a proxy-served model.
Sources: `internal/config/config.go`, `internal/config/model_catalog.go`

### [X] Native request and authentication
POST `{effective endpoint}/messages` (catalog-composed endpoint, else local) with `x-api-key`, `anthropic-version: 2023-06-01`, JSON content type, SSE accept; no bearer or Codex headers. System messages go to the top-level `system`; ordered user text and images become native text and URL/base64 image sources; local function schemas become `input_schema`. Unsupported content and invalid images or arguments fail before HTTP; caller history and tools are not mutated. The same client serves main and summary calls.
Sources: `internal/provider/anthropic_messages.go`

### [X] Local tools and portable history
Portable calls become `tool_use` blocks with object-valued input and stable IDs; results become user `tool_result` blocks with exact IDs; adjacent same-role messages are grouped, including all results of a multi-tool round. Invalid argument JSON or non-object input is an explicit error. Tools execute in the runtime. History from another dialect lowers to text/tools without fabricated signatures.
Sources: `internal/provider/anthropic_messages.go`

### [X] Native streaming and failure boundaries
`parseAnthropicSSE` assembles text, thinking/signature, redacted thinking, and multiple tool blocks by index; pings are keep-alives, unknown event names are extension points; unsupported block/delta kinds, inconsistent events, invalid object input, and missing completion fail explicitly. Only closed valid blocks become replay metadata and executable calls. Cancellation closes the reader, returns `ErrAborted`, and keeps visible output plus completed blocks; an unfinished signed-thinking block is never persisted. Native semantic output prohibits retry; data-free transient HTTP/SSE failures use the shared retry policy; SSE error type/message stay visible in `RequestRejectedError`.
Sources: `internal/provider/anthropic_stream.go`

### [X] Immutable native replay and session isolation
Assistant responses carry optional model-scoped metadata: the producing model and its ordered native blocks (thinking text, signatures, redacted payloads, text, tool uses), saved alongside portable fields. Same-model history replays the native blocks exactly once, never duplicating portable text or tools; signed blocks are never edited. A different model identifier uses only portable history (a declared cross-model conversion, not a request fallback). OpenAI and Google requests exclude Anthropic metadata. Compaction and sanitization keep or drop whole messages and tool rounds. Sessions without the metadata keep their shape; no migration. See [sessions](../sessions/compaction.md).
Rationale: thinking signatures authenticate an unchanged native block, and interleaved native ordering cannot be rebuilt from concatenated reasoning plus a separate tool-call array.
Sources: `internal/session/session.go`, `internal/provider/anthropic_messages.go`

### [X] Cumulative usage and cache accounting
Usage from `message_start` and `message_delta` merges by field (absent fields keep earlier values); output is cumulative and replaces earlier output, never summed. Prompt = input + cache-read + cache-write; completion = output; total = prompt + completion; cached = cache-read; uncached = input + cache-write. Cache status is unknown without cache metadata, otherwise hit for positive reads and miss for zero reads.
Sources: `internal/provider/anthropic_stream.go`, `internal/usage/usage.go`
