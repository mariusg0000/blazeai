// WHAT: Lowers common conversation history and executes native Anthropic Messages.
// HOW:  Uses explicit adapter budgets and API-key authentication; signed native
// assistant blocks are replayed only for their producing model, never guessed.
package provider

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/session"
)

type anthropicMessagesProtocol struct{}

type anthropicRequest struct {
	Model        string                 `json:"model"`
	MaxTokens    int                    `json:"max_tokens"`
	System       string                 `json:"system,omitempty"`
	Messages     []anthropicMessage     `json:"messages"`
	Tools        []anthropicTool        `json:"tools,omitempty"`
	Stream       bool                   `json:"stream"`
	CacheControl *anthropicCacheControl `json:"cache_control,omitempty"`
	OutputConfig *anthropicOutputConfig `json:"output_config,omitempty"`
}

type anthropicCacheControl struct {
	Type string `json:"type"`
}

type anthropicOutputConfig struct {
	Effort string `json:"effort"`
}

type anthropicMessage struct {
	Role    string            `json:"role"`
	Content []json.RawMessage `json:"content"`
}

type anthropicTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

func (anthropicMessagesProtocol) ID() string { return config.ProtocolAnthropicMessages }

func (anthropicMessagesProtocol) Validate(req Request) error {
	definition := req.Model.Definition
	if definition.Protocol != config.ProtocolAnthropicMessages {
		return fmt.Errorf("request protocol must be %q", config.ProtocolAnthropicMessages)
	}
	if definition.Anthropic == nil || definition.Anthropic.MaxTokens <= 0 {
		return fmt.Errorf("anthropic-messages requires positive anthropic max_tokens")
	}
	if definition.OpenAIChat != nil || definition.Responses != nil {
		return fmt.Errorf("anthropic-messages prohibits openai_chat and responses variants")
	}
	if len(req.ProviderOptions) != 0 {
		return fmt.Errorf("anthropic-messages does not support provider options")
	}
	if len(req.Tools) > 0 && !definition.Capabilities.Tools {
		return fmt.Errorf("model does not support tools")
	}
	return nil
}

func (p anthropicMessagesProtocol) Lower(req Request) (any, error) {
	if err := p.Validate(req); err != nil {
		return nil, err
	}
	if req.Model.Name == "" || req.Model.ID == "" {
		return nil, fmt.Errorf("anthropic: model name and identifier are required")
	}
	native := anthropicRequest{Model: req.Model.Name, MaxTokens: req.Model.Definition.Anthropic.MaxTokens, Stream: req.Stream, CacheControl: &anthropicCacheControl{Type: "ephemeral"}}
	if req.ReasoningLevel != "" {
		native.OutputConfig = &anthropicOutputConfig{Effort: req.ReasoningLevel}
	}
	var systems []string
	for _, message := range req.Messages {
		role := message.Role
		var blocks []json.RawMessage
		var err error
		switch role {
		case "system":
			text, ok := message.Content.(string)
			if !ok {
				return nil, fmt.Errorf("anthropic: system content must be text")
			}
			if text != "" {
				systems = append(systems, text)
			}
			continue
		case "user":
			blocks, err = anthropicContent(message.Content)
		case "assistant":
			if message.Anthropic != nil && message.Anthropic.ModelID == req.Model.ID {
				for _, block := range message.Anthropic.Content {
					if err := validateAnthropicBlock(block); err != nil {
						return nil, fmt.Errorf("invalid Anthropic replay: %w", err)
					}
				}
				blocks = append(blocks, message.Anthropic.Content...)
				break
			}
			blocks, err = anthropicContent(message.Content)
			if err != nil {
				break
			}
			calls, decodeErr := decodeOpenAIToolCalls(message.ToolCalls)
			if decodeErr != nil {
				return nil, decodeErr
			}
			for _, call := range calls {
				if call.ID == "" || call.Function.Name == "" || !anthropicJSONObject(json.RawMessage(call.Function.Arguments)) {
					return nil, fmt.Errorf("invalid Anthropic tool call %q: id, name, and object input are required", call.ID)
				}
				blocks = append(blocks, mustJSON(map[string]any{"type": "tool_use", "id": call.ID, "name": call.Function.Name, "input": json.RawMessage(call.Function.Arguments)}))
			}
		case "tool":
			if message.ToolCallID == "" {
				return nil, fmt.Errorf("anthropic: tool result requires tool_call_id")
			}
			content, contentErr := anthropicContent(message.Content)
			if contentErr != nil {
				return nil, contentErr
			}
			result := map[string]any{"type": "tool_result", "tool_use_id": message.ToolCallID}
			if text, ok := message.Content.(string); ok {
				result["content"] = text
			} else if len(content) > 0 {
				result["content"] = content
			}
			blocks = []json.RawMessage{mustJSON(result)}
			role = "user"
		default:
			return nil, fmt.Errorf("unsupported Anthropic message role %q", role)
		}
		if err != nil {
			return nil, err
		}
		if len(blocks) == 0 {
			continue
		}
		// Multiple tool results belong to the same native user turn.
		if n := len(native.Messages); n > 0 && native.Messages[n-1].Role == role {
			native.Messages[n-1].Content = append(native.Messages[n-1].Content, blocks...)
		} else {
			native.Messages = append(native.Messages, anthropicMessage{Role: role, Content: blocks})
		}
	}
	if len(native.Messages) == 0 {
		return nil, fmt.Errorf("anthropic: request requires conversation messages")
	}
	native.System = strings.Join(systems, "\n\n")
	for _, tool := range req.Tools {
		if tool.Type != "function" || tool.Function.Name == "" || !anthropicJSONObject(tool.Function.Parameters) {
			return nil, fmt.Errorf("anthropic: tool requires function name and object input_schema")
		}
		native.Tools = append(native.Tools, anthropicTool{Name: tool.Function.Name, Description: tool.Function.Description, InputSchema: tool.Function.Parameters})
	}
	return native, nil
}

func anthropicJSONObject(raw json.RawMessage) bool {
	var object map[string]json.RawMessage
	return json.Unmarshal(raw, &object) == nil && object != nil
}

// anthropicContent handles both persisted untyped blocks and typed image inputs
// from secondary clients, without silently stringifying unsupported content.
func anthropicContent(content any) ([]json.RawMessage, error) {
	if content == nil {
		return nil, nil
	}
	if text, ok := content.(string); ok {
		if text == "" {
			return nil, nil
		}
		return []json.RawMessage{mustJSON(map[string]string{"type": "text", "text": text})}, nil
	}
	raw, err := json.Marshal(content)
	if err != nil {
		return nil, fmt.Errorf("cannot encode Anthropic content: %w", err)
	}
	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL *struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return nil, fmt.Errorf("invalid Anthropic content: %w", err)
	}
	blocks := make([]json.RawMessage, 0, len(parts))
	for _, part := range parts {
		switch part.Type {
		case "text":
			if part.Text == "" {
				return nil, fmt.Errorf("anthropic: text block is empty")
			}
			blocks = append(blocks, mustJSON(map[string]string{"type": "text", "text": part.Text}))
		case "image_url":
			if part.ImageURL == nil {
				return nil, fmt.Errorf("anthropic: image requires image_url")
			}
			source, err := anthropicImageSource(part.ImageURL.URL)
			if err != nil {
				return nil, err
			}
			blocks = append(blocks, mustJSON(map[string]any{"type": "image", "source": source}))
		default:
			return nil, fmt.Errorf("unsupported Anthropic content type %q", part.Type)
		}
	}
	return blocks, nil
}

func anthropicImageSource(value string) (map[string]string, error) {
	if strings.HasPrefix(value, "data:") {
		header, data, ok := strings.Cut(strings.TrimPrefix(value, "data:"), ",")
		media, encoded := strings.CutSuffix(header, ";base64")
		if !ok || !encoded || data == "" {
			return nil, fmt.Errorf("invalid Anthropic base64 image source")
		}
		switch media {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
		default:
			return nil, fmt.Errorf("unsupported Anthropic image media type %q", media)
		}
		if _, err := base64.StdEncoding.DecodeString(data); err != nil {
			return nil, fmt.Errorf("invalid Anthropic image data: %w", err)
		}
		return map[string]string{"type": "base64", "media_type": media, "data": data}, nil
	}
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Hostname() == "" {
		return nil, fmt.Errorf("invalid Anthropic image URL %q", value)
	}
	return map[string]string{"type": "url", "url": value}, nil
}

// streamAnthropic uses the same client, capture, headers, and retry boundary as
// the existing dialects, but never substitutes their auth or request formats.
func (c *Client) streamAnthropic(ctx context.Context, body anthropicRequest, onContent, onReasoning func(string), onPhase func(StreamPhase)) (*Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if c.APIKey == "" {
		return nil, fmt.Errorf("anthropic: request requires API key")
	}
	if onPhase != nil {
		onPhase(PhaseConnecting)
	}
	var capture *session.RawCapture
	if c.RawCaptureFolder != "" {
		var err error
		capture, err = session.NewRawCapture(c.RawCaptureFolder, "llm-raw.json")
		if err != nil {
			return nil, fmt.Errorf("cannot create raw capture: %w", err)
		}
		defer capture.Close()
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("cannot marshal Anthropic request: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.Endpoint, "/")+"/messages", bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("cannot create Anthropic request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "text/event-stream")
	request.Header.Set("x-api-key", c.APIKey)
	request.Header.Set("anthropic-version", "2023-06-01")
	if err := c.setProviderHeaders(request); err != nil {
		return nil, err
	}
	response, err := c.HTTP.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return &Response{}, ErrAborted
		}
		return nil, fmt.Errorf("anthropic: request failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		body, err := readErrorExcerpt(response.Body)
		if err != nil {
			return nil, fmt.Errorf("anthropic returned status %d: cannot read error response body: %w", response.StatusCode, err)
		}
		return nil, &RequestRejectedError{StatusCode: response.StatusCode, Body: body, displayPrefix: "Anthropic"}
	}
	if onPhase != nil {
		onPhase(PhaseWaitingFirstEvent)
	}
	result, err := parseAnthropicSSE(ctx, response.Body, onContent, onReasoning, onPhase, capture, c.idleTimeout)
	if result != nil && result.Anthropic != nil {
		result.Anthropic.ModelID = c.modelRef.ID
	}
	return result, err
}
