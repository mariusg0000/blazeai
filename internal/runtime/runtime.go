// runtime.go — agent core orchestration loop and handler contract.
// Defines the Handler interface (the only boundary between agent core and transports),
// the Agent struct that ties all packages together, and the RunTurn loop that drives
// prompt building, LLM streaming, tool execution, and message persistence.
// Layer: agent core. Dependencies: internal/config, internal/provider, internal/prompt,
// internal/session, internal/tools, internal/skills.
package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/mariusg0000/blazeai/internal/compaction"
	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/platform"
	"github.com/mariusg0000/blazeai/internal/prompt"
	"github.com/mariusg0000/blazeai/internal/provider"
	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/skills"
	"github.com/mariusg0000/blazeai/internal/tools"
)

// ErrTurnAborted reports that the active turn was canceled by the user.
var ErrTurnAborted = errors.New("turn aborted")

// UserAbortMessage is the user-role marker appended after an aborted turn; transports detect it to render a notice.
const UserAbortMessage = "User requested an urgent abort. The previous assistant turn was interrupted before completion. Tool execution may have produced partial side effects before cancellation. Do not continue the interrupted response. Wait for the user's next instruction."

// Handler is the contract between the agent core and transports.
//
// WHAT:  The only boundary between agent core and user-facing transport.
// WHY:   Console and Telegram both implement this interface over the same core.
// Implementations must be safe for concurrent calls; OnSystem may be called
// from background goroutines (update check) concurrently with turn-time methods.
type Handler interface {
	// OnContent is called for each streaming text chunk from the LLM.
	OnContent(delta string)
	// OnToolCall is called before a tool is executed with a formatted display string.
	OnToolCall(name string, args string)
	// OnToolResult is called after a tool has finished.
	OnToolResult(name string, result string)
	// OnUsage is called after each provider response with prompt token count.
	OnUsage(promptTokens, cachedTokens, uncachedTokens int)
	// OnSystem is called when the runtime needs to display a system-level notification
	// to the user.
	OnSystem(message string)
	// OnMaintenanceCall starts a user-visible internal operation rendered like a tool.
	OnMaintenanceCall(name string, args string)
	// OnMaintenanceResult finishes a user-visible internal operation on the same line.
	OnMaintenanceResult(name string, result string)

	// RequestSudoApproval gates a registered sudo_shell call: the handler prompts the user
	// for confirmation, then reads a hidden password if approved. It is also called for
	// guarded plain shell in workers and the daemon, where transports decline but may log the denial.
	// approved: false means declined — the tool call is skipped.
	// password: empty on decline; the sudo password on approval. Never stored in session JSON.
	RequestSudoApproval(ctx context.Context, command string) (approved bool, password string, err error)

	// RequestSecret is called before executing a shell command that references BLAZEAI_SECRET.
	// The handler reads a hidden value from the user; it reaches only that call's environment
	// and is redacted from the result.
	// value: empty means the user declined — the tool call is skipped. Never stored in session JSON.
	RequestSecret(ctx context.Context, command string) (value string, err error)
}

// StreamPhaseHandler is an optional transport extension for richer provider wait-state updates.
//
// WHAT: Receives each provider phase with the active client's effective timeout budget.
// WHY:  Countdowns must match the model's declared limits, not transport constants.
// HOW:  timeout is zero when the phase has no countdown.
type StreamPhaseHandler interface {
	OnStreamPhase(phase provider.StreamPhase, timeout time.Duration)
}

// AgentActivity describes one ephemeral child-agent lifecycle event.
//
// WHAT:  Carries child-agent lifecycle and tool activity to transports.
// WHY:   Transports render child activity independently from the main handler.
// HOW:   LastPromptTokens carries the latest provider-reported prompt token count
//
//	for CTX display on tool_result lines, matching main-runtime tool result behavior.
type AgentActivity struct {
	Agent            string
	Kind             string
	Tool             string
	Status           string
	Text             string
	LastPromptTokens int
}

// AgentActivityHandler is an optional transport extension for child activity.
type AgentActivityHandler interface {
	OnAgentActivity(activity AgentActivity)
}

// Agent is the core runtime that ties all packages together and drives the conversation loop.
//
// WHAT:  Holds all runtime state and orchestrates the LLM call cycle.
// WHY:   One struct ties config, session, skills, prompt, tools, and provider together.
// PARAMS: Config — loaded configuration; Session — current conversation session;
//
//	Builder — prompt assembler; Tools — tool registry; Provider — LLM client;
//	Handler — transport callbacks;
//	ModelID — current provider/model_name; WorkDir — current work folder; OS — detected platform.
type Agent struct {
	Config    *config.Config
	Session   *session.Session
	Builder   *prompt.Builder
	Tools     *tools.Registry
	BaseTools *tools.Registry
	Provider  *provider.Client
	Handler   Handler
	Compactor *compaction.Manager

	ModelID        string
	ReasoningLevel string
	WorkDir        string
	OS             platform.OS

	// Completion is set only by the internal worker_done tool in one-shot children.
	Completion string

	// TurnBudget is the max LLM iterations for a worker child run; 0 = unlimited (main agent).
	TurnBudget int

	// Deadline is the time the agent must finish by; zero means no deadline.
	// WHAT: Shown as "<T> left" in the context marker; set by runChild (child's own overall timeout) and daemon runs.
	Deadline time.Time

	// baseline anchors the context estimate; nil until a response reports usage.
	baseline *contextBaseline
	// compactionRequested is set by the compact tool and consumed by the next pre-call check.
	compactionRequested bool
	// namePending is set while the session is empty and unnamed; the first persisted assistant message names it.
	namePending bool
	// contextTimeSent is the time of the last context marker that carried a "now:" part; zero = due.
	contextTimeSent time.Time
	// skillState tracks deterministic skill suggestions for the current compaction epoch.
	skillState skillSuggestState
	// skillSuggestDisabled gates suggestions off for worker-child agents.
	skillSuggestDisabled bool
	// manualModelID/manualReasoningLevel retain the manual pair while a
	// temporary model_change pair is active; modelTemporary marks that state.
	manualModelID        string
	manualReasoningLevel string
	modelTemporary       bool
	// pendingModelChange is the one queued model_change switch for the
	// current tool response batch; nil outside a batch.
	pendingModelChange *pendingModelChange

	// turnRunning reports whether RunTurn, RunWake, or the second-opinion exchange is active.
	// It is the only atomic state on Agent; all other session use stays single-goroutine.
	turnRunning atomic.Bool
	// JobStarted, when non-nil, is invoked synchronously on the launching goroutine
	// inside startBackgroundCall after a job is registered and before its goroutine
	// starts; it is never invoked for refused launches. JobFinished, when non-nil,
	// is invoked on the job goroutine after the job result is recorded. Nil means
	// no tracking. Callbacks must be safe for concurrent use and must not block
	// indefinitely.
	JobStarted  func()
	JobFinished func()

	// jobs holds background shell jobs; see jobs.go.
	jobs jobRegistry
}

// contextBaseline is the last provider-reported prompt usage with the request that produced it.
//
// WHAT:  Anchors the context estimate and the payload that a pre-call compaction summarizes.
// HOW:   messageCount is the session length used to build payload; messages after it are estimated
//
//	and kept verbatim when compaction replaces the older history.
//
// PARAMS: usage — provider usage of that request; payload — the sent messages; toolDefs — the sent tool definitions.
type contextBaseline struct {
	usage        *provider.Usage
	payload      []session.Message
	toolDefs     []tools.OpenAITool
	messageCount int
}

// NewAgent creates an Agent from a loaded config, session, and detected OS.
//
// WHAT:  Constructs the runtime agent with all dependencies wired.
// WHY:   The main entrypoint calls this to assemble the agent before starting the REPL.
// HOW:   The compaction threshold comes from the transport, not from config.Compaction.
// PARAMS: cfg — loaded config; sess — session (new or resumed); os — detected platform;
//
//	promptsFS — filesystem with sysprompt.md, sysprompt.<os>.md, and transport.<name>.md;
//	workDir — initial work folder; handler — transport implementation;
//	transportName — required transport prompt selector like console or telegram;
//	maxContextTokens — compaction trigger threshold, must be positive.
//
// RETURNS: *Agent — ready to run; error if the threshold is not positive or provider client cannot be created.
func NewAgent(cfg *config.Config, sess *session.Session, os platform.OS, promptsFS, builtinSkillsFS fs.FS, workDir string, handler Handler, transportName string, maxContextTokens int) (*Agent, error) {
	if promptsFS == nil || builtinSkillsFS == nil {
		return nil, fmt.Errorf("embedded prompt and builtin skill filesystems are required")
	}
	if maxContextTokens <= 0 {
		return nil, fmt.Errorf("max context tokens must be positive, got %d", maxContextTokens)
	}
	modelID := cfg.DefaultModel
	reasoningLevel := ""
	if transportName == "console" {
		reasoningLevel = cfg.DefaultReasoningLevel
	}

	agent, err := newAgent(cfg, sess, os, promptsFS, builtinSkillsFS, workDir, handler, transportName, modelID, reasoningLevel, maxContextTokens)
	if err != nil {
		return nil, err
	}
	if reasoningLevel != "" && agent.ReasoningLevel != reasoningLevel {
		return nil, fmt.Errorf("reasoning level %q not supported by model %s", reasoningLevel, modelID)
	}
	// Main agent only: worker children register their own compact tool in runOneChild.
	agent.Tools.Register(tools.NewCompactTool(func() { agent.compactionRequested = true }))
	agent.Tools.Register(tools.NewJobsTool(agent.JobListing, func(job int) error { return agent.KillJob(job, false) }))
	// Interactive main agents only: workers, standalone exec (via newAgent), and the daemon
	// (transport "daemon") never get sudo_shell, so they neither advertise it nor can a
	// forced call obtain approval. WHAT: Registration here, not in common newAgent, is the gate.
	if transportName == "console" || transportName == "telegram" {
		sudoShell := tools.NewSudoShellTool(os, func() string { return agent.WorkDir })
		agent.Tools.Register(sudoShell)
		agent.BaseTools.Register(sudoShell)
		// Volatile switching is interactive-main only and Tools-only: workers
		// build their registry from BaseTools and never advertise the tool.
		agent.Tools.Register(tools.NewModelChangeTool(agent.modelChange))
	}
	return agent, nil
}

// MaxContextTokens returns the agent's current compaction trigger threshold.
func (a *Agent) MaxContextTokens() int {
	return a.Compactor.MaxContextTokens()
}

// SetMaxContextTokens replaces the agent's compaction trigger threshold for live changes.
// WHAT: Updates the compaction manager, which also derives the summary limit.
// HOW: No bounds check; callers validate user input first.
func (a *Agent) SetMaxContextTokens(n int) {
	a.Compactor.SetMaxContextTokens(n)
}

// newChildAgent creates a one-shot worker child with only its selected model and explicit tools.
// WHAT: Constructs a child runtime reusing common runtime wiring; the child takes the parent's threshold.
func newChildAgent(cfg *config.Config, sess *session.Session, os platform.OS, promptsFS, builtinSkillsFS fs.FS, workDir string, handler Handler, transportName, modelID string, maxContextTokens int) (*Agent, error) {
	agent, err := newAgent(cfg, sess, os, promptsFS, builtinSkillsFS, workDir, handler, transportName, modelID, "", maxContextTokens)
	if err != nil {
		return nil, err
	}
	agent.skillSuggestDisabled = true
	return agent, nil
}

// newAgent wires common runtime dependencies for main and child agents.
func newAgent(cfg *config.Config, sess *session.Session, os platform.OS, promptsFS, builtinSkillsFS fs.FS, workDir string, handler Handler, transportName, modelID, reasoningLevel string, maxContextTokens int) (*Agent, error) {

	client, err := provider.NewClient(cfg, modelID)
	if err != nil {
		return nil, fmt.Errorf("cannot create provider client: %w", err)
	}
	if sess != nil {
		bindSessionIdentity(client, sess.Folder)
	}
	effectiveLevel := normalizeReasoningLevel(client.ReasoningLevels(), reasoningLevel)
	client.ReasoningLevel = effectiveLevel

	builder := &prompt.Builder{
		PromptsFS:       promptsFS,
		BuiltinSkillsFS: builtinSkillsFS,
		WorkDir:         workDir,
		OS:              os,
		OSInfo:          platform.OSInfo(),
		TransportName:   transportName,
		Session:         sess,
		SkillCatalogURL: cfg.SkillCatalogURL,
	}

	agent := &Agent{
		Config:         cfg,
		Session:        sess,
		Builder:        builder,
		Provider:       client,
		Handler:        handler,
		Compactor:      compaction.NewManager(cfg, client, promptsFS, maxContextTokens),
		ModelID:        modelID,
		ReasoningLevel: effectiveLevel,
		WorkDir:        workDir,
		OS:             os,
		namePending:    sess != nil && len(sess.Messages) == 0,
	}

	if sess != nil {
		agent.rebuildSkillSuggestions()
	}

	docs, err := tools.LoadDocs(promptsFS)
	if err != nil {
		return nil, fmt.Errorf("cannot load tool descriptions: %w", err)
	}
	registry := tools.NewRegistry(docs)
	registry.Register(tools.NewShellTool(os, func() string { return agent.WorkDir }))
	registry.Register(tools.NewLoadSkillTool(func(name string) (string, string, error) {
		all, _, err := skills.DiscoverAll(agent.WorkDir, agent.Builder.BuiltinSkillsFS)
		if err != nil {
			return "", "", fmt.Errorf("skill discovery failed: %w", err)
		}
		resolved, err := skills.Resolve(name, all)
		if err != nil {
			return "", "", err
		}
		body, err := agent.Builder.RenderSkillBody(all[resolved])
		if err != nil {
			return "", "", fmt.Errorf("skill body rendering failed: %w", err)
		}
		return resolved, body, nil
	}))
	registry.Register(tools.NewReplaceBlockTool(func() string { return agent.WorkDir }))
	registry.Register(tools.NewReadFileTool(func() string { return agent.WorkDir }, func() int { return agent.Config.MaxImageLongSize }))
	registry.Register(tools.NewWriteFileTool(func() string { return agent.WorkDir }))
	registry.Register(tools.NewWebFetchTool())
	registry.Register(tools.NewWebSearchTool(func() (string, string) {
		s := agent.Config.Search
		switch s.Backend {
		case "brave":
			return s.Backend, s.Keys.Brave
		case "serper":
			return s.Backend, s.Keys.Serper
		}
		return s.Backend, ""
	}))
	registry.Register(tools.NewWorkerTool(agent.runWorker))
	agent.Tools = registry
	agent.BaseTools = registry.Clone()

	return agent, nil
}

// RunTurn processes one user message: builds the prompt, streams the LLM response,
// executes any tool calls, persists all messages, and loops if tools were called.
//
// WHAT:  Executes one full conversation turn including tool call loop.
// WHY:   The REPL calls this for each user input.
// HOW:   Appends user message, builds prompt, streams response, executes tool calls,
//
//	appends assistant + tool result messages, loops if tools were called.
//	The first assistant message of a fresh or reset session names the session folder (nameSession).
//
// PARAMS: ctx — turn cancellation context; userInput — the user's text input.
// RETURNS: error if the LLM call or tool execution fails fatally.
func (a *Agent) RunTurn(ctx context.Context, userInput string) error {
	a.turnRunning.Store(true)
	defer a.turnRunning.Store(false)
	if a.Handler == nil {
		return fmt.Errorf("runtime handler is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	a.jobs.setSuspended(false)
	err := a.runTurnLoop(ctx, userInput, false)
	if errors.Is(err, ErrTurnAborted) {
		a.jobs.setSuspended(true)
	}
	return err
}

// runTurnLoop is the turn body shared by RunTurn and RunWake.
//
// HOW:   wake=true skips the user message; queued job notices are the only new user input.
func (a *Agent) runTurnLoop(ctx context.Context, userInput string, wake bool) error {
	// A queued switch that never reaches the batch boundary (early exit or
	// cancellation) is discarded; the commit below clears it on success.
	defer func() { a.pendingModelChange = nil }()
	if a.Session == nil {
		sess, err := session.Create(a.WorkDir)
		if err != nil {
			return fmt.Errorf("cannot create session: %w", err)
		}
		a.Session = sess
		a.namePending = true
		a.bindSession()
	}

	if err := a.deliverJobNotices(); err != nil {
		return err
	}
	// Append user message to session.
	if !wake {
		if err := a.Session.Append(session.Message{
			Role:    "user",
			Content: userInput,
		}); err != nil {
			return fmt.Errorf("cannot persist user message: %w", err)
		}
	}
	turnsUsed := 0
	for {
		turnsUsed++
		if err := a.deliverJobNotices(); err != nil {
			return err
		}
		remaining := 0
		expired := false
		suffix := ""
		if a.TurnBudget > 0 {
			remaining = a.TurnBudget - turnsUsed
			expired = turnsUsed > a.TurnBudget
			switch {
			case remaining == 0:
				suffix = "\n\n[ATTENTION !!!! no more tool call allowed. use worker_done tool to finish.]"
			case remaining >= 1 && remaining <= 5:
				suffix = fmt.Sprintf("\n\n[%d from %d turns remaining. prepare for final answer.]", remaining, a.TurnBudget)
			}
		}
		if err := a.sanitizeSession(); err != nil {
			return err
		}

		// Compact before the call when the estimate reaches the threshold or the model asked for it.
		estimate, hasEstimate := a.contextEstimate()
		compacted := false
		if hasEstimate && (a.compactionRequested || estimate >= a.Compactor.MaxContextTokens()) {
			a.compactionRequested = false
			var compactErr error
			compacted, compactErr = a.compactBeforeCall(ctx)
			if compactErr != nil {
				if ctx.Err() != nil || errors.Is(compactErr, context.Canceled) || errors.Is(compactErr, context.DeadlineExceeded) || errors.Is(compactErr, provider.ErrAborted) {
					if err := a.appendAbortMarker(); err != nil {
						return err
					}
					return ErrTurnAborted
				}
				return compactErr
			}
		}
		if err := a.scanSkillSuggestions(); err != nil {
			return err
		}
		var markerErr error
		if hasEstimate && !compacted {
			markerErr = a.appendContextMarker(estimate)
		} else {
			markerErr = a.writeContextMarker("")
		}
		if markerErr != nil {
			return markerErr
		}

		// Build full prompt from disk + session history.
		messages, err := a.Builder.Build(a.Session)
		if err != nil {
			return fmt.Errorf("cannot build prompt: %w", err)
		}
		messageCount := len(a.Session.Messages)

		if a.Config.DebugPrompt {
			promptPath := filepath.Join(a.Session.Folder, "prompt.json")
			var buf bytes.Buffer
			enc := json.NewEncoder(&buf)
			enc.SetEscapeHTML(false)
			enc.SetIndent("", "  ")
			if err := enc.Encode(messages); err != nil {
				return fmt.Errorf("cannot encode debug prompt: %w", err)
			}
			if err := os.WriteFile(promptPath, buf.Bytes(), 0600); err != nil {
				return fmt.Errorf("cannot write debug prompt %s: %w", promptPath, err)
			}
		}

		// Stream LLM response.
		toolDefs := tools.AllToOpenAI(a.Tools)
		if expired {
			filtered := make([]tools.OpenAITool, 0, len(toolDefs))
			for _, def := range toolDefs {
				if def.Function.Name == "worker_done" {
					filtered = append(filtered, def)
				}
			}
			if len(filtered) == 0 {
				return fmt.Errorf("worker_done tool is not available")
			}
			toolDefs = filtered
		}
		var onPhase func(provider.StreamPhase)
		if phaseHandler, ok := a.Handler.(StreamPhaseHandler); ok {
			onPhase = func(phase provider.StreamPhase) {
				phaseHandler.OnStreamPhase(phase, a.Provider.StreamPhaseTimeout(phase))
			}
		}
		resp, err := a.Provider.StreamWithPhase(ctx, messages, toolDefs, a.Handler.OnContent, nil, onPhase)
		if err != nil && !errors.Is(err, provider.ErrAborted) {
			return fmt.Errorf("LLM stream failed: %w", err)
		}
		if resp == nil {
			resp = &provider.Response{}
		}

		// Report prompt token usage to the transport.
		if resp.Usage != nil {
			if err := session.RecordUsage(a.Session.Folder, a.ModelID, session.UsageData{
				PromptTokens:        resp.Usage.PromptTokens,
				CompletionTokens:    resp.Usage.CompletionTokens,
				TotalTokens:         resp.Usage.TotalTokens,
				CachedTokens:        resp.Usage.CachedTokens,
				UncachedInputTokens: resp.Usage.UncachedInputTokens,
				CacheWriteTokens:    resp.Usage.CacheWriteTokens,
				ReasoningTokens:     resp.Usage.ReasoningTokens,
				CacheStatus:         resp.Usage.CacheStatus,
			}); err != nil {
				if a.Handler != nil {
					a.Handler.OnSystem(fmt.Sprintf("warning: cannot persist token usage report: %v", err))
				}
			}
			a.baseline = &contextBaseline{usage: resp.Usage, payload: messages, toolDefs: toolDefs, messageCount: messageCount}
			if a.Handler != nil {
				a.Handler.OnUsage(resp.Usage.PromptTokens, resp.Usage.CachedTokens, resp.Usage.UncachedInputTokens)
			}
		}

		// Build assistant message.
		assistantMsg := session.Message{
			Role:               "assistant",
			Content:            resp.Content,
			Reasoning:          resp.Reasoning,
			ReasoningPresent:   resp.Reasoning != "",
			ReasoningEncrypted: resp.ReasoningEncrypted,
			Anthropic:          resp.Anthropic,
			Google:             resp.Google,
		}
		if len(resp.ReasoningDetails) > 0 {
			assistantMsg.ChatReasoning = &session.ChatReasoningDetails{
				ModelID: a.ModelID,
				Items:   append([]json.RawMessage(nil), resp.ReasoningDetails...),
			}
		}
		if len(resp.ResponsesItems) > 0 {
			assistantMsg.ResponsesReplay = &session.ResponsesReplay{
				ModelID: a.ModelID,
				Items:   append([]json.RawMessage(nil), resp.ResponsesItems...),
			}
		}
		if len(resp.ToolCalls) > 0 {
			openaiCalls := make([]tools.OpenAIToolCall, 0, len(resp.ToolCalls))
			for _, tc := range resp.ToolCalls {
				openaiCalls = append(openaiCalls, tools.ToOpenAIToolCall(tc))
			}
			assistantMsg.ToolCalls = openaiCalls
		}

		if errors.Is(err, provider.ErrAborted) {
			if shouldPersistAssistantMessage(assistantMsg) {
				if err := a.Session.Append(assistantMsg); err != nil {
					return fmt.Errorf("cannot persist assistant message: %w", err)
				}
				if err := a.nameSession(assistantMsg, resp); err != nil {
					return err
				}
			}
			if err := a.appendAbortedToolResults(resp.ToolCalls, 0); err != nil {
				return err
			}
			if err := a.appendAbortMarker(); err != nil {
				return err
			}
			return ErrTurnAborted
		}

		if shouldPersistAssistantMessage(assistantMsg) {
			if err := a.Session.Append(assistantMsg); err != nil {
				return fmt.Errorf("cannot persist assistant message: %w", err)
			}
			if err := a.nameSession(assistantMsg, resp); err != nil {
				return err
			}
		}

		// No tool calls — turn is complete, unless the provider stopped early
		// (truncated or filtered) with nothing to show for the turn.
		if len(resp.ToolCalls) == 0 {
			if resp.FinishReason == "length" || resp.FinishReason == "content_filter" || resp.FinishReason == "refusal" || resp.FinishReason == "incomplete" {
				return fmt.Errorf("provider stopped: finish reason %q with no tool calls", resp.FinishReason)
			}
			return nil
		}

		// Execute tool calls and append results.
		workerSeen := false
		for idx, tc := range resp.ToolCalls {
			if ctx.Err() != nil {
				if err := a.appendAbortedToolResults(resp.ToolCalls, idx); err != nil {
					return err
				}
				if err := a.appendAbortMarker(); err != nil {
					return err
				}
				return ErrTurnAborted
			}
			if expired && tc.Name != "worker_done" {
				result := "error: turn budget exhausted; call worker_done to finish"
				a.Handler.OnToolResult(tc.Name, result)
				if err := a.Session.Append(session.Message{
					Role:       "tool",
					Content:    result,
					ToolCallID: tc.ID,
					Name:       tc.Name,
				}); err != nil {
					return fmt.Errorf("cannot persist tool error: %w", err)
				}
				continue
			}
			background := isBackgroundCall(tc.Name, tc.Arguments)
			// Foreground workers run sequentially; batching them delays the parent's reaction to each result.
			if tc.Name == "worker" && !background {
				if workerSeen {
					result := "error: one worker per response; launch it after this worker's result"
					a.Handler.OnToolResult(tc.Name, result)
					if err := a.Session.Append(session.Message{
						Role:       "tool",
						Content:    result,
						ToolCallID: tc.ID,
						Name:       tc.Name,
					}); err != nil {
						return fmt.Errorf("cannot persist tool error: %w", err)
					}
					continue
				}
				workerSeen = true
			}
			// The sudo password travels only in this call's context, never in shared process state.
			toolCtx := ctx
			tool := a.Tools.Get(tc.Name)
			isShellVariant := tc.Name == "shell" || tc.Name == "sudo_shell"
			var shellCommand string
			commandDecoded := false
			if isShellVariant && tool != nil {
				if tc.Name == "sudo_shell" {
					// Full-type decode: malformed fields or a blank command skip prompts;
					// Execute reports the usual malformed-argument error.
					var shellArgs tools.ShellArgs
					if err := json.Unmarshal([]byte(tc.Arguments), &shellArgs); err == nil && strings.TrimSpace(shellArgs.Command) != "" {
						shellCommand = shellArgs.Command
						commandDecoded = true
					}
				} else {
					var shellArgs struct {
						Command string `json:"command"`
					}
					if err := json.Unmarshal([]byte(tc.Arguments), &shellArgs); err == nil {
						shellCommand = shellArgs.Command
						commandDecoded = true
					}
				}
			}

			// Approval is explicit via registered sudo_shell; ordinary shell in a worker or
			// the daemon hits the decline-only guard. Undecodable args skip prompts.
			approvalRequired := commandDecoded && tc.Name == "sudo_shell"
			declineOnly := false
			if commandDecoded && tc.Name == "shell" && a.Builder != nil && (a.Builder.Worker || a.Builder.TransportName == "daemon") && sudoInvocation.MatchString(shellCommand) {
				approvalRequired = true
				declineOnly = true
			}
			if approvalRequired {
				approved, password, approvalErr := a.Handler.RequestSudoApproval(ctx, shellCommand)
				if approvalErr != nil {
					if ctx.Err() != nil || errors.Is(approvalErr, context.Canceled) || errors.Is(approvalErr, context.DeadlineExceeded) {
						if err := a.appendAbortedToolResults(resp.ToolCalls, idx); err != nil {
							return err
						}
						if err := a.appendAbortMarker(); err != nil {
							return err
						}
						return ErrTurnAborted
					}
					return fmt.Errorf("sudo approval failed: %w", approvalErr)
				}
				// An approval without a password is not usable; treat it as declined for every transport.
				// The decline-only guard never grants a credential, even if its callback approves.
				if declineOnly || !approved || password == "" {
					result := "error: the user rejected this sudo command; try an alternative approach"
					if a.Builder != nil && a.Builder.Worker {
						result = "error: sudo approval is not available in workers; try an alternative approach"
					}
					result += suffix
					a.Handler.OnToolResult(tc.Name, result)
					if err := a.Session.Append(session.Message{
						Role:       "tool",
						Content:    result,
						ToolCallID: tc.ID,
						Name:       tc.Name,
					}); err != nil {
						return fmt.Errorf("cannot persist tool error: %w", err)
					}
					continue
				}
				toolCtx = tools.WithSudoPassword(ctx, password)
			}

			// Secret input: the value reaches only this call's environment and is redacted from its result.
			var secret string
			if isShellVariant && tool != nil && commandDecoded && containsSecret(shellCommand) {
				value, secretErr := a.Handler.RequestSecret(ctx, shellCommand)
				if secretErr != nil {
					if ctx.Err() != nil || errors.Is(secretErr, context.Canceled) || errors.Is(secretErr, context.DeadlineExceeded) {
						if err := a.appendAbortedToolResults(resp.ToolCalls, idx); err != nil {
							return err
						}
						if err := a.appendAbortMarker(); err != nil {
							return err
						}
						return ErrTurnAborted
					}
					return fmt.Errorf("secret input failed: %w", secretErr)
				}
				// An empty value is a decline for every transport; the command never runs.
				if value == "" {
					result := "error: the user declined the secret input; ask the user how to proceed"
					if a.Builder != nil && a.Builder.Worker {
						result = "error: secret input is not available in workers; try an alternative approach"
					}
					result += suffix
					a.Handler.OnToolResult(tc.Name, result)
					if err := a.Session.Append(session.Message{
						Role:       "tool",
						Content:    result,
						ToolCallID: tc.ID,
						Name:       tc.Name,
					}); err != nil {
						return fmt.Errorf("cannot persist tool error: %w", err)
					}
					continue
				}
				secret = value
				toolCtx = tools.WithSecret(toolCtx, value)
			}

			if tool == nil {
				result := fmt.Sprintf("error: unknown tool: %s", tc.Name)
				if tc.Name != "worker_done" {
					result += suffix
				}
				a.Handler.OnToolResult(tc.Name, result)
				if err := a.Session.Append(session.Message{
					Role:       "tool",
					Content:    result,
					ToolCallID: tc.ID,
					Name:       tc.Name,
				}); err != nil {
					return fmt.Errorf("cannot persist tool error: %w", err)
				}
				continue
			}
			a.Handler.OnToolCall(tc.Name, a.Tools.FormatArgs(tc.Name, tc.Arguments))

			var content interface{}
			var result string
			if background {
				result = a.startBackgroundCall(toolCtx, tc.Name, tool, tc.Arguments, secret)
				content = result
			} else {
				content, result = executeTool(tool, toolCtx, tc.Arguments)
			}
			if secret != "" {
				content, result = redactSecret(content, result, secret)
			}
			content, result, boundErr := a.boundToolOutput(tc.Name, tc.Arguments, content, result)
			if boundErr != nil {
				return boundErr
			}
			if tc.Name != "worker_done" && suffix != "" {
				result += suffix
				content = appendContentSuffix(content, suffix)
			}
			a.Handler.OnToolResult(tc.Name, result)

			toolMessage := session.Message{
				Role:       "tool",
				Content:    content,
				ToolCallID: tc.ID,
				Name:       tc.Name,
			}
			if persistErr := a.Session.Append(toolMessage); persistErr != nil {
				return fmt.Errorf("cannot persist tool result: %w", persistErr)
			}

			if tc.Name == "worker_done" && a.Completion != "" {
				for _, remaining := range resp.ToolCalls[idx+1:] {
					result := "aborted: worker_done already completed the turn"
					a.Handler.OnToolResult(remaining.Name, result)
					if err := a.Session.Append(session.Message{
						Role:       "tool",
						Content:    result,
						ToolCallID: remaining.ID,
						Name:       remaining.Name,
					}); err != nil {
						return fmt.Errorf("cannot persist tool error: %w", err)
					}
				}
				return nil
			}

			if ctx.Err() != nil {
				if err := a.appendAbortedToolResults(resp.ToolCalls, idx+1); err != nil {
					return err
				}
				if err := a.appendAbortMarker(); err != nil {
					return err
				}
				return ErrTurnAborted
			}
		}
		// A final unknown-tool branch can `continue` past the per-call
		// cancellation check; re-check before committing a queued switch.
		if ctx.Err() != nil {
			if err := a.appendAbortMarker(); err != nil {
				return err
			}
			return ErrTurnAborted
		}
		// Every tool result in this batch is persisted; activate any queued
		// model switch before the next LLM call.
		a.commitPendingModelChange()
		// Loop back to LLM with tool results included in session history.
	}
}

// compact runs compaction on the sent payload; usage is the baseline's prompt usage record.
// Emits maintenance UI notifications and returns the success of the compaction.
func (a *Agent) compact(ctx context.Context, payload []session.Message, toolDefs []tools.OpenAITool, usage *provider.Usage) (bool, error) {
	okResult := "ok summary replaced"
	if a.Handler != nil {
		a.Handler.OnMaintenanceCall("compaction", "Compacting")
		prevOnOversized := a.Compactor.OnOversized
		defer func() { a.Compactor.OnOversized = prevOnOversized }()
		a.Compactor.OnOversized = func(size, limit int) {
			okResult = fmt.Sprintf("ok summary replaced, oversized: %d bytes (limit %d bytes)", size, limit)
		}
	}
	compacted, err := a.Compactor.Compact(ctx, payload, toolDefs, a.Session, usage)
	if err != nil {
		if a.Handler != nil {
			a.Handler.OnMaintenanceResult("compaction", maintenanceErrorResult(err))
		}
		return false, fmt.Errorf("compaction failed: %w", err)
	}
	if a.Handler != nil && compacted {
		a.Handler.OnMaintenanceResult("compaction", okResult)
	}
	if compacted {
		a.contextTimeSent = time.Time{}
	}
	return compacted, nil
}

// compactBeforeCall compacts the baseline payload and restores the messages sent after it.
//
// WHAT:  Replaces the session before its next call with the summary plus the messages after the baseline.
// WHY:   The summary covers only what the baseline request sent; newer messages must survive verbatim.
// HOW:   The tail is copied before compaction. Errors leave the session unchanged and are returned
//
//	for the caller. Without a baseline (resume, model switch, oversize first call) a synthetic one
//	is built from the current session first, leaving the tail empty.
//
// RETURNS: compacted — true when the summary replaced the history; error from compaction or persistence.
func (a *Agent) compactBeforeCall(ctx context.Context) (bool, error) {
	if a.baseline == nil {
		payload, err := a.Builder.Build(a.Session)
		if err != nil {
			return false, fmt.Errorf("cannot build prompt: %w", err)
		}
		estimate, _ := a.contextEstimate()
		a.baseline = &contextBaseline{
			usage:        &provider.Usage{PromptTokens: estimate},
			payload:      payload,
			toolDefs:     tools.AllToOpenAI(a.Tools),
			messageCount: len(a.Session.Messages),
		}
	}
	base := a.baseline
	tail := append([]session.Message(nil), a.Session.Messages[base.messageCount:]...)
	compacted, err := a.compact(ctx, base.payload, base.toolDefs, base.usage)
	if err != nil {
		return false, err
	}
	if !compacted {
		return false, nil
	}
	a.baseline = nil
	if err := a.Session.AppendAll(tail); err != nil {
		return false, fmt.Errorf("cannot restore messages after compaction: %w", err)
	}
	a.skillState.resetAfterCompaction(a.Session.Messages)
	return true, nil
}

// contextEstimate estimates the prompt tokens of the session before the next call.
//
// WHAT:  Returns the baseline's prompt tokens plus ceil(chars/3) for messages appended after the baseline.
// WHY:   Provider usage arrives only after a response, so the runtime estimates before each call.
// HOW:   Without a baseline the estimate is ceil(chars/3) over ALL session messages (system prompt and
//
//	tool definitions excluded); this triggers compaction before any measured usage exists (resume,
//	model switch, oversize first call). A session shorter than the baseline count no longer matches
//	it; the baseline is dropped and the same chars-only estimate over all messages applies.
//
// RETURNS: estimate in tokens; true (an estimate always exists now).
func (a *Agent) contextEstimate() (int, bool) {
	var messages []session.Message
	if a.Session != nil {
		messages = a.Session.Messages
	}
	start := 0
	baseTokens := 0
	if a.baseline != nil && len(messages) >= a.baseline.messageCount {
		start = a.baseline.messageCount
		baseTokens = a.baseline.usage.PromptTokens
	} else {
		a.baseline = nil
	}
	chars := 0
	for _, msg := range messages[start:] {
		chars += messageChars(msg)
	}
	return baseTokens + (chars+2)/3, true
}

// messageChars counts the characters that the context estimate charges for one message.
//
// WHAT:  Counts string content, text parts of structured content, reasoning text, and tool call names and arguments.
// HOW:   Image parts have no text part and are skipped; tool calls are read from the in-memory or decoded JSON form.
func messageChars(msg session.Message) int {
	chars := utf8.RuneCountInString(msg.Reasoning)
	switch content := msg.Content.(type) {
	case string:
		chars += utf8.RuneCountInString(content)
	case []interface{}:
		for _, item := range content {
			part, ok := item.(map[string]interface{})
			if !ok || part["type"] != "text" {
				continue
			}
			if text, ok := part["text"].(string); ok {
				chars += utf8.RuneCountInString(text)
			}
		}
	}
	switch calls := msg.ToolCalls.(type) {
	case []tools.OpenAIToolCall:
		for _, call := range calls {
			chars += utf8.RuneCountInString(call.Function.Name) + utf8.RuneCountInString(call.Function.Arguments)
		}
	case []interface{}:
		for _, item := range calls {
			call, ok := item.(map[string]interface{})
			if !ok {
				continue
			}
			function, ok := call["function"].(map[string]interface{})
			if !ok {
				continue
			}
			name, _ := function["name"].(string)
			arguments, _ := function["arguments"].(string)
			chars += utf8.RuneCountInString(name) + utf8.RuneCountInString(arguments)
		}
	}
	return chars
}

// appendContextMarker tags the newest user or tool message with the context usage before a model call.
//
// WHAT:  Appends "[context: ~Nk/Mk tokens used, ~F KB free]" (plus ", <T> left" when Deadline is set and the now part when due) to the last session message when it is user or tool, then persists.
// WHY:   The model sees its usage against the threshold and can request compaction at a natural break.
// HOW:   k values round to the nearest thousand. F = max(0, threshold-estimate)*3 bytes, rounded to the nearest KB:
// the factor 3 matches the estimate's characters per token; the clamp covers markers shown at or above the
// threshold (compaction size gate).
func (a *Agent) appendContextMarker(estimate int) error {
	threshold := a.Compactor.MaxContextTokens()
	freeBytes := max(0, threshold-estimate) * 3
	return a.writeContextMarker(fmt.Sprintf("~%dk/%dk tokens used, ~%d KB free", (estimate+500)/1000, (threshold+500)/1000, (freeBytes+500)/1000))
}

// markerNow is the clock for context markers; tests override it.
var markerNow = time.Now

// writeContextMarker writes the context marker from its estimate part (empty when omitted), the deadline part, and the now part.
//
// WHAT:  Appends "[context: <parts joined by ', '>]" to the last session message when it is user or tool, then persists.
//
//	The now part "now:YYYY-MM-DD HH:MM" (local time) is added on the first marker, after a compaction, and when more than 5 minutes passed since the last one.
//
// WHY:   Agents with a deadline see the time left even without a context estimate or after a compaction.
//
//	The model sees the current time without a timestamp on every marker.
//
// HOW:   Writes nothing when there are no parts. T = Deadline-now: >=60s as whole minutes (rounded down), 0<T<60s as whole seconds, <=0 as "0s".
//
//	The now part is due while contextTimeSent is zero or older than 5 minutes; contextTimeSent moves only when the marker is saved.
func (a *Agent) writeContextMarker(estimatePart string) error {
	var parts []string
	if estimatePart != "" {
		parts = append(parts, estimatePart)
	}
	if !a.Deadline.IsZero() {
		parts = append(parts, formatTimeLeft(time.Until(a.Deadline))+" left")
	}
	current := markerNow()
	withNow := a.contextTimeSent.IsZero() || current.Sub(a.contextTimeSent) > 5*time.Minute
	if withNow {
		parts = append(parts, "now:"+current.Format("2006-01-02 15:04"))
	}
	if len(parts) == 0 {
		return nil
	}
	last := len(a.Session.Messages) - 1
	if last < 0 || (a.Session.Messages[last].Role != "user" && a.Session.Messages[last].Role != "tool") {
		return nil
	}
	msg := &a.Session.Messages[last]
	msg.Content = appendContentSuffix(msg.Content, "\n\n[context: "+strings.Join(parts, ", ")+"]")
	if err := a.Session.Save(); err != nil {
		return err
	}
	if withNow {
		a.contextTimeSent = current
	}
	return nil
}

// formatTimeLeft renders a remaining duration for the context marker.
//
// WHAT:  Returns "<m>m" for at least a minute (rounded down), "<s>s" below a minute, and "0s" when expired.
// WHY:   Coarse units keep the marker short and token-cheap.
func formatTimeLeft(d time.Duration) string {
	switch {
	case d >= time.Minute:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d > 0:
		return fmt.Sprintf("%ds", int(d/time.Second))
	default:
		return "0s"
	}
}

// maintenanceErrorResult maps runtime errors to the tool-style UI status protocol.
func maintenanceErrorResult(err error) string {
	message := err.Error()
	lower := strings.ToLower(message)
	if strings.Contains(lower, "timeout") || strings.Contains(lower, "deadline exceeded") {
		return "timeout " + message
	}
	return "error: " + message
}

// executeTool runs a tool, preferring structured content when the tool implements ContentExecutor.
func executeTool(tool tools.Tool, ctx context.Context, args json.RawMessage) (interface{}, string) {
	if ce, ok := tool.(tools.ContentExecutor); ok {
		return ce.ExecuteContent(ctx, args)
	}
	result := tool.Execute(ctx, args)
	return result, result
}

// appendContentSuffix appends suffix to string content or as a trailing text part to structured content.
func appendContentSuffix(content interface{}, suffix string) interface{} {
	if suffix == "" {
		return content
	}
	switch c := content.(type) {
	case string:
		return c + suffix
	case []interface{}:
		out := make([]interface{}, len(c), len(c)+1)
		copy(out, c)
		return append(out, map[string]interface{}{"type": "text", "text": suffix})
	default:
		return content
	}
}

// shouldPersistAssistantMessage reports whether a partial or complete assistant message is worth saving.
func shouldPersistAssistantMessage(msg session.Message) bool {
	content, _ := msg.Content.(string)
	return content != "" || msg.Reasoning != "" || msg.ReasoningEncrypted != "" || msg.ToolCalls != nil || msg.ChatReasoning != nil || msg.Anthropic != nil || msg.Google != nil || msg.ResponsesReplay != nil
}

// appendAbortMarker records the user's abort as a new user message in session history.
func (a *Agent) appendAbortMarker() error {
	if err := a.Session.Append(session.Message{Role: "user", Content: UserAbortMessage}); err != nil {
		return fmt.Errorf("cannot persist abort marker: %w", err)
	}
	return nil
}

// appendAbortedToolResults adds tool result messages for unexecuted tool calls after an abort.
func (a *Agent) appendAbortedToolResults(toolCalls []tools.ToolCall, start int) error {
	if start < 0 {
		start = 0
	}
	for i := start; i < len(toolCalls); i++ {
		if err := a.Session.Append(session.Message{
			Role:       "tool",
			Content:    "aborted before execution by user",
			ToolCallID: toolCalls[i].ID,
			Name:       toolCalls[i].Name,
		}); err != nil {
			return fmt.Errorf("cannot persist aborted tool result: %w", err)
		}
	}
	return nil
}

// sanitizeSession removes any trailing incomplete tool-call round before an LLM call.
func (a *Agent) sanitizeSession() error {
	if removed := a.Session.Sanitize(); removed > 0 {
		a.Handler.OnSystem(fmt.Sprintf("Removed %d message(s) from an incomplete tool-call round.", removed))
	}
	if err := a.Session.Save(); err != nil {
		return fmt.Errorf("cannot save sanitized session: %w", err)
	}
	return nil
}

// applyModel validates a model ID, recreates the provider client, and updates in-memory runtime state.
//
// WHAT:  Applies a manual model change without any persistence side effects.
// WHY:   Console persists globally, while Telegram needs local-only switching;
//
//	both share this path, which also makes the pair the manual pair.
//
// HOW:   prepareModel keeps the sanctioned missing-catalog reload for this
//
//	manual path; activation assigns provider/compactor and resets the baseline.
//
// PARAMS: modelID — provider/model_name identifier to activate; level — requested reasoning level.
// RETURNS: error if model validation or provider client creation fails.
func (a *Agent) applyModel(modelID, level string) error {
	prepared, err := a.prepareModel(modelID, level, true)
	if err != nil {
		return err
	}
	a.activatePreparedModel(prepared, false)
	return nil
}

// normalizeReasoningLevel returns requested when it is one of the declared levels,
// and the empty default otherwise.
func normalizeReasoningLevel(declared []string, requested string) string {
	if requested == "" {
		return ""
	}
	for _, level := range declared {
		if level == requested {
			return requested
		}
	}
	return ""
}

// SetModel changes the current model and recreates the provider client.
//
// WHAT: Applies a model change to the running agent, using the saved favorite
//
//	reasoning level for an exact favorite ID and the adapter default otherwise.
//
// HOW: Delegates to applyModel; the former agents.json persistence block is removed
//
//	with the agents subsystem (no replacement persistence is written).
//
// RETURNS: error if model validation or provider client creation fails.
func (a *Agent) SetModel(modelID string) error {
	level := ""
	if a.Config != nil {
		for _, m := range a.Config.FavoriteModels {
			if m == modelID {
				level = a.Config.FavoriteReasoningLevels[modelID]
				break
			}
		}
	}
	return a.applyModel(modelID, level)
}

// SetModelLocal changes the current model only in runtime memory.
//
// WHAT:  Applies a model switch without writing to global config or modes state.
// WHY:   Non-console transports can persist model selection in their own instance state.
// PARAMS: modelID — provider/model_name identifier to activate.
// RETURNS: error if model validation or provider client creation fails.
func (a *Agent) SetModelLocal(modelID string) error {
	return a.applyModel(modelID, "")
}

// ReasoningLevels returns the reasoning levels declared by the current model in
// the model adapter catalog, or nil when the model declares none.
func (a *Agent) ReasoningLevels() []string {
	if a.Provider == nil {
		return nil
	}
	return a.Provider.ReasoningLevels()
}

// CycleReasoningLevel advances the active reasoning level to the next declared
// level for the current model, wrapping from the last declared level back to the
// empty default, and applies it in memory.
//
// RETURNS: the new level (empty for default); error when the current model
// declares no reasoning levels or applying the level fails.
func (a *Agent) CycleReasoningLevel() (string, error) {
	levels := a.ReasoningLevels()
	if len(levels) == 0 {
		return "", fmt.Errorf("model %s does not support reasoning levels", a.ModelID)
	}
	newLevel := ""
	if a.ReasoningLevel == "" {
		newLevel = levels[0]
	} else {
		index := -1
		for i, level := range levels {
			if level == a.ReasoningLevel {
				index = i
				break
			}
		}
		if index >= 0 && index < len(levels)-1 {
			newLevel = levels[index+1]
		}
	}
	if err := a.applyModel(a.ModelID, newLevel); err != nil {
		return "", err
	}
	return newLevel, nil
}

// SetReasoningLevel applies an explicit reasoning level for the current model
// in memory. The special value "default" (case-insensitive) clears the level;
// any other value must be declared by the current model.
//
// RETURNS: error when the level is not declared by the current model, or when
// applying the level fails.
func (a *Agent) SetReasoningLevel(level string) error {
	if strings.EqualFold(level, "default") {
		level = ""
	}
	levels := a.ReasoningLevels()
	if level != "" {
		if len(levels) == 0 {
			return fmt.Errorf("model %s does not support reasoning levels", a.ModelID)
		}
		declared := false
		for _, candidate := range levels {
			if candidate == level {
				declared = true
				break
			}
		}
		if !declared {
			valid := append([]string{"default"}, levels...)
			return fmt.Errorf("reasoning level %q not supported by model %s; valid levels: %s", level, a.ModelID, strings.Join(valid, ", "))
		}
	}
	if err := a.applyModel(a.ModelID, level); err != nil {
		return err
	}
	return nil
}

// SetWorkDir changes the current work folder and updates the prompt builder.
func (a *Agent) SetWorkDir(dir string) error {
	if dir == "" {
		return fmt.Errorf("path is empty")
	}
	if !isDir(dir) {
		return fmt.Errorf("not a directory: %s", dir)
	}
	a.WorkDir = dir
	a.Builder.WorkDir = dir
	return nil
}

// ListProviderModels returns the model IDs of a configured provider for a selection menu.
//
// WHAT:  Catalog providers list their catalog models without a request; local and custom
//
//	providers list the endpoint's models. Ordered by provider.SortModelIDs.
func (a *Agent) ListProviderModels(providerName string) ([]string, error) {
	if p := a.Config.ProviderByName(providerName); p != nil {
		if models, ok := a.Config.CatalogModelNames(*p); ok {
			provider.SortModelIDs(models)
			return models, nil
		}
	}
	client, err := provider.NewClientForProvider(a.Config, providerName)
	if err != nil {
		return nil, err
	}
	return client.ListModels(context.Background())
}

// NextFavoriteModel cycles to the next model in FavoriteModels and applies it.
//
// WHAT:  Advances to the next favorite model with wrap-around (same side effects as SetModel).
//
// WHY:   Ctrl+\ needs fast model cycling through the user's favorite list.
// HOW:   Steps over a duplicate-free view of FavoriteModels (duplicates would make the
//
//	step land on the same model again), picks the next index with wrap-around, then
//	calls SetModel. No-op if that view has 0 or 1 entries.
//
// RETURNS: error if SetModel fails; nil on success or trivial no-op.
func (a *Agent) NextFavoriteModel() error {
	favorites := dedupeFavoriteModels(a.Config.FavoriteModels)
	if len(favorites) <= 1 {
		return nil
	}
	currentIdx := -1
	for i, m := range favorites {
		if m == a.ModelID {
			currentIdx = i
			break
		}
	}
	nextIdx := 0
	if currentIdx >= 0 {
		nextIdx = (currentIdx + 1) % len(favorites)
	}
	return a.SetModel(favorites[nextIdx])
}

// dedupeFavoriteModels returns models without repeated entries.
//
// WHAT:  Copy of models keeping only the first occurrence of each ID in original order.
// HOW:   Single pass with a seen set; the input slice is never modified.
func dedupeFavoriteModels(models []string) []string {
	seen := make(map[string]struct{}, len(models))
	out := make([]string, 0, len(models))
	for _, m := range models {
		if _, ok := seen[m]; ok {
			continue
		}
		seen[m] = struct{}{}
		out = append(out, m)
	}
	return out
}

// bindSessionIdentity derives the prompt-cache key, responses identity and raw-capture
// folder of a provider client from a session folder.
func bindSessionIdentity(client *provider.Client, folder string) {
	identity := session.CacheKeyForSession(folder)
	client.SetPromptCacheKey(identity)
	client.SetResponsesIdentity(identity)
	client.RawCaptureFolder = folder
}

// bindSession (re)derives the provider identities from the current session folder.
func (a *Agent) bindSession() {
	bindSessionIdentity(a.Provider, a.Session.Folder)
	a.rebuildSkillSuggestions()
}

// ResumeSession attaches an existing session to an agent that has none.
//
// WHAT:  Lets the console resume a chosen session before the first message.
// HOW:   Sets the session, derives provider identities, rebuilds synthetic summaries; a resumed session is never renamed.
// RETURNS: error if a session is already attached or the summary rebuild fails.
func (a *Agent) ResumeSession(sess *session.Session) error {
	if a.Session != nil {
		return fmt.Errorf("session already attached")
	}
	a.Session = sess
	a.namePending = false
	a.bindSession()
	if a.Compactor != nil {
		if err := a.Compactor.RebuildForResume(sess); err != nil {
			return fmt.Errorf("cannot rebuild summaries for resume: %w", err)
		}
	}
	return nil
}

// CloseSession marks the session as cleanly closed; no-op while no session exists.
func (a *Agent) CloseSession() error {
	a.StopJobs()
	if a.Session == nil {
		return nil
	}
	return a.Session.Close()
}

// DetachSession closes the current session and returns to the no-session state.
//
// WHAT:  Keeps the session on disk (marked cleanly closed) and detaches it, so the
//
//	next RunTurn creates a new session and ResumeSession works again.
//
// HOW:   Clears provider session identities and raw capture binding like a fresh start.
// RETURNS: error if closing fails; the session then stays attached. No-op without a session.
func (a *Agent) DetachSession() error {
	a.StopJobs()
	if a.Session == nil {
		return nil
	}
	if err := a.Session.Close(); err != nil {
		return err
	}
	a.Session = nil
	a.baseline = nil
	a.compactionRequested = false
	a.Provider.SetPromptCacheKey("")
	a.Provider.SetResponsesIdentity("")
	a.Provider.RawCaptureFolder = ""
	return nil
}

// ResetConversation clears the current session history and loaded context.
//
// WHAT:  Restarts the current session in place without changing its folder name.
// WHY:   /new needs a clean persisted conversation while retaining runtime configuration.
// RETURNS: error if clearing summaries or persisting the reset session fails.
func (a *Agent) ResetConversation() error {
	a.StopJobs()
	if a.Session == nil {
		return nil
	}
	if a.Compactor != nil {
		if err := a.Compactor.ClearSummaries(a.Session.Folder); err != nil {
			return fmt.Errorf("cannot clear summaries: %w", err)
		}
	}
	if err := os.Remove(filepath.Join(a.Session.Folder, "prompt.json")); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("cannot clear prompt debug file: %w", err)
	}
	if err := a.Session.Reset(); err != nil {
		return fmt.Errorf("cannot reset session: %w", err)
	}
	a.skillState.resetAfterCompaction(a.Session.Messages)
	a.baseline = nil
	a.compactionRequested = false
	a.namePending = true
	return nil
}

// nameSession names the session folder after the first persisted assistant message.
//
// WHAT:  Renames the folder from the first user message plus the assistant text, once per fresh or reset session.
//
//	Without assistant text, the top-level string `purpose` of each tool call (original arguments, call order)
//	replaces it. With neither, nothing happens and naming waits for a later assistant message.
//
// HOW:   Clears namePending once naming was attempted, even when it is a no-op. On rename, the old folder path is rewritten in all
//
//	session messages (string and text-part content, tool call arguments) and in resp.ToolCalls so tools
//	of this response run against the new folder; the session is saved and the provider identity rebound.
//	Provider-owned replay blocks stay untouched.
//
// RETURNS: error if the rename or save fails.
func (a *Agent) nameSession(assistantMsg session.Message, resp *provider.Response) error {
	if !a.namePending {
		return nil
	}
	assistantText, _ := assistantMsg.Content.(string)
	if strings.TrimSpace(assistantText) == "" {
		var purposes []string
		for _, tc := range resp.ToolCalls {
			var args struct {
				Purpose string `json:"purpose"`
			}
			if json.Unmarshal(tc.Arguments, &args) != nil {
				continue
			}
			if p := strings.TrimSpace(args.Purpose); p != "" {
				purposes = append(purposes, p)
			}
		}
		if len(purposes) == 0 {
			return nil
		}
		assistantText = strings.Join(purposes, " ")
	}
	a.namePending = false
	userText := ""
	for _, m := range a.Session.Messages {
		if text, ok := m.Content.(string); ok && m.Role == "user" {
			userText = text
			break
		}
	}
	oldFolder, err := a.Session.AutoName(userText, assistantText)
	if err != nil {
		return fmt.Errorf("cannot name session: %w", err)
	}
	if oldFolder == "" {
		return nil
	}
	newFolder := a.Session.Folder
	for i := range a.Session.Messages {
		m := &a.Session.Messages[i]
		m.Content = replaceFolder(m.Content, oldFolder, newFolder)
		m.ToolCalls = replaceFolder(m.ToolCalls, oldFolder, newFolder)
	}
	for i := range resp.ToolCalls {
		resp.ToolCalls[i].Arguments = json.RawMessage(strings.ReplaceAll(string(resp.ToolCalls[i].Arguments), oldFolder, newFolder))
	}
	if err := a.Session.Save(); err != nil {
		return fmt.Errorf("cannot persist renamed session: %w", err)
	}
	a.bindSession()
	return nil
}

// replaceFolder rewrites oldFolder to newFolder in message content and tool call values.
// Handles strings, text parts of structured content, and tool call arguments; other values are unchanged.
func replaceFolder(v interface{}, oldFolder, newFolder string) interface{} {
	switch x := v.(type) {
	case string:
		return strings.ReplaceAll(x, oldFolder, newFolder)
	case []interface{}:
		for i := range x {
			x[i] = replaceFolder(x[i], oldFolder, newFolder)
		}
	case map[string]interface{}:
		for k, val := range x {
			x[k] = replaceFolder(val, oldFolder, newFolder)
		}
	case []tools.OpenAIToolCall:
		for i := range x {
			x[i].Function.Arguments = strings.ReplaceAll(x[i].Function.Arguments, oldFolder, newFolder)
		}
	}
	return v
}

// validateModelInConfig checks that a model ID exists in the config's providers and favorite models.
func validateModelInConfig(cfg *config.Config, modelID string) error {
	if err := validateModelFormat(modelID); err != nil {
		return err
	}
	providerName, _ := config.SplitModelID(modelID)
	if cfg.ProviderByPrefix(providerName) == nil {
		return fmt.Errorf("provider not found: %s", providerName)
	}
	return nil
}

// validateModelFormat checks the provider/model_name format, stripping any suffix.
func validateModelFormat(model string) error {
	if strings.Contains(model, "|") {
		return fmt.Errorf("reasoning level suffixes are unsupported; use a plain model identifier")
	}
	idx := strings.Index(model, "/")
	if idx <= 0 || idx == len(model)-1 {
		return fmt.Errorf("model must be in provider/model_name format")
	}
	return nil
}

// isDir checks if a path exists and is a directory.
func isDir(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return info.IsDir()
}

// sudoInvocation matches the sudo word as a standalone token anywhere in a command.
// Heuristic textual match only. Decline-only guard for ordinary shell in workers and
// the daemon; not a sandbox. Interactive approval is explicit via sudo_shell.
var sudoInvocation = regexp.MustCompile(`(^|[\s;&|(){}` + "`" + `'"]|\$\()(\S*/)?sudo([^A-Za-z0-9_]|$)`)

// secretRedaction replaces the secret value in every tool result.
const secretRedaction = "[secret]"

// secretReference matches BLAZEAI_SECRET as a standalone word: not preceded or followed by an identifier character.
var secretReference = regexp.MustCompile(`(^|[^A-Za-z0-9_])BLAZEAI_SECRET([^A-Za-z0-9_]|$)`)

// containsSecret reports whether a shell command references the BLAZEAI_SECRET marker.
//
// WHAT:  Detects secret input requests so the call is gated by a hidden user prompt.
// HOW:   Standalone-word match, so BLAZEAI_SECRETS and MY_BLAZEAI_SECRET do not trigger input.
func containsSecret(command string) bool {
	return secretReference.MatchString(command)
}

// redactSecret replaces every occurrence of secret in a shell result with secretRedaction.
//
// WHAT:  Keeps the user-entered secret out of tool results, persisted session, and transports.
// HOW:   Runs before output bounding so spilled files and previews never hold the value.
// Shell output is always a string; structured content is left unchanged.
func redactSecret(content interface{}, result, secret string) (interface{}, string) {
	if s, ok := content.(string); ok {
		content = strings.ReplaceAll(s, secret, secretRedaction)
	}
	return content, strings.ReplaceAll(result, secret, secretRedaction)
}
