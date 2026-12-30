// second_opinion.go — second-opinion exchange: advisor calls and the muted main followup.
//
// WHAT: Runs RunSecondOpinion over the stored opinion marks: advisor first/final steps with a
//
//	projected, tool-free history, and the main followup step through RunWake with a muted handler.
//
// HOW: The due step is re-derived from session messages after every stored step, so an aborted or
//
//	failed exchange resumes at the next call. Advisor replies stream to a discarding callback and
//	are stored raw as user opinions; prompt projection adds the markers only for the main model.
//
// Layer: agent core. Dependencies: internal/prompt, internal/provider, internal/session, internal/tools.
package runtime

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strings"
	"time"

	"github.com/mariusg0000/blazeai/internal/provider"
	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/tools"
)

// toolActivityHeader starts every merged advisor message that carries tool activity as text.
const toolActivityHeader = "[Tool activity record, not written by the user]"

// messageText returns the text of a stored message: string content as-is, structured
// content as its text parts joined with "\n", anything else empty.
func messageText(msg session.Message) string {
	switch content := msg.Content.(type) {
	case string:
		return content
	case []interface{}:
		var parts []string
		for _, item := range content {
			part, ok := item.(map[string]interface{})
			if !ok || part["type"] != "text" {
				continue
			}
			if text, ok := part["text"].(string); ok {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

// realUserMessage reports whether msg is a genuine user message: user role, no opinion
// mark, not a job notice, and not the abort marker.
func realUserMessage(msg session.Message) bool {
	if msg.Role != "user" || msg.Opinion != nil {
		return false
	}
	text := messageText(msg)
	return !strings.HasPrefix(text, JobNotificationPrefix) && text != UserAbortMessage
}

// advisorToolCall is one tool call read from stored message content.
type advisorToolCall struct {
	id        string
	name      string
	arguments string
}

// messageToolCalls reads tool calls from the in-memory or decoded JSON form (see messageChars).
func advisorToolCalls(msg session.Message) []advisorToolCall {
	var calls []advisorToolCall
	switch stored := msg.ToolCalls.(type) {
	case []tools.OpenAIToolCall:
		for _, call := range stored {
			calls = append(calls, advisorToolCall{id: call.ID, name: call.Function.Name, arguments: call.Function.Arguments})
		}
	case []interface{}:
		for _, item := range stored {
			call, ok := item.(map[string]interface{})
			if !ok {
				continue
			}
			function, _ := call["function"].(map[string]interface{})
			name, _ := function["name"].(string)
			arguments, _ := function["arguments"].(string)
			id, _ := call["id"].(string)
			calls = append(calls, advisorToolCall{id: id, name: name, arguments: arguments})
		}
	}
	return calls
}

// secondOpinionStep is the next due step of the exchange, derived from stored marks.
type secondOpinionStep int

const (
	stepDone  secondOpinionStep = iota // nothing is due (a final/direct opinion is the last opinion)
	stepFirst                          // ask the first opinion
	stepMain                           // run the main agent over the followup opinion
	stepFinal                          // ask the final opinion
)

// lastRealUserIndex returns the index of the last real user message, or -1.
func lastRealUserIndex(msgs []session.Message) int {
	for i := len(msgs) - 1; i >= 0; i-- {
		if realUserMessage(msgs[i]) {
			return i
		}
	}
	return -1
}

// deriveSecondOpinionStep decides the next exchange step from the messages after the
// last real user message: no opinion -> first; a non-followup or final last opinion ->
// done; a followup opinion -> main until an assistant reply follows it (tool calls or a
// text reply without tool calls; an abort marker after that reply makes it unanswered
// again), then final.
func deriveSecondOpinionStep(msgs []session.Message) secondOpinionStep {
	user := lastRealUserIndex(msgs)
	op := -1
	for i := len(msgs) - 1; i > user; i-- {
		if msgs[i].Opinion != nil {
			op = i
			break
		}
	}
	if op < 0 {
		return stepFirst
	}
	mark := msgs[op].Opinion
	if !mark.Followup || mark.Final {
		return stepDone
	}
	// Scan from the end: the first decisive message decides — an assistant reply with
	// tool calls or a text reply without tool calls answers the followup; an abort
	// marker after it undoes that.
	for i := len(msgs) - 1; i > op; i-- {
		msg := msgs[i]
		if msg.Role == "user" && messageText(msg) == UserAbortMessage {
			return stepMain
		}
		if msg.Role == "assistant" && (len(advisorToolCalls(msg)) > 0 || strings.TrimSpace(messageText(msg)) != "") {
			return stepFinal
		}
	}
	return stepMain
}

// hasAssistantAnswerAfter reports whether an assistant text answer follows index user.
func hasAssistantAnswerAfter(msgs []session.Message, user int) bool {
	for i := user + 1; i < len(msgs); i++ {
		if msgs[i].Role == "assistant" && strings.TrimSpace(messageText(msgs[i])) != "" {
			return true
		}
	}
	return false
}

// RunSecondOpinion runs the due second-opinion exchange and returns the final opinion
// text stored by this run.
//
// WHAT: Admits the exchange, then repeats the derived step: advisor first/final calls,
// the muted main followup via RunWake, until the stored marks say done. A non-empty
// request is projected into the last real user message of every advisor call only.
// HOW: Admission stores nothing on refusal. A failed or aborted step stores nothing
// partial, so a later call resumes at the step derivation names. The muted main reply
// is stored in the session but never shown to the handler; a stored followup opinion
// emits one OnSystem notice to the handler, while a final opinion emits none.
//
// RETURNS: the stored final opinion text; error on refusal, provider failure, or abort.
func (a *Agent) RunSecondOpinion(ctx context.Context, request string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if a.Handler == nil {
		return "", fmt.Errorf("runtime handler is nil")
	}
	if a.Session == nil {
		return "", fmt.Errorf("runtime session is nil")
	}
	if a.turnRunning.Load() {
		return "", fmt.Errorf("a turn is already running")
	}
	a.turnRunning.Store(true)
	defer a.turnRunning.Store(false)
	if a.Config == nil || a.Config.AdvisorModel == "" {
		return "", fmt.Errorf("no advisor model is configured")
	}
	user := lastRealUserIndex(a.Session.Messages)
	if user < 0 {
		return "", fmt.Errorf("no user message in session")
	}
	step := deriveSecondOpinionStep(a.Session.Messages)
	if step == stepDone {
		return "", fmt.Errorf("a second opinion was already given for the last answer")
	}
	if step == stepFirst && !hasAssistantAnswerAfter(a.Session.Messages, user) {
		return "", fmt.Errorf("no assistant answer to give a second opinion on")
	}
	stored := ""
	for {
		step := deriveSecondOpinionStep(a.Session.Messages)
		switch step {
		case stepDone:
			return stored, nil
		case stepFirst, stepFinal:
			text, _, err := a.askAdvisor(ctx, step == stepFinal, request)
			if err != nil {
				return "", err
			}
			stored = text
		case stepMain:
			prevHandler := a.Handler
			var phases StreamPhaseHandler
			if phaseHandler, ok := prevHandler.(StreamPhaseHandler); ok {
				phases = phaseHandler
			}
			a.Handler = mutedHandler{phases: phases}
			err := a.RunWake(ctx)
			a.Handler = prevHandler
			// RunWake cleared the flag; the whole exchange holds it.
			a.turnRunning.Store(true)
			if err != nil {
				return "", err
			}
			if deriveSecondOpinionStep(a.Session.Messages) == stepMain {
				return "", fmt.Errorf("the main agent gave no answer to the second opinion")
			}
		}
	}
}

// RunOpinionAct runs one visible main turn acting on the stored final opinion.
//
// WHAT: Admits only when the derived step is done and a final opinion follows the
// last real user message, then runs exactly one visible turn behind the act marker.
// HOW: Admission stores nothing and leaves Builder untouched on refusal. Execution
// holds turnRunning and Builder.ActOnOpinion for the turn only, calls runTurnLoop
// with wake=true and the real handler, and returns its error unchanged.
//
// RETURNS: error on refusal or from the turn; nil on success.
func (a *Agent) RunOpinionAct(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if a.Handler == nil {
		return fmt.Errorf("runtime handler is nil")
	}
	if a.Session == nil {
		return fmt.Errorf("runtime session is nil")
	}
	if a.Builder == nil {
		return fmt.Errorf("runtime prompt builder is nil")
	}
	if a.turnRunning.Load() {
		return fmt.Errorf("a turn is already running")
	}
	user := lastRealUserIndex(a.Session.Messages)
	if user < 0 {
		return fmt.Errorf("no user message in session")
	}
	hasFinal := false
	for i := user + 1; i < len(a.Session.Messages); i++ {
		if a.Session.Messages[i].Opinion != nil && a.Session.Messages[i].Opinion.Final {
			hasFinal = true
			break
		}
	}
	if deriveSecondOpinionStep(a.Session.Messages) != stepDone || !hasFinal {
		return fmt.Errorf("no final second opinion is available to act on")
	}
	a.turnRunning.Store(true)
	defer a.turnRunning.Store(false)
	a.Builder.ActOnOpinion = true
	defer func() { a.Builder.ActOnOpinion = false }()
	return a.runTurnLoop(ctx, "", true)
}

// followupTag matches the tags with which the advisor asks for more information.
var followupTag = regexp.MustCompile(`(?is)\s*<followup>(.*?)</followup>`)

// convertFollowup turns an advisor reply with non-empty <followup> tags into only the
// tag contents (trimmed, joined by a blank line) and reports true; otherwise it returns
// the tag-stripped trimmed text and reports false.
func convertFollowup(text string) (string, bool) {
	var contents []string
	for _, m := range followupTag.FindAllStringSubmatch(text, -1) {
		if c := strings.TrimSpace(m[1]); c != "" {
			contents = append(contents, c)
		}
	}
	if len(contents) > 0 {
		return strings.Join(contents, "\n\n"), true
	}
	return strings.TrimSpace(followupTag.ReplaceAllString(text, "")), false
}

// askAdvisor runs one advisor step with no tools and a discarding stream callback.
//
// WHAT: Compacts when due, calls the advisor model over the projected history closed by
//
//	the first/final request text, records usage under the advisor model, and stores the
//	reply as a user opinion (followup request or final opinion).
//
// HOW: Nothing is stored on abort or error. The request holds fresh messages only:
// reasoning and native replay are never copied, and image parts are stripped because
// BlazeAI adapters declare no vision capability, so images never enter the request.
//
// RETURNS: the stored opinion text and whether it is a followup request.
func (a *Agent) askAdvisor(ctx context.Context, final bool, request string) (string, bool, error) {
	advisorModel := a.Config.AdvisorModel
	estimate, hasEstimate := a.contextEstimate()
	if hasEstimate && (a.compactionRequested || estimate >= a.Compactor.MaxContextTokens()) {
		a.compactionRequested = false
		if _, err := a.compactBeforeCall(ctx); err != nil {
			if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, provider.ErrAborted) {
				return "", false, ErrTurnAborted
			}
			return "", false, err
		}
	}
	client, err := provider.NewClient(a.Config, advisorModel)
	if err != nil {
		return "", false, fmt.Errorf("cannot create advisor client: %w", err)
	}
	bindSessionIdentity(client, a.Session.Folder)
	client.ReasoningLevel = normalizeReasoningLevel(client.ReasoningLevels(), a.Config.AdvisorReasoning)

	var toolNames []string
	for _, def := range tools.AllToOpenAI(a.Tools) {
		toolNames = append(toolNames, def.Function.Name)
	}
	advisorSystem, err := a.Builder.BuildAdvisorSystem(strings.Join(toolNames, ", "))
	if err != nil {
		return "", false, err
	}
	closingName := "second-opinion-first.md"
	if final {
		closingName = "second-opinion-final.md"
	}
	closingData, err := fs.ReadFile(a.Builder.PromptsFS, closingName)
	if err != nil {
		return "", false, fmt.Errorf("cannot read %s: %w", closingName, err)
	}
	msgs := []session.Message{{Role: "system", Content: advisorSystem}}
	for _, projected := range advisorRequestMessages(a.Session.Messages, strings.TrimSpace(string(closingData)), request) {
		msgs = append(msgs, projected)
	}
	var onPhase func(provider.StreamPhase)
	if phaseHandler, ok := a.Handler.(StreamPhaseHandler); ok {
		onPhase = func(phase provider.StreamPhase) {
			phaseHandler.OnStreamPhase(phase, client.StreamPhaseTimeout(phase))
		}
	}
	resp, err := client.StreamWithPhase(ctx, msgs, nil, func(string) {}, nil, onPhase)
	if ctx.Err() != nil || errors.Is(err, provider.ErrAborted) {
		return "", false, ErrTurnAborted
	}
	if err != nil {
		return "", false, fmt.Errorf("advisor stream failed: %w", err)
	}
	if resp == nil {
		resp = &provider.Response{}
	}
	if resp.Usage != nil {
		if err := session.RecordUsage(a.Session.Folder, advisorModel, session.UsageData{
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
	}
	text, followup := convertFollowup(resp.Content)
	if final {
		text = strings.TrimSpace(followupTag.ReplaceAllString(resp.Content, ""))
		followup = false
	}
	if text == "" {
		return "", false, fmt.Errorf("advisor returned an empty opinion")
	}
	// A first-step reply without a followup is the full (final) opinion to the user.
	storedFinal := final || !followup
	opinion := &session.OpinionMark{Model: advisorModel, Final: storedFinal, Followup: followup && !final}
	if err := a.Session.Append(session.Message{Role: "user", Content: text, Opinion: opinion}); err != nil {
		return "", false, fmt.Errorf("cannot persist opinion: %w", err)
	}
	if opinion.Followup && a.Handler != nil {
		a.Handler.OnSystem("advisor followup: " + text)
	}
	return text, opinion.Followup, nil
}

// advisorRequestMessages projects stored messages for the advisor: system/user text stays,
// assistant text stays, tool calls and results become text records in user messages, and
// consecutive same-role segments always merge. Inside a followup cluster (from a followup
// opinion until a final or unmarked user message) assistant text is dropped once the cluster
// has seen tool activity; tool records always stay. The closing request goes through the same
// append, so it merges into a trailing user record message when one is present. A non-empty
// request is appended to the last real user message's projected text only; stored messages
// are never modified.
func advisorRequestMessages(msgs []session.Message, closing string, request string) []session.Message {
	lastReal := -1
	if request != "" {
		lastReal = lastRealUserIndex(msgs)
	}
	type segment struct {
		role   string
		text   string
		record bool
	}
	var segments []segment
	add := func(role, text string, record bool) {
		if n := len(segments); n > 0 && segments[n-1].role == role {
			last := &segments[n-1]
			if record && !last.record {
				text = toolActivityHeader + "\n" + text
			}
			last.text += "\n\n" + text
			last.record = record
			return
		}
		if record {
			text = toolActivityHeader + "\n" + text
		}
		segments = append(segments, segment{role: role, text: text, record: record})
	}
	names := map[string]string{}
	inFollowupCluster := false
	clusterToolActivity := false
	for i, msg := range msgs {
		if msg.Role == "user" {
			if msg.Opinion != nil && msg.Opinion.Followup && !msg.Opinion.Final {
				inFollowupCluster = true
				clusterToolActivity = false
			} else if inFollowupCluster && (msg.Opinion == nil || msg.Opinion.Final) {
				inFollowupCluster = false
				clusterToolActivity = false
			}
		}
		switch msg.Role {
		case "system", "user":
			text := messageText(msg)
			if i == lastReal {
				text += "\n\n<user-request>\n" + request + "\n</user-request>"
			}
			if text != "" {
				add(msg.Role, text, false)
			}
		case "assistant":
			calls := advisorToolCalls(msg)
			if inFollowupCluster && len(calls) > 0 {
				clusterToolActivity = true
			}
			if text := messageText(msg); strings.TrimSpace(text) != "" && !(inFollowupCluster && clusterToolActivity) {
				add("assistant", text, false)
			}
			var lines []string
			for _, call := range calls {
				names[call.id] = call.name
				lines = append(lines, "[Tool call] "+call.name+" "+call.arguments)
			}
			if len(lines) > 0 {
				add("user", strings.Join(lines, "\n"), true)
			}
		case "tool":
			if inFollowupCluster {
				clusterToolActivity = true
			}
			name := msg.Name
			if name == "" {
				name = names[msg.ToolCallID]
			}
			add("user", "[Tool result] "+name+"\n"+messageText(msg), true)
		}
	}
	add("user", closing, false)
	out := make([]session.Message, len(segments))
	for i, seg := range segments {
		out[i] = session.Message{Role: seg.role, Content: seg.text}
	}
	return out
}

// mutedHandler discards every callback of the main followup step except stream phases:
// its reply is stored in the session but never shown to the user.
type mutedHandler struct {
	phases StreamPhaseHandler
}

func (mutedHandler) OnContent(string)                   {}
func (mutedHandler) OnToolCall(string, string)          {}
func (mutedHandler) OnToolResult(string, string)        {}
func (mutedHandler) OnUsage(int, int, int)              {}
func (mutedHandler) OnSystem(string)                    {}
func (mutedHandler) OnMaintenanceCall(string, string)   {}
func (mutedHandler) OnMaintenanceResult(string, string) {}
func (h mutedHandler) OnStreamPhase(phase provider.StreamPhase, timeout time.Duration) {
	if h.phases != nil {
		h.phases.OnStreamPhase(phase, timeout)
	}
}
func (mutedHandler) RequestSudoApproval(context.Context, string) (bool, string, error) {
	return false, "", nil
}
func (mutedHandler) RequestSecret(context.Context, string) (string, error) {
	return "", fmt.Errorf("secret input is not available during a second opinion followup")
}
