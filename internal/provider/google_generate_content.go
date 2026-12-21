// WHAT: Lowers common conversation history and executes native Gemini generateContent.
// HOW:  Uses API-key authentication and streaming SSE; model-scoped native parts are
// replayed verbatim only for the producing model in the current turn, never guessed.
package provider

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	neturl "net/url"
	"strings"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/session"
)

const googleSkipThoughtSignature = "skip_thought_signature_validator"

type googleGenerateContentProtocol struct{}

type googleRequest struct {
	SystemInstruction *googleContent         `json:"systemInstruction,omitempty"`
	Contents          []googleContent        `json:"contents"`
	Tools             []googleTool           `json:"tools,omitempty"`
	GenerationConfig  googleGenerationConfig `json:"generationConfig"`
}

type googleGenerationConfig struct {
	ThinkingConfig googleThinkingConfig `json:"thinkingConfig"`
}

type googleThinkingConfig struct {
	IncludeThoughts bool   `json:"includeThoughts"`
	ThinkingLevel   string `json:"thinkingLevel,omitempty"`
}

type googleContent struct {
	Role  string            `json:"role,omitempty"`
	Parts []json.RawMessage `json:"parts"`
}

type googleTool struct {
	FunctionDeclarations []googleFunctionDeclaration `json:"functionDeclarations"`
}

type googleFunctionDeclaration struct {
	Name                 string          `json:"name"`
	Description          string          `json:"description,omitempty"`
	ParametersJSONSchema json.RawMessage `json:"parametersJsonSchema"`
}

func (googleGenerateContentProtocol) ID() string { return config.ProtocolGoogleGenerateContent }

func (googleGenerateContentProtocol) Validate(req Request) error {
	definition := req.Model.Definition
	if definition.Protocol != config.ProtocolGoogleGenerateContent {
		return fmt.Errorf("request protocol must be %q", config.ProtocolGoogleGenerateContent)
	}
	if definition.OpenAIChat != nil || definition.Responses != nil || definition.Anthropic != nil {
		return fmt.Errorf("google-generate-content prohibits openai_chat, responses and anthropic variants")
	}
	if req.Model.Name == "" {
		return fmt.Errorf("google: model name is required")
	}
	if !req.Stream {
		return fmt.Errorf("google-generate-content requires streaming")
	}
	if len(req.Tools) > 0 && !definition.Capabilities.Tools {
		return fmt.Errorf("model does not support tools")
	}
	return nil
}

func (p googleGenerateContentProtocol) Lower(req Request) (any, error) {
	if err := p.Validate(req); err != nil {
		return nil, err
	}
	native := googleRequest{
		GenerationConfig: googleGenerationConfig{ThinkingConfig: googleThinkingConfig{IncludeThoughts: true, ThinkingLevel: req.ReasoningLevel}},
	}
	lastUser := -1
	for i, message := range req.Messages {
		if message.Role == "user" {
			lastUser = i
		}
	}
	// Tool-call names by ID from earlier assistant messages in this request.
	toolNames := make(map[string]string)

	var systems []string
	for i := 0; i < len(req.Messages); i++ {
		message := req.Messages[i]
		switch message.Role {
		case "system", "developer":
			text, err := googleMessageText(message.Content)
			if err != nil {
				return nil, fmt.Errorf("google: %s content must be text: %w", message.Role, err)
			}
			if text != "" {
				systems = append(systems, text)
			}
		case "user":
			parts, err := googleUserParts(message.Content)
			if err != nil {
				return nil, err
			}
			if len(parts) == 0 {
				continue
			}
			native.Contents = append(native.Contents, googleContent{Role: "user", Parts: parts})
		case "assistant":
			calls, err := decodeOpenAIToolCalls(message.ToolCalls)
			if err != nil {
				return nil, err
			}
			for _, call := range calls {
				if call.ID != "" && call.Function.Name != "" {
					toolNames[call.ID] = call.Function.Name
				}
			}
			var parts []json.RawMessage
			if message.Google != nil && message.Google.ModelID == req.Model.ID && i > lastUser {
				for _, part := range message.Google.Parts {
					if !googleIsJSONObject(part) {
						return nil, fmt.Errorf("invalid Google replay part: must be a JSON object")
					}
					parts = append(parts, part)
				}
			} else {
				text, err := googleMessageText(message.Content)
				if err != nil {
					return nil, err
				}
				if text != "" {
					parts = append(parts, mustJSON(map[string]string{"text": text}))
				}
				for _, call := range calls {
					if call.Function.Name == "" {
						return nil, fmt.Errorf("google: tool call requires a function name")
					}
					args := json.RawMessage(call.Function.Arguments)
					if !anthropicJSONObject(args) {
						return nil, fmt.Errorf("google: tool call %q arguments must be a JSON object", call.ID)
					}
					functionCall := map[string]any{"name": call.Function.Name, "args": args}
					if call.ID != "" {
						functionCall["id"] = call.ID
					}
					parts = append(parts, mustJSON(map[string]any{
						"functionCall":     functionCall,
						"thoughtSignature": googleSkipThoughtSignature,
					}))
				}
			}
			if len(parts) == 0 {
				continue
			}
			native.Contents = append(native.Contents, googleContent{Role: "model", Parts: parts})
		case "tool":
			// Consecutive tool messages group into one user content entry.
			parts := []json.RawMessage{}
			j := i
			for ; j < len(req.Messages); j++ {
				toolMsg := req.Messages[j]
				if toolMsg.Role != "tool" {
					break
				}
				name, ok := toolNames[toolMsg.ToolCallID]
				if toolMsg.ToolCallID == "" || !ok {
					return nil, fmt.Errorf("google: tool result references unknown tool_call_id %q", toolMsg.ToolCallID)
				}
				text, inlineParts, err := googleToolResultParts(toolMsg.Content)
				if err != nil {
					return nil, err
				}
				parts = append(parts, mustJSON(map[string]any{
					"functionResponse": map[string]any{
						"name":     name,
						"id":       toolMsg.ToolCallID,
						"response": map[string]any{"result": text},
					},
				}))
				parts = append(parts, inlineParts...)
			}
			i = j - 1
			native.Contents = append(native.Contents, googleContent{Role: "user", Parts: parts})
		default:
			return nil, fmt.Errorf("unsupported Google message role %q", message.Role)
		}
	}
	if len(native.Contents) == 0 {
		return nil, fmt.Errorf("google: request requires conversation messages")
	}
	if joined := strings.Join(systems, "\n\n"); joined != "" {
		native.SystemInstruction = &googleContent{Parts: []json.RawMessage{mustJSON(map[string]string{"text": joined})}}
	}
	for _, tool := range req.Tools {
		if tool.Type != "function" || tool.Function.Name == "" {
			return nil, fmt.Errorf("google: tool requires function name")
		}
		params := tool.Function.Parameters
		if len(bytes.TrimSpace(params)) == 0 || string(bytes.TrimSpace(params)) == "null" {
			return nil, fmt.Errorf("google: tool %q parameters are empty", tool.Function.Name)
		} else if !anthropicJSONObject(params) {
			return nil, fmt.Errorf("google: tool %q parameters must be a JSON object schema", tool.Function.Name)
		}
		native.Tools = append(native.Tools, googleTool{FunctionDeclarations: []googleFunctionDeclaration{{
			Name:                 tool.Function.Name,
			Description:          tool.Function.Description,
			ParametersJSONSchema: params,
		}}})
	}
	return native, nil
}

func googleIsJSONObject(raw json.RawMessage) bool {
	var object map[string]json.RawMessage
	return json.Unmarshal(raw, &object) == nil && object != nil
}

// googleMessageText extracts plain text from string or text-part content.
func googleMessageText(content any) (string, error) {
	if content == nil {
		return "", nil
	}
	if text, ok := content.(string); ok {
		return text, nil
	}
	raw, err := json.Marshal(content)
	if err != nil {
		return "", fmt.Errorf("cannot encode Google content: %w", err)
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", fmt.Errorf("invalid Google content: %w", err)
	}
	texts := make([]string, 0, len(parts))
	for _, part := range parts {
		if part.Type != "text" {
			return "", fmt.Errorf("unsupported Google content type %q", part.Type)
		}
		texts = append(texts, part.Text)
	}
	return strings.Join(texts, "\n"), nil
}

// googleToolResultParts lowers tool content: text parts joined with "\n"
// become the functionResponse result; each image_url part becomes an
// inlineData part following the functionResponse part.
func googleToolResultParts(content any) (string, []json.RawMessage, error) {
	if content == nil {
		return "", nil, nil
	}
	if text, ok := content.(string); ok {
		return text, nil, nil
	}
	raw, err := json.Marshal(content)
	if err != nil {
		return "", nil, fmt.Errorf("cannot encode Google content: %w", err)
	}
	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL *struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", nil, fmt.Errorf("invalid Google content: %w", err)
	}
	texts := make([]string, 0, len(parts))
	var inlineParts []json.RawMessage
	for _, part := range parts {
		switch part.Type {
		case "text":
			texts = append(texts, part.Text)
		case "image_url":
			if part.ImageURL == nil || part.ImageURL.URL == "" {
				return "", nil, fmt.Errorf("google: image requires image_url")
			}
			inline, err := googleInlineData(part.ImageURL.URL)
			if err != nil {
				return "", nil, err
			}
			inlineParts = append(inlineParts, mustJSON(map[string]any{"inlineData": inline}))
		default:
			return "", nil, fmt.Errorf("unsupported Google content type %q", part.Type)
		}
	}
	return strings.Join(texts, "\n"), inlineParts, nil
}

func googleUserParts(content any) ([]json.RawMessage, error) {
	if content == nil {
		return nil, nil
	}
	if text, ok := content.(string); ok {
		if text == "" {
			return nil, nil
		}
		return []json.RawMessage{mustJSON(map[string]string{"text": text})}, nil
	}
	raw, err := json.Marshal(content)
	if err != nil {
		return nil, fmt.Errorf("cannot encode Google content: %w", err)
	}
	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL *struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return nil, fmt.Errorf("invalid Google content: %w", err)
	}
	out := make([]json.RawMessage, 0, len(parts))
	for _, part := range parts {
		switch part.Type {
		case "text":
			if part.Text == "" {
				return nil, fmt.Errorf("google: text part is empty")
			}
			out = append(out, mustJSON(map[string]string{"text": part.Text}))
		case "image_url":
			if part.ImageURL == nil || part.ImageURL.URL == "" {
				return nil, fmt.Errorf("google: image requires image_url")
			}
			inline, err := googleInlineData(part.ImageURL.URL)
			if err != nil {
				return nil, err
			}
			out = append(out, mustJSON(map[string]any{"inlineData": inline}))
		default:
			return nil, fmt.Errorf("unsupported Google content type %q", part.Type)
		}
	}
	return out, nil
}

func googleInlineData(value string) (map[string]string, error) {
	if !strings.HasPrefix(value, "data:") {
		return nil, fmt.Errorf("google: image requires a data:<mime>;base64 URL, got %q", value)
	}
	header, data, ok := strings.Cut(strings.TrimPrefix(value, "data:"), ",")
	mime, encoded := strings.CutSuffix(header, ";base64")
	if !ok || !encoded || mime == "" || data == "" {
		return nil, fmt.Errorf("google: image requires a data:<mime>;base64 URL")
	}
	if _, err := base64.StdEncoding.DecodeString(data); err != nil {
		return nil, fmt.Errorf("invalid Google image data: %w", err)
	}
	return map[string]string{"mimeType": mime, "data": data}, nil
}

// streamGoogle executes like streamAnthropic but with the Google native route.
func (c *Client) streamGoogle(ctx context.Context, body googleRequest, onContent, onReasoning func(string), onPhase func(StreamPhase)) (*Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if c.APIKey == "" {
		return nil, fmt.Errorf("google: request requires API key")
	}
	if c.modelRef.Name == "" {
		return nil, fmt.Errorf("google: model name is required")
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
		return nil, fmt.Errorf("cannot marshal Google request: %w", err)
	}
	url := strings.TrimRight(c.Endpoint, "/") + "/models/" + neturl.PathEscape(c.modelRef.Name) + ":streamGenerateContent?alt=sse"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("cannot create Google request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "text/event-stream")
	request.Header.Set("x-goog-api-key", c.APIKey)
	if err := c.setProviderHeaders(request); err != nil {
		return nil, err
	}
	response, err := c.HTTP.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return &Response{}, ErrAborted
		}
		return nil, fmt.Errorf("google: request failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		body, err := readErrorExcerpt(response.Body)
		if err != nil {
			return nil, fmt.Errorf("google returned status %d: cannot read error response body: %w", response.StatusCode, err)
		}
		return nil, &RequestRejectedError{StatusCode: response.StatusCode, Body: body, displayPrefix: "Google"}
	}
	if onPhase != nil {
		onPhase(PhaseWaitingFirstEvent)
	}
	result, err := parseGoogleSSE(ctx, response.Body, onContent, onReasoning, onPhase, capture, c.idleTimeout)
	if result != nil && result.Google != nil {
		result.Google.ModelID = c.modelRef.ID
	}
	return result, err
}
