// openai_responses.go — ChatGPT Codex Responses API adapter.
// Converts BlazeAI's OpenAI-compatible messages and tools to the Responses
// request shape and parses streamed text, reasoning, tool calls, and usage.
// Layer: external API client. Dependencies: internal/session and internal/tools.
package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/tools"
	usagepkg "github.com/mariusg0000/blazeai/internal/usage"
)

type chatGPTResponsesRequest struct {
	Model             string                 `json:"model"`
	Input             []json.RawMessage      `json:"input"`
	Tools             []chatGPTResponsesTool `json:"tools,omitempty"`
	ToolChoice        string                 `json:"tool_choice,omitempty"`
	ParallelToolCalls *bool                  `json:"parallel_tool_calls,omitempty"`
	Store             bool                   `json:"store"`
	Stream            bool                   `json:"stream"`
	Include           []string               `json:"include,omitempty"`
	Reasoning         chatGPTReasoning       `json:"reasoning,omitempty"`
	Text              chatGPTText            `json:"text,omitempty"`
	ServiceTier       string                 `json:"service_tier,omitempty"`
	PromptCacheKey    string                 `json:"prompt_cache_key,omitempty"`
	ClientMetadata    map[string]string      `json:"client_metadata,omitempty"`
}

// responsesClientMetadata builds the stable metadata projection used by Codex.
func (c *Client) responsesClientMetadata() map[string]string {
	metadata := map[string]string{}
	if c.InstallationID != "" {
		metadata["x-codex-installation-id"] = c.InstallationID
	}
	if c.SessionID != "" {
		metadata["session_id"] = c.SessionID
	}
	if c.ThreadID != "" {
		metadata["thread_id"] = c.ThreadID
	}
	if c.WindowID != "" {
		metadata["x-codex-window-id"] = c.WindowID
	}
	return metadata
}

type chatGPTResponsesTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
	Strict      bool            `json:"strict"`
}

type chatGPTReasoning struct {
	Effort  string `json:"effort,omitempty"`
	Summary string `json:"summary,omitempty"`
	Context string `json:"context,omitempty"`
}

type chatGPTText struct {
	Verbosity string `json:"verbosity,omitempty"`
}

type chatGPTStreamEvent struct {
	Type      string                `json:"type"`
	Delta     string                `json:"delta,omitempty"`
	ItemID    string                `json:"item_id,omitempty"`
	Arguments string                `json:"arguments,omitempty"`
	ItemRaw   json.RawMessage       `json:"item"`
	Item      chatGPTOutputItem     `json:"-"`
	Response  chatGPTStreamResponse `json:"response"`
	Error     *chatGPTResponseError `json:"error,omitempty"`
}

type chatGPTStreamResponse struct {
	IncompleteDetails *chatGPTIncompleteDetails `json:"incomplete_details"`
}

type chatGPTIncompleteDetails struct {
	Reason string `json:"reason"`
}

type chatGPTOutputItem struct {
	ID               string `json:"id"`
	Type             string `json:"type"`
	CallID           string `json:"call_id"`
	Name             string `json:"name"`
	Arguments        string `json:"arguments"`
	EncryptedContent string `json:"encrypted_content"`
}

type chatGPTResponseError struct {
	Message string `json:"message"`
}

// streamChatGPT sends one request through the ChatGPT/Codex Responses endpoint.
//
// WHAT:  Executes a streamed Responses API turn using the OAuth credential.
// WHY:   ChatGPT OAuth is not compatible with the public chat-completions route.
// HOW:   Converts the current session to Responses input, sends bearer/account headers,
// and maps Responses SSE events back to BlazeAI's internal response structure.
// PARAMS: ctx — cancellation; requestBody — lowered native request; lite — saved
// Responses variant; onContent/onReasoning/onPhase — streaming callbacks.
// RETURNS: *Response — accumulated output; error on transport, auth, or parsing failure.
func (c *Client) streamChatGPT(ctx context.Context, requestBody chatGPTResponsesRequest, lite bool, onContent func(string), onReasoning func(string), onPhase func(StreamPhase)) (*Response, error) {
	clientVersion := c.modelRef.Definition.ClientVersion
	if clientVersion == "" {
		return nil, fmt.Errorf("model %s has no client_version in its model adapter; run blazeai -sync-models to update the model catalog", c.modelRef.ID)
	}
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
	token, err := c.oauthAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	requestBody.PromptCacheKey = c.PromptCacheKey
	requestBody.ClientMetadata = c.responsesClientMetadata()
	body, err := json.Marshal(requestBody)
	if err != nil {
		return nil, fmt.Errorf("cannot marshal ChatGPT request: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, chatGPTCodexBaseURL(c.Endpoint)+"/responses", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("cannot create ChatGPT request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "text/event-stream")
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Originator", "codex_cli_rs")
	request.Header.Set("User-Agent", chatGPTCodexUserAgent(clientVersion))
	request.Header.Set("OpenAI-Beta", "responses=experimental")
	if lite {
		request.Header.Set(chatGPTCodexLiteHeader, "true")
		request.Header.Set("version", clientVersion)
	}
	if c.OAuth != nil && c.OAuth.AccountID != "" {
		request.Header.Set("ChatGPT-Account-Id", c.OAuth.AccountID)
	}
	if c.PromptCacheKey != "" {
		request.Header.Set("conversation_id", c.PromptCacheKey)
		request.Header.Set("session_id", c.PromptCacheKey)
	}
	if c.SessionID != "" {
		request.Header.Set("session-id", c.SessionID)
	}
	if c.ThreadID != "" {
		request.Header.Set("thread-id", c.ThreadID)
		request.Header.Set("x-client-request-id", c.ThreadID)
	}
	if c.WindowID != "" {
		request.Header.Set("x-codex-window-id", c.WindowID)
	}
	if c.InstallationID != "" {
		request.Header.Set("x-codex-installation-id", c.InstallationID)
	}
	response, err := c.HTTP.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return &Response{}, ErrAborted
		}
		return nil, fmt.Errorf("ChatGPT request failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		responseBody, err := readErrorExcerpt(response.Body)
		if err != nil {
			return nil, fmt.Errorf("ChatGPT returned status %d: cannot read error response body: %w", response.StatusCode, err)
		}
		return nil, &RequestRejectedError{
			StatusCode:    response.StatusCode,
			Body:          responseBody,
			displayPrefix: "ChatGPT",
		}
	}
	if onPhase != nil {
		onPhase(PhaseWaitingFirstEvent)
	}
	return parseChatGPTSSE(ctx, response.Body, onContent, onReasoning, onPhase, capture, c.idleTimeout)
}

func buildChatGPTRequest(req Request) (chatGPTResponsesRequest, error) {
	responseTools, err := buildResponseTools(req.Tools)
	if err != nil {
		return chatGPTResponsesRequest{}, err
	}
	input, err := buildChatGPTInput(req.Messages, req.Model.ID)
	if err != nil {
		return chatGPTResponsesRequest{}, err
	}
	native := chatGPTResponsesRequest{
		Model:             req.Model.Name,
		Input:             input,
		Tools:             responseTools,
		ToolChoice:        "auto",
		ParallelToolCalls: ptr(true),
		Store:             false,
		Stream:            true,
		Include:           []string{"reasoning.encrypted_content"},
		Reasoning:         chatGPTReasoning{Effort: req.ReasoningLevel},
		Text:              chatGPTText{Verbosity: "low"},
		PromptCacheKey:    "",
	}
	return native, nil
}

func buildChatGPTLiteRequest(req Request) (chatGPTResponsesRequest, error) {
	input, err := buildChatGPTLiteInput(req.Messages, req.Tools, req.Model.ID)
	if err != nil {
		return chatGPTResponsesRequest{}, err
	}
	native := chatGPTResponsesRequest{
		Model:             req.Model.Name,
		Input:             input,
		ToolChoice:        "auto",
		ParallelToolCalls: ptr(false),
		Store:             false,
		Stream:            true,
		Include:           []string{"reasoning.encrypted_content"},
		Text:              chatGPTText{Verbosity: "low"},
		Reasoning:         chatGPTReasoning{Context: "all_turns", Effort: req.ReasoningLevel},
	}
	return native, nil
}

// responsesReplayItems returns stored Responses reasoning items verbatim when
// they were produced by modelID. A same-model item that is not a JSON object
// is an explicit error; other-model replay falls back to the legacy path.
func responsesReplayItems(message session.Message, modelID string) ([]json.RawMessage, bool, error) {
	if message.ResponsesReplay == nil || message.ResponsesReplay.ModelID != modelID {
		return nil, false, nil
	}
	for _, item := range message.ResponsesReplay.Items {
		trimmed := bytes.TrimSpace(item)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return nil, true, fmt.Errorf("stored Responses reasoning item is not a JSON object: %s", string(item))
		}
		var object map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &object); err != nil {
			return nil, true, fmt.Errorf("stored Responses reasoning item is not a JSON object: %w", err)
		}
	}
	return message.ResponsesReplay.Items, true, nil
}

// buildResponsesInput is the single Responses input builder for the ChatGPT
// (lite and non-lite) and API-key Responses paths. User content uses
// input_text and assistant content uses output_text, both via
// buildChatGPTMessageContent. System messages are always emitted as a
// developer prefix item (joined by "\n\n") for lite and non-lite; the lite
// distinction is only tools emission, as an additional_tools prefix item
// before the developer item in lite requests.
func buildResponsesInput(messages []session.Message, modelID string, lite bool, toolDefs []tools.OpenAITool) ([]json.RawMessage, error) {
	input := make([]json.RawMessage, 0, len(messages)+2)
	systemTexts := make([]string, 0, 1)
	for _, message := range messages {
		switch message.Role {
		case "system":
			if text := messageContentText(message.Content); text != "" {
				systemTexts = append(systemTexts, text)
			}
		case "user":
			input = append(input, mustJSON(map[string]interface{}{
				"role":    "user",
				"content": buildChatGPTMessageContent(message.Content, "input_text"),
			}))
		case "assistant":
			replayItems, replay, err := responsesReplayItems(message, modelID)
			if err != nil {
				return nil, err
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
			if text := messageContentText(message.Content); text != "" {
				input = append(input, mustJSON(map[string]interface{}{
					"role":    "assistant",
					"content": buildChatGPTMessageContent(message.Content, "output_text"),
				}))
			}
			calls, err := decodeOpenAIToolCalls(message.ToolCalls)
			if err != nil {
				return nil, err
			}
			for _, call := range calls {
				input = append(input, mustJSON(map[string]interface{}{
					"type":      "function_call",
					"call_id":   call.ID,
					"name":      call.Function.Name,
					"arguments": call.Function.Arguments,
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
	prefix := make([]json.RawMessage, 0, 2)
	if lite && len(toolDefs) > 0 {
		responseTools, err := buildResponseTools(toolDefs)
		if err != nil {
			return nil, err
		}
		prefix = append(prefix, mustJSON(map[string]interface{}{
			"role":  "developer",
			"type":  "additional_tools",
			"tools": responseTools,
		}))
	}
	if len(systemTexts) > 0 {
		prefix = append(prefix, mustJSON(map[string]interface{}{
			"role": "developer",
			"content": []interface{}{map[string]string{
				"type": "input_text",
				"text": strings.Join(systemTexts, "\n\n"),
			}},
		}))
	}
	return append(prefix, input...), nil
}

func buildChatGPTLiteInput(messages []session.Message, toolDefs []tools.OpenAITool, modelID string) ([]json.RawMessage, error) {
	input, err := buildResponsesInput(messages, modelID, true, toolDefs)
	return input, err
}

func buildResponseTools(toolDefs []tools.OpenAITool) ([]chatGPTResponsesTool, error) {
	responseTools := make([]chatGPTResponsesTool, 0, len(toolDefs))
	for _, tool := range toolDefs {
		parameters := tool.Function.Parameters
		trimmed := bytes.TrimSpace(parameters)
		if len(trimmed) == 0 || string(trimmed) == "null" {
			return nil, fmt.Errorf("tool %q parameters are empty", tool.Function.Name)
		}
		responseTools = append(responseTools, chatGPTResponsesTool{
			Type:        "function",
			Name:        tool.Function.Name,
			Description: tool.Function.Description,
			Parameters:  parameters,
			Strict:      false,
		})
	}
	return responseTools, nil
}

func buildChatGPTInput(messages []session.Message, modelID string) ([]json.RawMessage, error) {
	return buildResponsesInput(messages, modelID, false, nil)
}

func ptr(b bool) *bool {
	return &b
}

func decodeOpenAIToolCalls(value interface{}) ([]tools.OpenAIToolCall, error) {
	if value == nil {
		return nil, nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("cannot encode tool calls: %w", err)
	}
	var calls []tools.OpenAIToolCall
	if err := json.Unmarshal(raw, &calls); err != nil {
		return nil, fmt.Errorf("cannot decode tool calls: %w", err)
	}
	return calls, nil
}

func messageContentText(content interface{}) string {
	switch value := content.(type) {
	case nil:
		return ""
	case string:
		return value
	case []interface{}:
		parts := make([]string, 0, len(value))
		for _, item := range value {
			if object, ok := item.(map[string]interface{}); ok {
				if text, ok := object["text"].(string); ok {
					parts = append(parts, text)
				}
			}
		}
		return strings.Join(parts, "\n")
	default:
		return fmt.Sprint(value)
	}
}

func buildChatGPTMessageContent(content interface{}, textType string) []interface{} {
	if parts := convertChatGPTContentParts(content, textType); len(parts) > 0 {
		return parts
	}
	text := messageContentText(content)
	if text == "" {
		return []interface{}{}
	}
	return []interface{}{map[string]string{"type": textType, "text": text}}
}

func buildChatGPTFunctionOutput(content interface{}) interface{} {
	if parts := convertChatGPTContentParts(content, "input_text"); len(parts) > 0 {
		return parts
	}
	return messageContentText(content)
}

func convertChatGPTContentParts(content interface{}, textType string) []interface{} {
	value, ok := content.([]interface{})
	if !ok {
		return nil
	}
	parts := make([]interface{}, 0, len(value))
	for _, item := range value {
		object, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		switch object["type"] {
		case "text":
			text, _ := object["text"].(string)
			if text != "" {
				parts = append(parts, map[string]string{"type": textType, "text": text})
			}
		case "input_text", "output_text":
			text, _ := object["text"].(string)
			if text != "" {
				parts = append(parts, map[string]string{"type": textType, "text": text})
			}
		case "image_url":
			if imageURL, ok := object["image_url"].(map[string]interface{}); ok {
				url, _ := imageURL["url"].(string)
				if url != "" {
					parts = append(parts, map[string]string{"type": "input_image", "image_url": url})
				}
			}
		case "input_image":
			url, _ := object["image_url"].(string)
			if url != "" {
				parts = append(parts, map[string]string{"type": "input_image", "image_url": url})
			}
		}
	}
	return parts
}

func mustJSON(value interface{}) json.RawMessage {
	data, _ := json.Marshal(value)
	return data
}

func parseChatGPTSSE(ctx context.Context, reader io.ReadCloser, onContent func(string), onReasoning func(string), onPhase func(StreamPhase), capture *session.RawCapture, idleTimeout time.Duration) (*Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 256*1024), maxSSELineBytes)
	result := &Response{}
	// Accumulate per-delta text in builders (avoids O(n^2) += copies); the
	// deferred String() calls publish partial content on every return path.
	var contentBuilder, reasoningBuilder strings.Builder
	defer func() {
		result.Content = contentBuilder.String()
		result.Reasoning = reasoningBuilder.String()
	}()
	toolCalls := make(map[string]*tools.ToolCall)
	toolOrder := make([]string, 0)
	seenFirstEvent := false
	hiddenReasoningStarted := false
	toolPreparingStarted := false
	type scanResult struct {
		line string
		err  error
		eof  bool
	}
	scanCh := make(chan scanResult, 1)
	// stop releases the reader goroutine when this function returns before the stream ends.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for scanner.Scan() {
			select {
			case scanCh <- scanResult{line: scanner.Text()}:
			case <-stop:
				return
			}
		}
		select {
		case scanCh <- scanResult{err: scanner.Err(), eof: true}:
		case <-stop:
		}
	}()
	idleTimer := time.NewTimer(idleTimeout)
	defer idleTimer.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = reader.Close()
			return result, errors.Join(ErrAborted, finalizeChatGPTToolCalls(result, toolCalls, toolOrder))
		case <-idleTimer.C:
			_ = reader.Close()
			return result, errors.Join(fmt.Errorf("provider stream idle timeout after %s with no events", idleTimeout), finalizeChatGPTToolCalls(result, toolCalls, toolOrder))
		case scan := <-scanCh:
			if !idleTimer.Stop() {
				select {
				case <-idleTimer.C:
				default:
				}
			}
			idleTimer.Reset(idleTimeout)
			if scan.err != nil {
				if ctx.Err() != nil {
					return result, errors.Join(ErrAborted, finalizeChatGPTToolCalls(result, toolCalls, toolOrder))
				}
				return result, errors.Join(fmt.Errorf("error reading ChatGPT SSE stream: %w", scan.err), finalizeChatGPTToolCalls(result, toolCalls, toolOrder))
			}
			if scan.eof {
				return result, errors.Join(fmt.Errorf("provider stream ended before completion"), finalizeChatGPTToolCalls(result, toolCalls, toolOrder))
			}
			line := scan.line
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			data := strings.TrimPrefix(line, "data: ")
			if data == "[DONE]" {
				return result, finalizeChatGPTToolCalls(result, toolCalls, toolOrder)
			}
			if capture != nil {
				// Raw capture is debug-only; an Append failure must not fail the turn.
				_ = capture.Append([]byte(data))
			}
			var event chatGPTStreamEvent
			if err := json.Unmarshal([]byte(data), &event); err != nil {
				return result, errors.Join(fmt.Errorf("invalid SSE chunk: %w", err), finalizeChatGPTToolCalls(result, toolCalls, toolOrder))
			}
			if len(event.ItemRaw) > 0 {
				if err := json.Unmarshal(event.ItemRaw, &event.Item); err != nil {
					return result, errors.Join(fmt.Errorf("invalid SSE chunk: %w", err), finalizeChatGPTToolCalls(result, toolCalls, toolOrder))
				}
			}
			if !seenFirstEvent {
				seenFirstEvent = true
				if onPhase != nil {
					onPhase(PhaseStreaming)
				}
			}
			switch event.Type {
			case "response.output_text.delta":
				contentBuilder.WriteString(event.Delta)
				if onContent != nil {
					onContent(event.Delta)
				}
			case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
				if onReasoning == nil && !hiddenReasoningStarted {
					hiddenReasoningStarted = true
					if onPhase != nil {
						onPhase(PhaseHiddenReasoning)
					}
				}
				reasoningBuilder.WriteString(event.Delta)
				if onReasoning != nil {
					onReasoning(event.Delta)
				}
			case "response.output_item.added", "response.output_item.done":
				if event.Item.Type == "reasoning" && event.Item.EncryptedContent != "" {
					result.ReasoningEncrypted = event.Item.EncryptedContent
				}
				if event.Type == "response.output_item.done" && event.Item.Type == "reasoning" && len(event.ItemRaw) > 0 {
					result.ResponsesItems = append(result.ResponsesItems, append(json.RawMessage(nil), event.ItemRaw...))
				}
				if event.Item.Type == "function_call" {
					if !toolPreparingStarted {
						toolPreparingStarted = true
						if onPhase != nil {
							onPhase(PhaseToolPreparing)
						}
					}
					key := event.Item.ID
					if key == "" {
						key = event.Item.CallID
					}
					call := toolCalls[key]
					if call == nil {
						call = &tools.ToolCall{ID: event.Item.CallID, Name: event.Item.Name}
						toolCalls[key] = call
						toolOrder = append(toolOrder, key)
					}
					if event.Item.CallID != "" {
						call.ID = event.Item.CallID
					}
					if event.Item.Name != "" {
						call.Name = event.Item.Name
					}
					if event.Item.Arguments != "" {
						call.Arguments = json.RawMessage(event.Item.Arguments)
					}
				}
			case "response.function_call_arguments.delta":
				if !toolPreparingStarted {
					toolPreparingStarted = true
					if onPhase != nil {
						onPhase(PhaseToolPreparing)
					}
				}
				call := toolCalls[event.ItemID]
				if call == nil {
					call = &tools.ToolCall{}
					toolCalls[event.ItemID] = call
					toolOrder = append(toolOrder, event.ItemID)
				}
				call.Arguments = append(call.Arguments, []byte(event.Delta)...)
			case "response.function_call_arguments.done":
				if !toolPreparingStarted {
					toolPreparingStarted = true
					if onPhase != nil {
						onPhase(PhaseToolPreparing)
					}
				}
				call := toolCalls[event.ItemID]
				if call != nil && event.Arguments != "" {
					call.Arguments = json.RawMessage(event.Arguments)
				}
			case "response.completed":
				if normalized, ok := usagepkg.Extract([]byte(data)); ok {
					result.Usage = normalized
				}
				return result, finalizeChatGPTToolCalls(result, toolCalls, toolOrder)
			case "response.incomplete":
				if normalized, ok := usagepkg.Extract([]byte(data)); ok {
					result.Usage = normalized
				}
				reason := ""
				if event.Response.IncompleteDetails != nil {
					reason = event.Response.IncompleteDetails.Reason
				}
				switch reason {
				case "max_output_tokens":
					result.FinishReason = "length"
				case "content_filter":
					result.FinishReason = "content_filter"
				default:
					result.FinishReason = "incomplete"
				}
				return result, finalizeChatGPTToolCalls(result, toolCalls, toolOrder)
			case "response.failed", "error":
				message := "ChatGPT response failed"
				if event.Error != nil && event.Error.Message != "" {
					message = event.Error.Message
				}
				return result, errors.Join(fmt.Errorf("%s", message), finalizeChatGPTToolCalls(result, toolCalls, toolOrder))
			}
		}
	}
}

// finalizeChatGPTToolCalls appends only complete tool calls assembled from the ChatGPT SSE stream.
//
// WHAT:  Appends valid calls in order and reports every malformed call instead of dropping it silently.
// RETURNS: joined error naming each dropped call's key and reason; nil when none dropped.
func finalizeChatGPTToolCalls(result *Response, calls map[string]*tools.ToolCall, order []string) error {
	result.ToolCalls = result.ToolCalls[:0]
	var errs []error
	for _, key := range order {
		call := calls[key]
		switch {
		case call == nil || call.ID == "":
			errs = append(errs, fmt.Errorf("malformed tool call %q: missing id", key))
		case call.Name == "":
			errs = append(errs, fmt.Errorf("malformed tool call %q: missing name", key))
		case len(call.Arguments) == 0:
			errs = append(errs, fmt.Errorf("malformed tool call %q: missing arguments", key))
		case !json.Valid(call.Arguments):
			errs = append(errs, fmt.Errorf("malformed tool call %q: invalid JSON arguments", key))
		default:
			result.ToolCalls = append(result.ToolCalls, *call)
		}
	}
	return errors.Join(errs...)
}
