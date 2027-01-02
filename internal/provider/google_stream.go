// WHAT: Accumulates Gemini SSE candidate parts, tool calls, usage, and merged replay parts.
// HOW:  Text parts split with thought:true feed reasoning, others feed content;
// consecutive text parts with equal thought flag merge for native replay.
package provider

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/tools"
	usagepkg "github.com/mariusg0000/blazeai/internal/usage"
)

type googleUsageMetadata struct {
	PromptTokenCount        int  `json:"promptTokenCount"`
	CandidatesTokenCount    int  `json:"candidatesTokenCount"`
	ThoughtsTokenCount      int  `json:"thoughtsTokenCount"`
	TotalTokenCount         int  `json:"totalTokenCount"`
	CachedContentTokenCount *int `json:"cachedContentTokenCount"`
}

type googleFunctionCall struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type googlePart struct {
	Text             *string             `json:"text"`
	Thought          bool                `json:"thought"`
	ThoughtSignature string              `json:"thoughtSignature"`
	FunctionCall     *googleFunctionCall `json:"functionCall"`
}

type googleSSEEvent struct {
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
	} `json:"error"`
	Candidates []struct {
		Content struct {
			Parts []json.RawMessage `json:"parts"`
			Role  string            `json:"role"`
		} `json:"content"`
		FinishReason string `json:"finishReason"`
		Index        int    `json:"index"`
	} `json:"candidates"`
	PromptFeedback *struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
	UsageMetadata *googleUsageMetadata `json:"usageMetadata"`
}

// GooglePromptBlockedError reports that Google blocked the prompt before any candidate was produced.
type GooglePromptBlockedError struct {
	Reason string
}

func (e *GooglePromptBlockedError) Error() string {
	return fmt.Sprintf("Google prompt blocked: %s", e.Reason)
}

// googleStreamError reports a Google SSE error event with no numeric status code.
type googleStreamError struct {
	status  string
	message string
}

func (e *googleStreamError) Error() string {
	return fmt.Sprintf("Google SSE error %s: %s", e.status, e.message)
}

// googleFinishReason maps a Gemini finishReason to the portable finish kind.
func googleFinishReason(reason string, hasToolCalls bool) string {
	switch reason {
	case "STOP":
		if hasToolCalls {
			return "tool_calls"
		}
		return "stop"
	case "MAX_TOKENS":
		return "length"
	default:
		return "content_filter"
	}
}

func googleUsageFromMetadata(m *googleUsageMetadata) *usagepkg.Usage {
	if m == nil {
		return nil
	}
	prompt := m.PromptTokenCount
	completion := m.CandidatesTokenCount + m.ThoughtsTokenCount
	total := m.TotalTokenCount
	if total == 0 {
		total = prompt + completion
	}
	cached := 0
	uncached := prompt
	status := "unknown"
	if m.CachedContentTokenCount != nil {
		cached = *m.CachedContentTokenCount
		uncached = prompt - cached
		if uncached < 0 {
			uncached = 0
		}
		status = "miss"
		if cached > 0 {
			status = "hit"
		}
	}
	return &usagepkg.Usage{
		PromptTokens:        prompt,
		CompletionTokens:    completion,
		TotalTokens:         total,
		CachedTokens:        cached,
		UncachedInputTokens: uncached,
		ReasoningTokens:     m.ThoughtsTokenCount,
		CacheStatus:         status,
	}
}

func googleGeneratedCallID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("cannot generate Google tool call id: %w", err)
	}
	return "call_" + hex.EncodeToString(b), nil
}

func googleCompactObjectArgs(raw json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return json.RawMessage(`{}`), nil
	}
	if !anthropicJSONObject(raw) {
		return nil, fmt.Errorf("google: functionCall args must be a JSON object")
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return nil, fmt.Errorf("cannot compact Google functionCall args: %w", err)
	}
	return buf.Bytes(), nil
}

// mergeGooglePart appends or merges a raw part into the replay parts.
// Consecutive text parts with equal thought flag merge (text concatenated,
// other fields preferring the earlier part so a signature is kept).
func mergeGooglePart(merged []map[string]json.RawMessage, raw json.RawMessage) ([]map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return merged, fmt.Errorf("invalid Google part: must be a JSON object")
	}
	textRaw, isText := fields["text"]
	if isText && len(merged) > 0 {
		last := merged[len(merged)-1]
		lastTextRaw, lastIsText := last["text"]
		if lastIsText {
			lastThought := googlePartThought(last)
			thisThought := googlePartThought(fields)
			if lastThought == thisThought {
				var lastText, thisText string
				if err := json.Unmarshal(lastTextRaw, &lastText); err == nil {
					if err := json.Unmarshal(textRaw, &thisText); err == nil {
						last["text"] = mustJSON(lastText + thisText)
						for k, v := range fields {
							if k == "text" {
								continue
							}
							if _, exists := last[k]; !exists {
								last[k] = v
							}
						}
						return merged, nil
					}
				}
			}
		}
	}
	merged = append(merged, fields)
	return merged, nil
}

func googlePartThought(fields map[string]json.RawMessage) bool {
	raw, ok := fields["thought"]
	if !ok {
		return false
	}
	var thought bool
	_ = json.Unmarshal(raw, &thought)
	return thought
}

// parseGoogleSSE shares the Anthropic scanner/idle/cancellation lifecycle.
func parseGoogleSSE(ctx context.Context, reader io.ReadCloser, onContent, onReasoning func(string), onPhase func(StreamPhase), capture *session.RawCapture, idleTimeout time.Duration) (*Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 256*1024), maxSSELineBytes)
	type scanResult struct {
		line string
		err  error
		eof  bool
	}
	scans := make(chan scanResult, 1)
	stop := make(chan struct{})
	defer close(stop)
	defer reader.Close()
	go func() {
		for scanner.Scan() {
			select {
			case scans <- scanResult{line: scanner.Text()}:
			case <-stop:
				return
			}
		}
		select {
		case scans <- scanResult{err: scanner.Err(), eof: true}:
		case <-stop:
		}
	}()
	result := &Response{}
	var merged []map[string]json.RawMessage
	defer func() {
		if len(merged) == 0 {
			return
		}
		if result.Google == nil {
			result.Google = &session.GoogleReplay{}
		}
		result.Google.Parts = result.Google.Parts[:0]
		for _, fields := range merged {
			result.Google.Parts = append(result.Google.Parts, mustJSON(fields))
		}
	}()
	seenFirstEvent := false
	hiddenReasoningStarted := false
	toolPreparingStarted := false
	hasCandidates := false
	idle := time.NewTimer(idleTimeout)
	defer idle.Stop()
	for {
		select {
		case <-ctx.Done():
			return result, ErrAborted
		case <-idle.C:
			return result, fmt.Errorf("provider stream idle timeout after %s with no events", idleTimeout)
		case scan := <-scans:
			if !idle.Stop() {
				select {
				case <-idle.C:
				default:
				}
			}
			idle.Reset(idleTimeout)
			if ctx.Err() != nil {
				return result, ErrAborted
			}
			if scan.err != nil {
				return result, fmt.Errorf("error reading Google SSE stream: %w", scan.err)
			}
			if scan.eof {
				return result, fmt.Errorf("provider stream ended before completion")
			}
			if !strings.HasPrefix(scan.line, "data:") {
				continue
			}
			data := strings.TrimSpace(strings.TrimPrefix(scan.line, "data:"))
			if data == "" || data == "[DONE]" {
				continue
			}
			if capture != nil {
				// Raw capture is debug-only; an Append failure must not fail the turn.
				_ = capture.Append([]byte(data))
			}
			var event googleSSEEvent
			if err := json.Unmarshal([]byte(data), &event); err != nil {
				return result, fmt.Errorf("invalid SSE chunk: %w", err)
			}
			if event.Error != nil {
				if event.Error.Code == 0 {
					return result, &googleStreamError{status: event.Error.Status, message: event.Error.Message}
				}
				body := strings.TrimSpace(event.Error.Status + ": " + event.Error.Message)
				return result, &RequestRejectedError{StatusCode: event.Error.Code, Body: body, displayPrefix: "Google SSE"}
			}
			if !seenFirstEvent {
				seenFirstEvent = true
				if onPhase != nil {
					onPhase(PhaseStreaming)
				}
			}
			if event.UsageMetadata != nil {
				result.Usage = googleUsageFromMetadata(event.UsageMetadata)
			}
			finishReason := ""
			for _, candidate := range event.Candidates {
				hasCandidates = true
				for _, rawPart := range candidate.Content.Parts {
					var part googlePart
					if err := json.Unmarshal(rawPart, &part); err != nil {
						return result, fmt.Errorf("invalid Google part: %w", err)
					}
					var mergeErr error
					merged, mergeErr = mergeGooglePart(merged, rawPart)
					if mergeErr != nil {
						return result, mergeErr
					}
					if part.FunctionCall != nil {
						args, err := googleCompactObjectArgs(part.FunctionCall.Args)
						if err != nil {
							return result, err
						}
						id := part.FunctionCall.ID
						if id == "" {
							id, err = googleGeneratedCallID()
							if err != nil {
								return result, err
							}
						}
						if !toolPreparingStarted {
							toolPreparingStarted = true
							if onPhase != nil {
								onPhase(PhaseToolPreparing)
							}
						}
						result.ToolCalls = append(result.ToolCalls, tools.ToolCall{
							ID:               id,
							Name:             part.FunctionCall.Name,
							Arguments:        args,
							ThoughtSignature: part.ThoughtSignature,
						})
						continue
					}
					if part.Text != nil {
						text := *part.Text
						if part.Thought {
							if onReasoning == nil && !hiddenReasoningStarted {
								hiddenReasoningStarted = true
								if onPhase != nil {
									onPhase(PhaseHiddenReasoning)
								}
							}
							result.Reasoning += text
							if onReasoning != nil && text != "" {
								onReasoning(text)
							}
						} else {
							result.Content += text
							if onContent != nil && text != "" {
								onContent(text)
							}
						}
					}
				}
				if candidate.FinishReason != "" {
					finishReason = googleFinishReason(candidate.FinishReason, len(result.ToolCalls) > 0)
				}
			}
			if finishReason != "" {
				result.FinishReason = finishReason
				return result, nil
			}
			if event.PromptFeedback != nil && event.PromptFeedback.BlockReason != "" && !hasCandidates && len(event.Candidates) == 0 {
				result.FinishReason = "content_filter"
				return result, &GooglePromptBlockedError{Reason: event.PromptFeedback.BlockReason}
			}
		}
	}
}
