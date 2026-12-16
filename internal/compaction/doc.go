// compaction/doc.go — rolling summary compaction for long sessions.
// Triggers on provider-reported prompt_tokens reaching maxContextTokens, summarizes the exact
// sent payload into a single summary.md with byte-bounded retries.
// Layer: context management. Dependencies: internal/session, internal/provider, internal/prompt.
package compaction
