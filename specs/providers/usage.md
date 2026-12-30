# Provider clients and usage

WHAT: Execute the adapter-declared native provider dialect and report normalized usage.
HOW: Lower portable history at the protocol boundary; retain model-scoped native blocks separately; share one transport, retry, and SSE machinery across protocols. Anthropic details: [anthropic](anthropic.md).

## Scope
Client construction, shared streaming and retry, OpenAI Chat, OpenAI Responses (API key and ChatGPT OAuth), Google generateContent, OAuth authorization, usage normalization. No protocol or capability negotiation.

## Requirements

### [X] Client construction
`NewClient(cfg, modelID)`: validate `provider/model` → resolve provider by display prefix → `ResolveModelAdapter` (user adapters, then the validated catalog; no match is `ModelCatalogEntryMissingError`) → protocol solely from the resolved definition (`openai-chat`, `openai-responses`, `openai-responses-api`, `anthropic-messages`, `google-generate-content`; anything else is an error). A catalog-composed `endpoint` becomes the client's base URL; user-adapter definitions without one keep the provider endpoint. The OAuth credential is copied into the client and refreshes persist through the config save closure. `NewClientForProvider` records the account `providerName` (OAuth write-back only) and the `effectiveUpstream` (header decisions). `SetResponsesIdentity` sets session/thread/window identity and installation id `blazeai`; the session value also serves as the opencode-go identity. `NewClientRaw`/`NewOAuthClientRaw` serve first-run and model listing.
Sources: `internal/provider/provider.go`, `internal/provider/openai_oauth.go`

### [X] Streaming, headers, timeouts, retry, SSE
- `StreamWithPhase`: provider-neutral request → `Validate` → `Lower` → native transport. Non-2xx → `RequestRejectedError{status, body}`. All transports share `streamWithRetry`.
- Provider headers (`setProviderHeaders`, every attempt): the header name is the catalog `session_header` when present, else `x-opencode-session` iff the effective upstream is `opencode-go`. When a header applies, the preconfigured `SessionID` is required; empty fails locally before any HTTP (no retry). The identity is derived from the session folder without exposing paths or secrets; see [cache identity](../sessions/storage.md#x-usage-report-and-cache-identity). `User-Agent: blazeai/<version>` (build version without the leading `v`, [build and version](../platform/architecture.md#x-build-and-version)) is sent iff the effective upstream is `opencode-go`. The Codex OAuth route keeps its own headers.
- Timeouts: connect 10 s, TLS 10 s, response header 60 s, stream idle 180 s (reset per event); a user adapter `idle_timeout_seconds` replaces header and idle values ([timeouts](timeouts.md)); `Client.StreamPhaseTimeout` exposes the per-phase budget. Phases: connecting, waiting_first_event, hidden_reasoning, streaming.
- Retry: up to 3 attempts, only when no semantic data was received and the error is retryable (idle timeout, EOF, network timeout, temporary DNS failure, connection reset or aborted, HTTP 408/429/5xx); backoff (n+1) s.
- SSE: scanner buffer starts at 256 KiB, per-line cap 8 MiB (`maxSSELineBytes`); OpenAI Chat ends at `[DONE]`, Responses at `response.completed`, Anthropic at `message_stop`, Google at a candidate `finishReason` (or `promptFeedback.blockReason` without candidates); EOF before completion and malformed JSON are explicit errors; the reader goroutine is released on return.
- Raw capture: when a capture folder is set, every SSE data payload is appended verbatim to `llm-raw.json` (0600, truncated on open).
Sources: `internal/provider/provider.go`, `internal/session/raw_capture.go`

### [X] OpenAI Chat lowering
`openAIChatProtocol.Lower` builds an explicit wire view instead of marshaling session messages: `Message.Name` never reaches the wire. Stored `reasoning_details` are resent verbatim only for the same producing model and only when `include_reasoning_content` is true; reasoning fields are otherwise stripped. `stream_options.include_usage` is emitted when `include_stream_usage`. An assistant message with tool calls and empty content sends `"content": ""`. Native replay metadata of other dialects never reaches Chat.
Sources: `internal/provider/openai_chat_protocol.go`

### [X] OpenAI Responses API (API key)
POST `{endpoint}/responses` with bearer auth, JSON content type, `Accept: text/event-stream`; no Codex headers or metadata, no lite header, no `prompt_cache_key` (opencode-go adds its identity headers). Body: `model`, `input` (system messages joined by `\n\n` as the first `developer` item; no `instructions` field), top-level `tools` (`strict` false), `store: false`, `stream`, and `include: ["reasoning.encrypted_content"]` only when the model has reasoning. No `tool_choice`, `parallel_tool_calls`, `reasoning`, `text`, `service_tier`, or `client_metadata`. Errors use display prefix "OpenAI Responses". Streaming reuses the shared Responses parser.
Rationale: Probes through the ChatGPT subscription showed the system prompt billed uncached on every request when sent as `instructions` on gpt-6.2-sol, while the same text as a first `developer` message was served from cache. The probes support the documented placement of `instructions` after the conversation from GPT-6.2, but do not confirm it for every model or endpoint. All Responses models use the developer shape; no model gets an exception.
Sources: `internal/provider/openai_responses_api.go`

### [X] ChatGPT Responses (OAuth, Codex)
Endpoint `https://chatgpt.com/backend-api/codex` (+`/responses`); headers Originator/User-Agent `codex_cli_rs/<client_version>` (catalog `client_version`; missing is an error before any request), `OpenAI-Beta: responses=experimental`, `ChatGPT-Account-Id`. Normal request: `tool_choice` auto, `parallel_tool_calls` true, `store` false, include `reasoning.encrypted_content`, text verbosity low, system messages as the first `developer` input item (no `instructions` field; see the rationale under OpenAI Responses API above). The lite variant (`responses.lite` from the catalog) adds the lite header and version, `parallel_tool_calls` false, reasoning context `all_turns`, and tools and system messages as developer input items. Access token refresh is mutex-serialized, reused until 30 s before expiry, preserves id/refresh/account ids, and persists through `OAuthStore`.
Sources: `internal/provider/openai_responses.go`

### [X] Responses reasoning replay
Both Responses dialects share `parseChatGPTSSE`: complete reasoning items are captured raw on `response.output_item.done`, persisted model-scoped as `Message.ResponsesReplay`, and resent verbatim, before the portable fields, for the producing model. Without same-model items, the legacy single `reasoning_encrypted_content` string still yields a synthetic reasoning item, so older sessions keep working.
Sources: `internal/provider/openai_responses.go`, `internal/provider/openai_responses_api.go`

### [X] Google generateContent
API-key adapter, no protocol variant, streaming only. POST `{endpoint}/models/{model}:streamGenerateContent?alt=sse` with `x-goog-api-key` (missing key is an error); the model is not in the body. Lowering: system/developer texts joined into `systemInstruction`; user text and data-URL images (`inlineData`; other image URLs are errors) as parts; consecutive tool results grouped into one user entry of `functionResponse{name,id,response:{result}}` resolved from earlier assistant calls (unknown `tool_call_id` errors); tools as `functionDeclarations` with `parametersJsonSchema`; `thinkingConfig.includeThoughts` always, plus `thinkingLevel` when a level is selected. Replay: `Message.Google` parts are resent verbatim only for the producing model and only for assistant messages after the last user message; other assistant messages lower portably, function calls carrying the placeholder thought signature `skip_thought_signature_validator`. `parseGoogleSSE` maps thought text to reasoning, text to content, `functionCall` parts to tool calls (generated `call_<hex>` id when absent, signature preserved), merges consecutive same-thought text parts into the replay parts, counts thought tokens as completion and reasoning tokens, and maps finish reasons STOP→stop/tool_calls, MAX_TOKENS→length, anything else (including a blocked prompt) → content_filter.
Sources: `internal/provider/google_generate_content.go`, `internal/provider/google_stream.go`

### [X] OAuth authorization flow
PKCE S256, 32-byte state, loopback listener `127.0.0.1:1455`, redirect `/auth/callback`; scopes `openid profile email offline_access api.connectors.read api.connectors.invoke`; token exchange requires `id_token`; optional API-key token exchange (only 401 tolerated); account id from JWT claims; 5-minute wait. Canonical account: name `openai-chatgpt-oauth`, alias `openai-gpt`, no upstream; additional accounts use `upstream: openai-chatgpt-oauth` ([aliases](aliases.md)).
Sources: `internal/provider/openai_oauth.go`

### [X] Usage normalization
`usage.Extract(raw)`: usage at `usage` or `response.usage`; input = `prompt_tokens`|`input_tokens`; output = `completion_tokens`|`output_tokens`; cached from `input_tokens_details`/`prompt_tokens_details.cached_tokens`, else `prompt_cache_hit_tokens`; uncached = `prompt_cache_miss_tokens` else input − cached; `cache_write_tokens`; reasoning = max of completion/output details; cache status hit (cached > 0) / miss (cache metadata, zero) / unknown. The runtime reports `OnUsage(prompt, cached, uncached)` per response and `RecordUsage` aggregates into `token-usage.json`.
Sources: `internal/usage/usage.go`, `internal/session/usage.go`

### [X] Missing stream usage is an error
An `openai-chat` stream for a definition with `include_stream_usage` that completes without a usage object fails with `model <id> returned no usage although include_stream_usage is set; the server must support stream_options.include_usage`; the error is not retried. Definitions without the flag and other protocols are unchanged.
Rationale: without usage there is no baseline, so the context estimate and the compaction trigger never run; a missing report must fail visibly instead of letting the context grow until the server truncates or rejects it.
Sources: `internal/provider/provider.go`

## Constraints
Local fixtures establish wire behavior, not live-provider acceptance. A successful live opencode-go Chat and Responses request after the session-identity fix was not verified in this record.
