// provider.go — OpenAI-compatible HTTP client with streaming support.
// Sends chat completion requests with streaming, parses SSE responses, extracts tool calls,
// and reports token usage for compaction triggers.
// Layer: external API client. Dependencies: internal/config, internal/session.
package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mariusg0000/blazeai/internal/buildinfo"
	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/tools"
	usagepkg "github.com/mariusg0000/blazeai/internal/usage"
)

// ErrAborted reports that the active provider stream was canceled by the user.
var ErrAborted = errors.New("provider stream aborted")

// ModelCatalogEntryMissingError reports that a requested model is absent from the catalog.
type ModelCatalogEntryMissingError struct {
	ModelID string
}

func (e *ModelCatalogEntryMissingError) Error() string {
	return fmt.Sprintf("model catalog entry is missing for %s", e.ModelID)
}

// RequestRejectedError reports a non-success provider HTTP response.
type RequestRejectedError struct {
	StatusCode    int
	Body          string
	displayPrefix string
}

func (e *RequestRejectedError) Error() string {
	return fmt.Sprintf("%s returned status %d: %s", e.displayPrefix, e.StatusCode, e.Body)
}

// anthropicStreamError reports an Anthropic SSE error event with an unknown or empty error type.
type anthropicStreamError struct {
	eventType string
	message   string
}

func (e *anthropicStreamError) Error() string {
	return fmt.Sprintf("Anthropic SSE error %s: %s", e.eventType, e.message)
}

const (
	providerConnectTimeout        = 10 * time.Second
	providerTLSHandshakeTimeout   = 10 * time.Second
	providerResponseHeaderTimeout = 60 * time.Second
	providerErrorBodyLimit        = 4096
	providerModelsBodyLimit       = 16 << 20
	providerIdleConnTimeout       = 90 * time.Second
	providerMaxIdleConnsPerHost   = 10
)

// sharedTransports caches one transport per ResponseHeaderTimeout value so
// replaced clients and per-call OAuth posts reuse pooled connections instead
// of leaking a fresh transport each time, while per-model header waits keep
// their declared values.
var (
	sharedTransportsMu sync.Mutex
	sharedTransports   = make(map[time.Duration]*http.Transport)
)

// readErrorExcerpt reads at most providerErrorBodyLimit bytes from an error
// response body and returns the trimmed excerpt. Read errors are propagated.
func readErrorExcerpt(body io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(body, providerErrorBodyLimit))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// openCodeGoUserAgent identifies BlazeAI and its build version to the OpenCode Go API.
var openCodeGoUserAgent = "blazeai/" + strings.TrimPrefix(buildinfo.Version, "v")

var providerStreamIdleTimeout = 180 * time.Second

// Usage aliases the shared normalized usage record for existing provider callers.
type Usage = usagepkg.Usage

// Response holds the complete response from a streaming chat completion.
//
// WHAT:  The accumulated result of a streamed LLM response.
// WHY:   The runtime needs the full assistant message, tool calls, and usage after streaming ends.
// HOW:   Anthropic carries immutable, model-scoped native replay blocks separately
// from portable scalar content and normalized tool calls.
// PARAMS: Content — accumulated text; Reasoning — accumulated reasoning text; ToolCalls — parsed tool calls; Usage — token counts; FinishReason — mapped reason the stream ended.
type Response struct {
	FinishReason       string
	Content            string
	Reasoning          string
	ReasoningEncrypted string
	ReasoningDetails   []json.RawMessage
	ResponsesItems     []json.RawMessage
	ToolCalls          []tools.ToolCall
	Usage              *usagepkg.Usage
	Anthropic          *session.AnthropicReplay
	Google             *session.GoogleReplay
	// Native semantic blocks may carry no visible text but still prohibit retry.
	anthropicSemantic bool
}

// StreamPhase identifies the current provider streaming phase for UI feedback.
//
// WHAT:  Labels distinct provider request/stream milestones.
// WHY:   Transports can show more truthful waiting states than a generic spinner.
type StreamPhase string

const (
	PhaseConnecting        StreamPhase = "connecting"
	PhaseWaitingFirstEvent StreamPhase = "waiting_first_event"
	PhaseHiddenReasoning   StreamPhase = "hidden_reasoning"
	PhaseStreaming         StreamPhase = "streaming"
)

// Client communicates with the model adapter's declared provider dialect.
//
// WHAT:  HTTP client for a single provider endpoint.
// WHY:   The runtime uses one client per provider to send chat completion requests.
// PARAMS: Endpoint — base API URL; APIKey — secret key; Model — bare model name;
//
//	HTTP — HTTP client.
type Client struct {
	Endpoint          string
	APIKey            string
	Model             string
	AuthType          string
	OAuth             *config.OAuthCredential
	OAuthStore        func(config.OAuthCredential) error
	HTTP              *http.Client
	PromptCacheKey    string
	RawCaptureFolder  string
	SessionID         string
	ThreadID          string
	WindowID          string
	InstallationID    string
	ReasoningLevel    string
	idleTimeout       time.Duration
	headerTimeout     time.Duration
	modelRef          ModelReference
	protocol          Protocol
	providerName      string
	effectiveUpstream string
	oauthMu           sync.Mutex
}

// NewClient creates a Client from a config provider and a model identifier.
//
// WHAT:  Builds a provider client from config.
// WHY:   The runtime resolves the provider and model from config to make API calls.
// HOW:   Validates and splits the plain provider/model_name identifier, then sets
// client.Model to the provider-independent model name.
//
// PARAMS: cfg — the loaded config; modelID — full provider/model_name identifier,
//
//	with no suffix.
//
// RETURNS: *Client — configured client; error if provider not found or model invalid.
func NewClient(cfg *config.Config, modelID string) (*Client, error) {
	if err := config.ValidateModelFormat(modelID); err != nil {
		return nil, err
	}
	providerName, modelName := config.SplitModelID(modelID)
	resolvedProvider := cfg.ProviderByPrefix(providerName)
	if resolvedProvider == nil {
		return nil, fmt.Errorf("provider not found: %s", providerName)
	}
	client, err := NewClientForProvider(cfg, resolvedProvider.Name)
	if err != nil {
		return nil, err
	}
	definition, err := cfg.ResolveModelAdapter(modelID)
	if err != nil {
		if !errors.Is(err, config.ErrModelCatalogUnavailable) && strings.HasPrefix(err.Error(), "no model adapter matches ") {
			return nil, &ModelCatalogEntryMissingError{ModelID: modelID}
		}
		return nil, fmt.Errorf("cannot resolve model adapter for %s: %w", modelID, err)
	}
	modelRef := ModelReference{ID: modelID, Name: modelName, Definition: definition}
	var protocol Protocol
	switch definition.Protocol {
	case config.ProtocolOpenAIChat:
		protocol = openAIChatProtocol{}
	case config.ProtocolOpenAIResponses:
		protocol = openAIResponsesProtocol{}
	case config.ProtocolOpenAIResponsesAPI:
		protocol = openAIResponsesAPIProtocol{}
	case config.ProtocolAnthropicMessages:
		protocol = anthropicMessagesProtocol{}
	case config.ProtocolGoogleGenerateContent:
		protocol = googleGenerateContentProtocol{}
	default:
		return nil, fmt.Errorf("unsupported model protocol %q for %s", definition.Protocol, modelID)
	}
	if definition.Endpoint != "" {
		client.Endpoint = definition.Endpoint
	}
	// The model's idle_timeout_seconds replaces the default response-header wait and stream idle limit.
	if definition.IdleTimeoutSeconds > 0 {
		idleTimeout := time.Duration(definition.IdleTimeoutSeconds) * time.Second
		client.idleTimeout = idleTimeout
		client.headerTimeout = idleTimeout
		client.HTTP = newHTTPClient(idleTimeout)
	}
	client.Model = modelName
	client.modelRef = modelRef
	client.protocol = protocol
	return client, nil
}

// StreamPhaseTimeout returns the client's effective timeout budget for a provider phase.
//
// WHAT: Exposes the countdown limit this client enforces for a phase.
// WHY:  A model's idle_timeout_seconds changes the real deadline, so transports must read it per client.
// HOW:  Connect uses the fixed connect limit; Wait uses the response-header limit;
// Think and Working use the stream idle limit.
// RETURNS: timeout duration, or zero when the phase has no countdown.
func (c *Client) StreamPhaseTimeout(phase StreamPhase) time.Duration {
	switch phase {
	case PhaseConnecting:
		return providerConnectTimeout
	case PhaseWaitingFirstEvent:
		return c.headerTimeout
	case PhaseHiddenReasoning, PhaseStreaming:
		return c.idleTimeout
	default:
		return 0
	}
}

// SetPromptCacheKey assigns the stable cache identity used by Responses requests.
//
// WHAT: Sets a session-scoped prompt cache key on the provider client.
// WHY:  The Responses API groups reusable prompt prefixes by this key.
// PARAMS: key — stable, non-sensitive session identifier.
func (c *Client) SetPromptCacheKey(key string) {
	c.PromptCacheKey = strings.TrimSpace(key)
}

// ReasoningLevels returns the reasoning levels declared by the client's model
// adapter definition, in the declared order, or nil when the model declares none.
func (c *Client) ReasoningLevels() []string {
	return c.modelRef.Definition.ReasoningLevels
}

// SetResponsesIdentity assigns stable Codex-compatible request identities.
//
// WHAT: Sets session, thread, and window identifiers for Responses requests.
// WHY:  ChatGPT's Codex route uses these values for request correlation and sticky routing.
// PARAMS: identity — stable non-sensitive identifier for the BlazeAI session.
func (c *Client) SetResponsesIdentity(identity string) {
	identity = strings.TrimSpace(identity)
	c.SessionID = identity
	c.ThreadID = identity
	c.WindowID = identity
	c.InstallationID = "blazeai"
}

// NewClientForProvider creates a client for provider-level operations such as model listing.
//
// WHAT:  Builds a client with the provider's API key or OAuth credential.
// WHY:   Console provider integration must list OAuth models without a model ID first.
// PARAMS: cfg — runtime config; providerName — configured provider identifier.
// RETURNS: *Client — provider client; error if the provider is missing.
func NewClientForProvider(cfg *config.Config, providerName string) (*Client, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config is required")
	}
	p := cfg.ProviderByName(providerName)
	if p == nil {
		return nil, fmt.Errorf("provider not found: %s", providerName)
	}
	client := &Client{
		Endpoint:          p.Endpoint,
		APIKey:            p.APIKey,
		AuthType:          p.AuthType,
		HTTP:              newHTTPClient(providerResponseHeaderTimeout),
		idleTimeout:       providerStreamIdleTimeout,
		headerTimeout:     providerResponseHeaderTimeout,
		providerName:      p.Name,
		effectiveUpstream: p.EffectiveUpstream(),
	}
	if p.OAuth != nil {
		credential := *p.OAuth
		client.OAuth = &credential
		// Refresh writes back to the exact account entry the client was built
		// from, never to a sibling account that shares the upstream.
		client.OAuthStore = func(updated config.OAuthCredential) error {
			current := cfg.ProviderByName(client.providerName)
			if current == nil {
				return fmt.Errorf("provider not found while saving OAuth credential: %s", client.providerName)
			}
			current.OAuth = &updated
			return cfg.Save()
		}
	}
	return client, nil
}

// setProviderHeaders applies provider-specific request headers.
//
// WHAT: Adds the catalog-declared session identity header, falling back to the
//
//	opencode-go legacy rule when the model definition declares no header.
//
// WHY:  Providers that route by session identity must fail explicitly when no identity is set.
// HOW:  A non-empty definition SessionHeader wins; otherwise x-opencode-session
//
//	applies iff the effective upstream is opencode-go. The OpenCode User-Agent
//	stays tied to effective upstream opencode-go.
//
// RETURNS: error when a session header applies but no session identity is set; nil when none applies.
func (c *Client) setProviderHeaders(request *http.Request) error {
	isOpenCodeGo := c.effectiveUpstream == "opencode-go"
	headerName := strings.TrimSpace(c.modelRef.Definition.SessionHeader)
	if headerName == "" {
		if !isOpenCodeGo {
			return nil
		}
		headerName = "x-opencode-session"
	}
	sessionID := strings.TrimSpace(c.SessionID)
	if sessionID == "" {
		if isOpenCodeGo {
			return errors.New("opencode-go request requires session identity")
		}
		return fmt.Errorf("%s request requires session identity", headerName)
	}
	request.Header.Set(headerName, sessionID)
	if isOpenCodeGo {
		request.Header.Set("User-Agent", openCodeGoUserAgent)
	}
	return nil
}

// NewClientRaw creates a Client directly from endpoint and API key without config.
// Used during first-run setup when config does not exist yet.
//
// WHAT:  Builds a provider client from raw endpoint and key.
// WHY:   First-run setup needs to call the provider API before config is written.
// PARAMS: endpoint — base API URL; apiKey — secret key.
// RETURNS: *Client — configured client.
func NewClientRaw(endpoint, apiKey string) *Client {
	return &Client{
		Endpoint:      endpoint,
		APIKey:        apiKey,
		HTTP:          newHTTPClient(providerResponseHeaderTimeout),
		idleTimeout:   providerStreamIdleTimeout,
		headerTimeout: providerResponseHeaderTimeout,
	}
}

// NewOAuthClientRaw creates a ChatGPT OAuth client before a config exists.
// Used during first-run setup to discover the account's live Codex models.
func NewOAuthClientRaw(endpoint string, credential config.OAuthCredential) *Client {
	return &Client{
		Endpoint:      endpoint,
		AuthType:      config.OAuthAuthType,
		OAuth:         &credential,
		HTTP:          newHTTPClient(providerResponseHeaderTimeout),
		idleTimeout:   providerStreamIdleTimeout,
		headerTimeout: providerResponseHeaderTimeout,
	}
}

// newHTTPClient builds the provider HTTP client with startup timeouts that are
// safe for long-running SSE streams.
//
// WHAT:  Creates the HTTP client used for provider API calls.
// WHY:   Connect, TLS, and response-header phases must fail explicitly instead
//
//	of hanging forever, while SSE body streaming must remain uncapped in total duration.
//
// HOW:   Uses a custom Transport with bounded connect, handshake, and header waits.
// PARAMS: responseHeaderTimeout — wait for response headers; per-model when declared.
// RETURNS: *http.Client — configured client.
func newHTTPClient(responseHeaderTimeout time.Duration) *http.Client {
	return &http.Client{Transport: sharedTransport(responseHeaderTimeout)}
}

// sharedTransport returns the cached transport for a response-header timeout,
// creating it on first use. Idle connections expire after
// providerIdleConnTimeout so pooled transports cannot accumulate indefinitely.
func sharedTransport(responseHeaderTimeout time.Duration) *http.Transport {
	sharedTransportsMu.Lock()
	defer sharedTransportsMu.Unlock()
	if transport, ok := sharedTransports[responseHeaderTimeout]; ok {
		return transport
	}
	transport := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout: providerConnectTimeout,
		}).DialContext,
		TLSHandshakeTimeout:   providerTLSHandshakeTimeout,
		ResponseHeaderTimeout: responseHeaderTimeout,
		IdleConnTimeout:       providerIdleConnTimeout,
		MaxIdleConnsPerHost:   providerMaxIdleConnsPerHost,
	}
	sharedTransports[responseHeaderTimeout] = transport
	return transport
}

// modelEntry represents one model in the provider's model list response.
type modelEntry struct {
	ID string `json:"id"`
}

// modelsResponse is the JSON response from GET /models.
type modelsResponse struct {
	Data []modelEntry `json:"data"`
}

// ListModels retrieves the list of available model IDs from the provider endpoint.
//
// WHAT:  Fetches the model list from the provider's /models endpoint.
// WHY:   First-run setup presents available models to the user for selection.
// HOW:   GET {endpoint}/models with Authorization header, parse JSON response.
// RETURNS: []string — model IDs ordered by SortModelIDs, except for ChatGPT accounts,
// which keep the service order because connect takes the first usable model; error if the request or parse fails.
func (c *Client) ListModels(ctx context.Context) ([]string, error) {
	if c.AuthType == config.OAuthAuthType {
		return c.listChatGPTModels(ctx)
	}
	url := strings.TrimRight(c.Endpoint, "/") + "/models"
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("cannot create request: %w", err)
	}
	c.setAPIKeyAuth(req)

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("HTTP request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, err := readErrorExcerpt(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("API returned status %d: cannot read error response body: %w", resp.StatusCode, err)
		}
		return nil, &RequestRejectedError{StatusCode: resp.StatusCode, Body: body, displayPrefix: "API"}
	}

	var result modelsResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, providerModelsBodyLimit)).Decode(&result); err != nil {
		return nil, fmt.Errorf("cannot parse models response: %w", err)
	}

	ids := make([]string, 0, len(result.Data))
	for _, m := range result.Data {
		id := m.ID
		id = strings.TrimPrefix(id, "models/")
		ids = append(ids, id)
	}
	SortModelIDs(ids)
	return ids, nil
}

// SortModelIDs sorts model IDs in place for selection menus.
//
// WHAT:  Alphabetical order ignoring case, by vendor first in "vendor/model" IDs.
// HOW:   "/" compares lowest, so "meta/..." comes before "meta-llama/...".
func SortModelIDs(ids []string) {
	key := func(id string) string { return strings.ToLower(strings.ReplaceAll(id, "/", "\x00")) }
	slices.SortFunc(ids, func(a, b string) int { return strings.Compare(key(a), key(b)) })
}

type chatGPTModelEntry struct {
	Slug string `json:"slug"`
}

type chatGPTModelsResponse struct {
	Models []chatGPTModelEntry `json:"models"`
}

// listChatGPTModels retrieves the account-scoped Codex model catalog.
//
// WHAT: Fetches model slugs from the ChatGPT Codex /models endpoint.
// WHY: The account's entitlement, not a local catalog, determines which model IDs work.
// HOW: Sends the OAuth bearer token and account ID, then parses models[].slug.
func (c *Client) listChatGPTModels(ctx context.Context) ([]string, error) {
	token, err := c.oauthAccessToken(ctx)
	if err != nil {
		return nil, err
	}

	endpoint := chatGPTCodexBaseURL(c.Endpoint) + "/models?client_version=" + chatGPTCodexClientVersion
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("cannot create ChatGPT models request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Originator", "codex_cli_rs")
	req.Header.Set("User-Agent", chatGPTCodexUserAgent())
	if c.OAuth != nil && c.OAuth.AccountID != "" {
		req.Header.Set("ChatGPT-Account-ID", c.OAuth.AccountID)
	}

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ChatGPT models request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, err := readErrorExcerpt(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("ChatGPT models returned status %d: cannot read error response body: %w", resp.StatusCode, err)
		}
		return nil, &RequestRejectedError{StatusCode: resp.StatusCode, Body: body, displayPrefix: "ChatGPT models"}
	}

	var result chatGPTModelsResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, providerModelsBodyLimit)).Decode(&result); err != nil {
		return nil, fmt.Errorf("cannot parse ChatGPT models response: %w", err)
	}
	models := make([]string, 0, len(result.Models))
	for _, model := range result.Models {
		if model.Slug != "" {
			models = append(models, model.Slug)
		}
	}
	return models, nil
}

// streamOptions controls what additional data is included in the streaming response.
//
// WHAT:  Configures the streaming response to include token usage.
// WHY:   Compaction triggers on provider-reported prompt_tokens; usage is only sent
//
//	in the stream when include_usage is set to true.
type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// streamDelta represents the delta object in a streaming SSE chunk.
//
// WHAT:  The incremental content in one SSE chunk.
// PARAMS: Content — text delta; ReasoningContent — reasoning text delta; ToolCalls — tool call deltas.
type streamDelta struct {
	Content          string            `json:"content,omitempty"`
	ReasoningContent string            `json:"reasoning_content,omitempty"`
	ReasoningDetails []json.RawMessage `json:"reasoning_details,omitempty"`
	ToolCalls        []streamToolCall  `json:"tool_calls,omitempty"`
}

// streamToolCall represents an incremental tool call in a streaming chunk.
//
// WHAT:  Tool call delta with index for assembling multi-chunk tool calls.
// PARAMS: Index — position in the tool calls array; ID — call ID (first chunk only);
//
//	Function — function name and arguments deltas;
//	ExtraContent — provider-specific extensions (e.g. Google Gemini thought_signature).
type streamToolCall struct {
	Index        int            `json:"index"`
	ID           string         `json:"id,omitempty"`
	Function     streamFunction `json:"function"`
	ExtraContent *extraContent  `json:"extra_content,omitempty"`
}

// extraContent holds provider-specific extensions in tool calls.
type extraContent struct {
	Google *googleExtra `json:"google,omitempty"`
}

// googleExtra holds Google-specific fields from the OpenAI-compatible response.
type googleExtra struct {
	ThoughtSignature string `json:"thought_signature,omitempty"`
}

// streamFunction holds the function name and arguments deltas.
//
// PARAMS: Name — function name (first chunk); Arguments — argument fragments.
type streamFunction struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

// streamChoice represents one choice in a streaming SSE chunk.
//
// PARAMS: Delta — the incremental content; FinishReason — why the stream ended.
type streamChoice struct {
	Delta        streamDelta `json:"delta"`
	FinishReason string      `json:"finish_reason,omitempty"`
}

// streamChunk represents one SSE data chunk from the streaming response.
type streamChunk struct {
	Choices []streamChoice  `json:"choices"`
	Usage   json.RawMessage `json:"usage,omitempty"`
}

// Stream sends a chat completion request with streaming and calls onContent for each text delta.
// Returns the accumulated response with content, tool calls, and usage.
//
// WHAT:  Sends a streaming chat completion request and accumulates the response.
// WHY:   The runtime needs streaming for real-time output and the full response for persistence.
// HOW:   POSTs to /chat/completions with stream=true, reads SSE line by line, parses JSON chunks.
// PARAMS: messages — the full prompt message array; toolDefs — OpenAI tool definitions or nil;
//
//	onContent — callback called for each text delta (may be nil);
//	onReasoning — callback called for each reasoning delta (may be nil).
//
// RETURNS: *Response — accumulated content, tool calls, and usage; error on HTTP or parse failure.
func (c *Client) Stream(ctx context.Context, messages []session.Message, toolDefs []tools.OpenAITool, onContent func(string), onReasoning func(string)) (*Response, error) {
	return c.StreamWithPhase(ctx, messages, toolDefs, onContent, onReasoning, nil)
}

// StreamWithPhase sends a chat completion request with streaming and reports high-level
// provider phases for transports that want richer waiting indicators.
func (c *Client) StreamWithPhase(ctx context.Context, messages []session.Message, toolDefs []tools.OpenAITool, onContent func(string), onReasoning func(string), onPhase func(StreamPhase)) (*Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if c.protocol == nil {
		return nil, fmt.Errorf("internal provider protocol is not selected")
	}
	commonRequest := Request{
		Model:           c.modelRef,
		Messages:        messages,
		Tools:           toolDefs,
		Stream:          true,
		ReasoningLevel:  c.ReasoningLevel,
		ProviderOptions: nil,
	}
	if err := c.protocol.Validate(commonRequest); err != nil {
		return nil, err
	}
	lowered, err := c.protocol.Lower(commonRequest)
	if err != nil {
		return nil, err
	}
	if c.protocol.ID() == config.ProtocolAnthropicMessages {
		requestBody, ok := lowered.(anthropicRequest)
		if !ok {
			return nil, fmt.Errorf("internal provider protocol routing error: expected Anthropic request, got %T", lowered)
		}
		return c.streamWithRetry(ctx, func() (*Response, error) {
			return c.streamAnthropic(ctx, requestBody, onContent, onReasoning, onPhase)
		})
	}
	if c.protocol.ID() == config.ProtocolGoogleGenerateContent {
		requestBody, ok := lowered.(googleRequest)
		if !ok {
			return nil, fmt.Errorf("internal provider protocol routing error: expected Google request, got %T", lowered)
		}
		return c.streamWithRetry(ctx, func() (*Response, error) {
			return c.streamGoogle(ctx, requestBody, onContent, onReasoning, onPhase)
		})
	}
	if c.protocol.ID() == config.ProtocolOpenAIResponsesAPI {
		requestBody, ok := lowered.(openAIResponsesAPIRequest)
		if !ok {
			return nil, fmt.Errorf("internal provider protocol routing error: expected OpenAI Responses API request, got %T", lowered)
		}
		return c.streamWithRetry(ctx, func() (*Response, error) {
			return c.streamOpenAIResponsesAPI(ctx, requestBody, onContent, onReasoning, onPhase)
		})
	}
	if c.AuthType == config.OAuthAuthType {
		requestBody, ok := lowered.(chatGPTResponsesRequest)
		if !ok {
			return nil, fmt.Errorf("internal provider protocol routing error: expected ChatGPT Responses request, got %T", lowered)
		}
		lite := c.modelRef.Definition.Responses.Lite
		return c.streamWithRetry(ctx, func() (*Response, error) {
			return c.streamChatGPT(ctx, requestBody, lite, onContent, onReasoning, onPhase)
		})
	}
	requestBody, ok := lowered.(openAIChatRequest)
	if !ok {
		return nil, fmt.Errorf("internal provider protocol routing error: expected OpenAI Chat request, got %T", lowered)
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
	if onPhase != nil {
		onPhase(PhaseConnecting)
	}
	bodyData, err := json.Marshal(requestBody)
	if err != nil {
		return nil, fmt.Errorf("cannot marshal request: %w", err)
	}

	return c.streamWithRetry(ctx, func() (*Response, error) {
		url := strings.TrimRight(c.Endpoint, "/") + "/chat/completions"
		req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(bodyData))
		if err != nil {
			return nil, fmt.Errorf("cannot create request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")
		c.setAPIKeyAuth(req)
		req.Header.Set("Accept", "text/event-stream")
		if err := c.setProviderHeaders(req); err != nil {
			return nil, err
		}
		resp, err := c.HTTP.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return &Response{}, ErrAborted
			}
			return nil, fmt.Errorf("HTTP request failed: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			respBody, err := readErrorExcerpt(resp.Body)
			if err != nil {
				return nil, fmt.Errorf("API returned status %d: cannot read error response body: %w", resp.StatusCode, err)
			}
			return nil, &RequestRejectedError{
				StatusCode:    resp.StatusCode,
				Body:          respBody,
				displayPrefix: "API",
			}
		}
		if onPhase != nil {
			onPhase(PhaseWaitingFirstEvent)
		}
		response, err := parseSSEStream(ctx, resp.Body, onContent, onReasoning, onPhase, capture, c.idleTimeout)
		if err != nil {
			return response, err
		}
		if c.modelRef.Definition.OpenAIChat.IncludeStreamUsage && response.Usage == nil {
			return response, fmt.Errorf("model %s returned no usage although include_stream_usage is set; the server must support stream_options.include_usage", c.modelRef.ID)
		}
		return response, nil
	})
}

// streamWithRetry retries only safe, data-free transient stream failures.
func (c *Client) streamWithRetry(ctx context.Context, attempt func() (*Response, error)) (*Response, error) {
	for n := 0; n < 3; n++ {
		response, err := attempt()
		if err == nil || responseHasSemanticData(response) || !retryableProviderError(err) || n == 2 {
			return response, err
		}
		if err := waitProviderRetry(ctx, time.Duration(n+1)*time.Second); err != nil {
			return &Response{}, err
		}
	}
	return nil, nil
}

func responseHasSemanticData(response *Response) bool {
	return response != nil && (response.Content != "" || response.Reasoning != "" || response.ReasoningEncrypted != "" || len(response.ReasoningDetails) > 0 || len(response.ResponsesItems) > 0 || response.Usage != nil || len(response.ToolCalls) != 0 || response.anthropicSemantic || response.Google != nil)
}

func retryableProviderError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrAborted) {
		return false
	}
	if strings.Contains(err.Error(), "provider stream idle timeout") {
		return true
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	// Explicit transient network failures replace the deprecated net.Error.Temporary:
	// timeouts, temporary DNS failures, and connections reset or aborted by the peer.
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsTemporary {
		return true
	}
	if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED) {
		return true
	}
	var rejected *RequestRejectedError
	if errors.As(err, &rejected) {
		return rejected.StatusCode == 408 || rejected.StatusCode == 429 || rejected.StatusCode >= 500
	}
	var oauthErr *oauthStatusError
	if errors.As(err, &oauthErr) {
		return oauthErr.status == 408 || oauthErr.status == 429 || oauthErr.status >= 500
	}
	return false
}

func waitProviderRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ErrAborted
	case <-timer.C:
		return nil
	}
}

// oauthAccessToken returns a valid ChatGPT access token, refreshing and persisting it when needed.
//
// WHAT:  Resolves the bearer token used by the private ChatGPT Codex endpoint.
// WHY:   Access tokens expire while refresh tokens are intended to persist.
// HOW:   Serializes refreshes so concurrent requests do not rotate the credential repeatedly.
// PARAMS: ctx — request cancellation context.
// RETURNS: string — valid access token; error if refresh fails.
func (c *Client) oauthAccessToken(ctx context.Context) (string, error) {
	c.oauthMu.Lock()
	defer c.oauthMu.Unlock()
	if c.OAuth == nil || c.OAuth.RefreshToken == "" {
		return "", fmt.Errorf("ChatGPT OAuth is not connected")
	}
	if c.OAuth.AccessToken != "" && c.OAuth.ExpiresAt > time.Now().Add(30*time.Second).UnixMilli() {
		return c.OAuth.AccessToken, nil
	}
	updated, err := refreshChatGPTCredential(ctx, *c.OAuth)
	if err != nil {
		return "", err
	}
	*c.OAuth = updated
	if c.OAuthStore != nil {
		if err := c.OAuthStore(updated); err != nil {
			return "", fmt.Errorf("cannot persist refreshed ChatGPT credential: %w", err)
		}
	}
	return c.OAuth.AccessToken, nil
}

// maxSSELineBytes caps a single SSE line for all stream readers. The scanner starts at 256 KB
// and grows on demand; the higher cap is needed because final events such as response.completed
// carry the whole response on one line.
const maxSSELineBytes = 8 << 20

// parseSSEStream reads an SSE stream, parses JSON chunks, and accumulates the response.
//
// WHAT:  Parses the Server-Sent Events stream from the provider.
// WHY:   OpenAI-compatible streaming uses SSE with "data: " prefixed JSON lines.
// HOW:   Reads line by line, skips non-data lines, parses JSON, accumulates content and tool calls.
// PARAMS: reader — the response body; onContent — callback for text deltas (may be nil);
//
//	onReasoning — callback for reasoning deltas (may be nil); idleTimeout — silence limit between events.
//
// RETURNS: *Response — accumulated response; error on parse failure.
func parseSSEStream(ctx context.Context, reader io.ReadCloser, onContent func(string), onReasoning func(string), onPhase func(StreamPhase), capture *session.RawCapture, idleTimeout time.Duration) (*Response, error) {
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

	result := &Response{}
	// Accumulate per-delta text in builders (avoids O(n^2) += copies); the
	// deferred String() calls publish partial content on every return path.
	var contentBuilder, reasoningBuilder strings.Builder
	defer func() {
		result.Content = contentBuilder.String()
		result.Reasoning = reasoningBuilder.String()
	}()
	toolCallMap := make(map[int]*tools.ToolCall)
	var toolCallOrder []int
	seenFirstEvent := false
	hiddenReasoningStarted := false
	idleTimer := time.NewTimer(idleTimeout)
	defer idleTimer.Stop()

	for {
		select {
		case <-ctx.Done():
			_ = reader.Close()
			return result, errors.Join(ErrAborted, finalizeToolCalls(result, toolCallMap, toolCallOrder))
		case <-idleTimer.C:
			_ = reader.Close()
			return result, errors.Join(fmt.Errorf("provider stream idle timeout after %s with no events", idleTimeout), finalizeToolCalls(result, toolCallMap, toolCallOrder))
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
					return result, errors.Join(ErrAborted, finalizeToolCalls(result, toolCallMap, toolCallOrder))
				}
				return result, errors.Join(fmt.Errorf("error reading SSE stream: %w", scan.err), finalizeToolCalls(result, toolCallMap, toolCallOrder))
			}
			if scan.eof {
				return result, errors.Join(fmt.Errorf("provider stream ended before completion"), finalizeToolCalls(result, toolCallMap, toolCallOrder))
			}
			if scan.line == "" {
				continue
			}
			line := scan.line
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			data := strings.TrimPrefix(line, "data: ")
			if data == "[DONE]" {
				return result, finalizeToolCalls(result, toolCallMap, toolCallOrder)
			}
			if capture != nil {
				// Raw capture is debug-only; an Append failure must not fail the turn.
				_ = capture.Append([]byte(data))
			}

			var chunk streamChunk
			if err := json.Unmarshal([]byte(data), &chunk); err != nil {
				return result, errors.Join(fmt.Errorf("invalid SSE chunk: %w", err), finalizeToolCalls(result, toolCallMap, toolCallOrder))
			}
			if !seenFirstEvent {
				seenFirstEvent = true
				if onPhase != nil {
					onPhase(PhaseStreaming)
				}
			}

			if normalized, ok := usagepkg.Extract([]byte(data)); ok {
				result.Usage = normalized
			}

			for _, choice := range chunk.Choices {
				if choice.FinishReason != "" {
					result.FinishReason = choice.FinishReason
				}
				delta := choice.Delta

				if delta.Content != "" {
					contentBuilder.WriteString(delta.Content)
					if onContent != nil {
						onContent(delta.Content)
					}
				}

				if len(delta.ReasoningDetails) > 0 {
					result.ReasoningDetails = append(result.ReasoningDetails, delta.ReasoningDetails...)
				}

				if delta.ReasoningContent != "" {
					if onReasoning == nil && !hiddenReasoningStarted {
						hiddenReasoningStarted = true
						if onPhase != nil {
							onPhase(PhaseHiddenReasoning)
						}
					}
					reasoningBuilder.WriteString(delta.ReasoningContent)
					if onReasoning != nil {
						onReasoning(delta.ReasoningContent)
					}
				}

				for _, tc := range delta.ToolCalls {
					existing, ok := toolCallMap[tc.Index]
					if !ok {
						existing = &tools.ToolCall{
							ID:   tc.ID,
							Name: tc.Function.Name,
						}
						toolCallMap[tc.Index] = existing
						toolCallOrder = append(toolCallOrder, tc.Index)
					}
					if tc.ID != "" && existing.ID == "" {
						existing.ID = tc.ID
					}
					if tc.Function.Name != "" && existing.Name == "" {
						existing.Name = tc.Function.Name
					}
					if tc.ExtraContent != nil && tc.ExtraContent.Google != nil &&
						tc.ExtraContent.Google.ThoughtSignature != "" && existing.ThoughtSignature == "" {
						existing.ThoughtSignature = tc.ExtraContent.Google.ThoughtSignature
					}
					existing.Arguments = appendRawJSON(existing.Arguments, tc.Function.Arguments)
				}
			}
		}
	}
}

// finalizeToolCalls appends only complete tool calls assembled from the SSE stream.
//
// WHAT:  Appends valid calls in order and reports every malformed call instead of dropping it silently.
// RETURNS: joined error naming each dropped call's index and reason; nil when none dropped.
func finalizeToolCalls(result *Response, toolCallMap map[int]*tools.ToolCall, toolCallOrder []int) error {
	result.ToolCalls = result.ToolCalls[:0]
	var errs []error
	for _, idx := range toolCallOrder {
		tc := toolCallMap[idx]
		switch {
		case tc == nil || tc.ID == "":
			errs = append(errs, fmt.Errorf("malformed tool call at index %d: missing id", idx))
		case tc.Name == "":
			errs = append(errs, fmt.Errorf("malformed tool call at index %d: missing name", idx))
		case len(tc.Arguments) == 0:
			errs = append(errs, fmt.Errorf("malformed tool call at index %d: missing arguments", idx))
		case !json.Valid(tc.Arguments):
			errs = append(errs, fmt.Errorf("malformed tool call at index %d: invalid JSON arguments", idx))
		default:
			result.ToolCalls = append(result.ToolCalls, *tc)
		}
	}
	return errors.Join(errs...)
}

// appendRawJSON appends a string fragment to a raw JSON byte slice.
// Used to accumulate tool call argument fragments across streaming chunks.
//
// WHAT:  Concatenates argument fragments from streaming chunks.
// WHY:   Tool call arguments arrive in pieces across multiple SSE chunks.
// PARAMS: existing — accumulated bytes so far; fragment — new fragment from this chunk.
// RETURNS: json.RawMessage — the combined argument bytes.
func appendRawJSON(existing json.RawMessage, fragment string) json.RawMessage {
	if fragment == "" {
		return existing
	}
	if len(existing) == 0 {
		return json.RawMessage(fragment)
	}
	return append(existing, []byte(fragment)...)
}

// setAPIKeyAuth sets the API-key bearer header unless the provider is keyless (auth_type none).
func (c *Client) setAPIKeyAuth(req *http.Request) {
	if c.AuthType == config.NoAuthType {
		return
	}
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
}
