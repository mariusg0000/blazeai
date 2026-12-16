// provider/doc.go — adapter-selected provider clients and model role management.
// Handles native OpenAI and Anthropic HTTP communication, streaming responses (SSE),
// tool-call parsing, and token usage reporting for compaction triggers.
// Layer: external API client. Dependencies: internal/config, internal/session.
package provider
