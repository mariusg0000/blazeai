// openai_responses_api.go — standard API-key OpenAI Responses API adapter.
// Lowers BlazeAI messages into the public /responses request shape and streams
// it with a plain API-key bearer token, reusing the Codex SSE parser and input
// helpers without any OAuth credential or Codex-specific headers.
// Layer: external API client. Dependencies: internal/config, internal/session.
package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/session"
)

type openAIResponsesAPIProtocol struct{}

func (p openAIResponsesAPIProtocol) ID() string {
	return config.ProtocolOpenAIResponsesAPI
}

func (p openAIResponsesAPIProtocol) Validate(req Request) error {
	if req.Model.Definition.Protocol != config.ProtocolOpenAIResponsesAPI {
		return fmt.Errorf("request protocol must be %q", config.ProtocolOpenAIResponsesAPI)
	}
	if req.Model.Definition.Responses != nil {
		return fmt.Errorf("openai-responses-api prohibits responses variant")
	}
	if req.Model.Definition.OpenAIChat != nil {
		return fmt.Errorf("openai-responses-api prohibits openai_chat variant")
	}
	if len(req.Tools) > 0 && !req.Model.Definition.Capabilities.Tools {
		return fmt.Errorf("model does not support tools")
	}
	return nil
}

func (p openAIResponsesAPIProtocol) Lower(req Request) (any, error) {
	if err := p.Validate(req); err != nil {
		return nil, err
	}
	if req.Model.Name == "" {
		return nil, fmt.Errorf("model name is required")
	}
	input, instructions, err := buildOpenAIResponsesAPIInput(req.Messages, req.Model.ID)
	if err != nil {
		return nil, err
	}
	responseTools, err := buildResponseTools(req.Tools)
	if err != nil {
		return nil, err
	}
	native := openAIResponsesAPIRequest{
		Model:        req.Model.Name,
		Input:        input,
		Instructions: instructions,
		Tools:        responseTools,
		Store:        false,
		Stream:       req.Stream,
	}
	if req.Model.Definition.Capabilities.Reasoning {
		native.Include = []string{"reasoning.encrypted_content"}
	}
	if req.ReasoningLevel != "" {
		native.Reasoning = &openAIResponsesAPIReasoning{Effort: req.ReasoningLevel}
	}
	return native, nil
}

type openAIResponsesAPIRequest struct {
	Model        string                       `json:"model"`
	Input        []json.RawMessage            `json:"input"`
	Instructions string                       `json:"instructions,omitempty"`
	Tools        []chatGPTResponsesTool       `json:"tools,omitempty"`
	Store        bool                         `json:"store"`
	Stream       bool                         `json:"stream"`
	Include      []string                     `json:"include,omitempty"`
	Reasoning    *openAIResponsesAPIReasoning `json:"reasoning,omitempty"`
}

// openAIResponsesAPIReasoning carries the standard Responses API reasoning effort.
type openAIResponsesAPIReasoning struct {
	Effort string `json:"effort,omitempty"`
}

func buildOpenAIResponsesAPIInput(messages []session.Message, modelID string) ([]json.RawMessage, string, error) {
	input := make([]json.RawMessage, 0, len(messages))
	instructions := make([]string, 0, 1)
	for _, message := range messages {
		switch message.Role {
		case "system":
			if text := messageContentText(message.Content); text != "" {
				instructions = append(instructions, text)
			}
		case "user":
			input = append(input, mustJSON(map[string]interface{}{
				"role":    "user",
				"content": buildChatGPTMessageContent(message.Content, "input_text"),
			}))
		case "assistant":
			replayItems, replay, err := responsesReplayItems(message, modelID)
			if err != nil {
				return nil, "", err
			}
			if replay {
				input = append(input, replayItems...)
			} else if message.ReasoningEncrypted != "" {
				input = append(input, mustJSON(map[string]interface{}{
					"type":              "reasoning",
					"summary":           []interface{}{},
					"encrypted_content": message.ReasoningEncrypted,
				}))
			}
			calls, err := decodeOpenAIToolCalls(message.ToolCalls)
			if err != nil {
				return nil, "", err
			}
			if len(calls) > 0 {
				for _, call := range calls {
					input = append(input, mustJSON(map[string]interface{}{
						"type":      "function_call",
						"call_id":   call.ID,
						"name":      call.Function.Name,
						"arguments": call.Function.Arguments,
					}))
				}
				continue
			}
			if text := messageContentText(message.Content); text != "" {
				input = append(input, mustJSON(map[string]interface{}{
					"role":    "assistant",
					"content": buildChatGPTMessageContent(message.Content, "output_text"),
				}))
			}
		case "tool":
			input = append(input, mustJSON(map[string]interface{}{
				"type":    "function_call_output",
				"call_id": message.ToolCallID,
				"output":  buildChatGPTFunctionOutput(message.Content),
			}))
		}
	}
	return input, strings.Join(instructions, "\n\n"), nil
}

// streamOpenAIResponsesAPI sends one request through the standard API-key
// Responses endpoint.
//
// WHAT:  Executes a streamed Responses API turn using the provider API key.
// WHY:   Standard API-key providers use the public /responses route without
//
//	OAuth credentials or Codex-specific headers.
//
// HOW:   Sends the lowered native request with bearer, content-type, and accept
// headers only, then reuses the shared Responses SSE parser.
// PARAMS: ctx — cancellation; requestBody — lowered native request;
// onContent/onReasoning/onPhase — streaming callbacks.
// RETURNS: *Response — accumulated output; error on transport, auth, or parsing failure.
func (c *Client) streamOpenAIResponsesAPI(ctx context.Context, requestBody openAIResponsesAPIRequest, onContent func(string), onReasoning func(string), onPhase func(StreamPhase)) (*Response, error) {
	if ctx == nil {
		ctx = context.Background()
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
	body, err := json.Marshal(requestBody)
	if err != nil {
		return nil, fmt.Errorf("cannot marshal OpenAI Responses request: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.Endpoint, "/")+"/responses", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("cannot create OpenAI Responses request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "text/event-stream")
	c.setAPIKeyAuth(request)
	if err := c.setProviderHeaders(request); err != nil {
		return nil, err
	}
	response, err := c.HTTP.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return &Response{}, ErrAborted
		}
		return nil, fmt.Errorf("OpenAI Responses request failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		responseBody, err := readErrorExcerpt(response.Body)
		if err != nil {
			return nil, fmt.Errorf("OpenAI Responses returned status %d: cannot read error response body: %w", response.StatusCode, err)
		}
		return nil, &RequestRejectedError{
			StatusCode:    response.StatusCode,
			Body:          responseBody,
			displayPrefix: "OpenAI Responses",
		}
	}
	if onPhase != nil {
		onPhase(PhaseWaitingFirstEvent)
	}
	return parseChatGPTSSE(ctx, response.Body, onContent, onReasoning, onPhase, capture, c.idleTimeout)
}
