// WHAT: Accumulates Anthropic SSE blocks, local tool calls, and cumulative usage.
// HOW:  Only closed native blocks become replay metadata or executable calls;
// incomplete signed blocks remain excluded on cancellation and errors.
package provider

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/tools"
	usagepkg "github.com/mariusg0000/blazeai/internal/usage"
)

type anthropicUsage struct {
	Input      *int `json:"input_tokens"`
	Output     *int `json:"output_tokens"`
	CacheRead  *int `json:"cache_read_input_tokens"`
	CacheWrite *int `json:"cache_creation_input_tokens"`
}

// merge retains omitted counters and replaces explicitly reported cumulative values.
func (u *anthropicUsage) merge(next *anthropicUsage) *usagepkg.Usage {
	if next == nil {
		return nil
	}
	if next.Input != nil {
		u.Input = next.Input
	}
	if next.Output != nil {
		u.Output = next.Output
	}
	if next.CacheRead != nil {
		u.CacheRead = next.CacheRead
	}
	if next.CacheWrite != nil {
		u.CacheWrite = next.CacheWrite
	}
	var input, output, reads, writes int
	if u.Input != nil {
		input = *u.Input
	}
	if u.Output != nil {
		output = *u.Output
	}
	if u.CacheRead != nil {
		reads = *u.CacheRead
	}
	if u.CacheWrite != nil {
		writes = *u.CacheWrite
	}
	status := "unknown"
	if u.CacheRead != nil || u.CacheWrite != nil {
		status = "miss"
		if reads > 0 {
			status = "hit"
		}
	}
	prompt := input + reads + writes
	return &usagepkg.Usage{PromptTokens: prompt, CompletionTokens: output, TotalTokens: prompt + output, CachedTokens: reads, UncachedInputTokens: input + writes, CacheWriteTokens: writes, CacheStatus: status}
}

type anthropicStreamEvent struct {
	Type         string          `json:"type"`
	Index        *int            `json:"index"`
	ContentBlock json.RawMessage `json:"content_block"`
	Message      *struct {
		Usage *anthropicUsage `json:"usage"`
	} `json:"message"`
	Usage *anthropicUsage `json:"usage"`
	Delta struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		Signature   string `json:"signature"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// anthropicFinishReason maps an Anthropic stop_reason to the portable finish kind.
func anthropicFinishReason(reason string, hasToolCalls bool) string {
	switch reason {
	case "max_tokens":
		return "length"
	case "refusal":
		return "refusal"
	case "tool_use":
		return "tool_calls"
	case "end_turn":
		if hasToolCalls {
			return "tool_calls"
		}
		return "stop"
	case "stop_sequence":
		return "stop"
	case "":
		return ""
	default:
		return reason
	}
}

type anthropicStreamBlock struct {
	fields   map[string]json.RawMessage
	kind     string
	input    []byte
	native   json.RawMessage
	builders map[string]*strings.Builder
}

func (b *anthropicStreamBlock) builder(field string) *strings.Builder {
	if b.builders == nil {
		b.builders = map[string]*strings.Builder{}
	}
	accumulated, ok := b.builders[field]
	if !ok {
		accumulated = &strings.Builder{}
		b.builders[field] = accumulated
	}
	return accumulated
}

func validateAnthropicBlock(raw json.RawMessage) error {
	var block struct {
		Type      string          `json:"type"`
		Text      *string         `json:"text"`
		Thinking  *string         `json:"thinking"`
		Signature *string         `json:"signature"`
		Data      *string         `json:"data"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Input     json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(raw, &block); err != nil {
		return fmt.Errorf("invalid Anthropic content block: %w", err)
	}
	switch block.Type {
	case "text":
		if block.Text == nil {
			return fmt.Errorf("anthropic: text block requires text")
		}
	case "thinking":
		if block.Thinking == nil {
			return fmt.Errorf("anthropic: thinking block requires thinking")
		}
	case "redacted_thinking":
		if block.Data == nil || *block.Data == "" {
			return fmt.Errorf("anthropic: redacted thinking requires data")
		}
	case "tool_use":
		if block.ID == "" || block.Name == "" || !anthropicJSONObject(block.Input) {
			return fmt.Errorf("anthropic: tool_use requires id, name, and object input")
		}
	default:
		return fmt.Errorf("unsupported Anthropic content block %q", block.Type)
	}
	return nil
}

// parseAnthropicSSE shares the existing scanner/idle/cancellation lifecycle,
// retaining native blocks independently of concatenated visible output.
func parseAnthropicSSE(ctx context.Context, reader io.ReadCloser, onContent, onReasoning func(string), onPhase func(StreamPhase), capture *session.RawCapture, idleTimeout time.Duration) (*Response, error) {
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
	var blocks []*anthropicStreamBlock
	defer func() {
		var content, reasoning strings.Builder
		for _, block := range blocks {
			if accumulated := block.builders["text"]; accumulated != nil {
				content.WriteString(accumulated.String())
			}
			if accumulated := block.builders["thinking"]; accumulated != nil {
				reasoning.WriteString(accumulated.String())
			}
			if block.native == nil {
				continue
			}
			if result.Anthropic == nil {
				result.Anthropic = &session.AnthropicReplay{}
			}
			result.Anthropic.Content = append(result.Anthropic.Content, block.native)
			if block.kind == "tool_use" {
				var id, name string
				_ = json.Unmarshal(block.fields["id"], &id)
				_ = json.Unmarshal(block.fields["name"], &name)
				result.ToolCalls = append(result.ToolCalls, tools.ToolCall{ID: id, Name: name, Arguments: block.fields["input"]})
			}
		}
		result.Content = content.String()
		result.Reasoning = reasoning.String()
	}()
	var usage anthropicUsage
	var stopReason string
	started := false
	toolPreparingStarted := false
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
				return result, fmt.Errorf("error reading Anthropic SSE stream: %w", scan.err)
			}
			if scan.eof {
				return result, fmt.Errorf("provider stream ended before completion")
			}
			if !strings.HasPrefix(scan.line, "data:") {
				continue
			}
			data := strings.TrimSpace(strings.TrimPrefix(scan.line, "data:"))
			if capture != nil {
				// Raw capture is debug-only; an Append failure must not fail the turn.
				_ = capture.Append([]byte(data))
			}
			var event anthropicStreamEvent
			if err := json.Unmarshal([]byte(data), &event); err != nil {
				return result, fmt.Errorf("invalid SSE chunk: %w", err)
			}
			switch event.Type {
			case "ping":
				continue
			case "error":
				status := 0
				switch event.Error.Type {
				case "overloaded_error":
					status = 529
				case "rate_limit_error":
					status = 429
				case "api_error":
					status = 500
				default:
					return result, &anthropicStreamError{eventType: event.Error.Type, message: event.Error.Message}
				}
				return result, &RequestRejectedError{StatusCode: status, Body: event.Error.Type + ": " + event.Error.Message, displayPrefix: "Anthropic SSE"}
			case "message_start":
				if started || event.Message == nil {
					return result, fmt.Errorf("invalid Anthropic message_start")
				}
				started = true
				if normalized := usage.merge(event.Message.Usage); normalized != nil {
					result.Usage = normalized
				}
				if onPhase != nil {
					onPhase(PhaseStreaming)
				}
			case "content_block_start", "content_block_delta", "content_block_stop":
				if !started || event.Index == nil || *event.Index < 0 {
					return result, fmt.Errorf("invalid Anthropic block event index")
				}
				index := *event.Index
				if event.Type == "content_block_start" {
					if index != len(blocks) {
						return result, fmt.Errorf("invalid Anthropic block start index %d", index)
					}
					if err := validateAnthropicBlock(event.ContentBlock); err != nil {
						return result, err
					}
					block := &anthropicStreamBlock{}
					if err := json.Unmarshal(event.ContentBlock, &block.fields); err != nil {
						return result, err
					}
					_ = json.Unmarshal(block.fields["type"], &block.kind)
					blocks = append(blocks, block)
					// Even a redacted block or unfinished tool input is semantic data.
					result.anthropicSemantic = true
					for _, name := range []string{"text", "thinking", "signature"} {
						raw, ok := block.fields[name]
						if !ok {
							continue
						}
						var value string
						if err := json.Unmarshal(raw, &value); err != nil {
							continue
						}
						block.builder(name).WriteString(value)
					}
					field := "text"
					callback := onContent
					if block.kind == "thinking" {
						field = "thinking"
						callback = onReasoning
					}
					if block.kind == "text" || block.kind == "thinking" {
						var text string
						_ = json.Unmarshal(block.fields[field], &text)
						if callback != nil && text != "" {
							callback(text)
						}
					}
					if onPhase != nil && (block.kind == "thinking" || block.kind == "redacted_thinking") && onReasoning == nil {
						onPhase(PhaseHiddenReasoning)
					}
					if block.kind == "tool_use" && !toolPreparingStarted {
						toolPreparingStarted = true
						if onPhase != nil {
							onPhase(PhaseToolPreparing)
						}
					}
					continue
				}
				if index >= len(blocks) || blocks[index].native != nil {
					return result, fmt.Errorf("invalid Anthropic block event index %d", index)
				}
				block := blocks[index]
				if event.Type == "content_block_stop" {
					if block.kind == "tool_use" && len(block.input) > 0 {
						block.fields["input"] = json.RawMessage(block.input)
					}
					for name, accumulated := range block.builders {
						block.fields[name] = mustJSON(accumulated.String())
					}
					raw, err := json.Marshal(block.fields)
					if err != nil {
						return result, fmt.Errorf("invalid Anthropic tool input: %w", err)
					}
					if err := validateAnthropicBlock(raw); err != nil {
						return result, err
					}
					block.native = raw
					continue
				}
				field, delta := "", ""
				switch event.Delta.Type {
				case "text_delta":
					if block.kind == "text" {
						field, delta = "text", event.Delta.Text
						block.builder(field).WriteString(delta)
						if onContent != nil {
							onContent(delta)
						}
						if onPhase != nil {
							onPhase(PhaseStreaming)
						}
					}
				case "thinking_delta":
					if block.kind == "thinking" {
						field, delta = "thinking", event.Delta.Thinking
						block.builder(field).WriteString(delta)
						if onReasoning != nil {
							onReasoning(delta)
						}
					}
				case "signature_delta":
					if block.kind == "thinking" {
						field, delta = "signature", event.Delta.Signature
						block.builder(field).WriteString(delta)
					}
				case "input_json_delta":
					if block.kind == "tool_use" {
						block.input = append(block.input, event.Delta.PartialJSON...)
						continue
					}
				}
				if field == "" {
					return result, fmt.Errorf("unsupported Anthropic delta %q for %s", event.Delta.Type, block.kind)
				}
			case "message_delta":
				if !started {
					return result, fmt.Errorf("anthropic: message_delta before message_start")
				}
				if event.Delta.StopReason != "" {
					stopReason = event.Delta.StopReason
				}
				if normalized := usage.merge(event.Usage); normalized != nil {
					result.Usage = normalized
				}
			case "message_stop":
				if !started {
					return result, fmt.Errorf("anthropic: message_stop before message_start")
				}
				hasToolCalls := false
				for _, block := range blocks {
					if block.native == nil {
						return result, fmt.Errorf("anthropic: message stopped with incomplete content block")
					}
					if block.kind == "tool_use" {
						hasToolCalls = true
					}
				}
				result.FinishReason = anthropicFinishReason(stopReason, hasToolCalls)
				return result, nil
			case "":
				return result, fmt.Errorf("invalid Anthropic SSE event: missing type")
			}
		}
	}
}
