// agent_orchestration.go — ephemeral worker child execution.
// Runs a single generalist worker child and returns its result.
// Layer: runtime orchestration. Dependencies: provider, session, tools.
package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mariusg0000/blazeai/internal/atomicfile"
	"github.com/mariusg0000/blazeai/internal/config"
	"github.com/mariusg0000/blazeai/internal/platform"
	"github.com/mariusg0000/blazeai/internal/session"
	"github.com/mariusg0000/blazeai/internal/skills"
	"github.com/mariusg0000/blazeai/internal/tools"
	"github.com/mariusg0000/blazeai/internal/workerdef"
)

const defaultChildOverallTimeout = 20 * time.Minute

// workerReportMu serializes memory report numbering and writes across concurrent worker children.
var workerReportMu sync.Mutex

// childHandler suppresses child transcript text but forwards scoped tool activity immediately.
// WHAT:  Bridges child runtime handler events to the parent's agent-activity emitter.
// HOW:   OnUsage tracks the latest prompt token count so that OnToolResult can attach CTX
//
//	data matching main-runtime tool result behavior.
type childHandler struct {
	agentID          string
	emit             func(AgentActivity)
	onText           func(string)
	lastPromptTokens int
}

// OnContent forwards streamed child text only for background jobs (onText set).
func (h childHandler) OnContent(delta string) {
	if h.onText != nil {
		h.onText(delta)
	}
}
func (h childHandler) OnToolCall(name, args string) {
	h.emit(AgentActivity{Agent: h.agentID, Kind: "tool_call", Tool: name, Status: "running", Text: args})
}
func (h childHandler) OnToolResult(name, result string) {
	h.emit(AgentActivity{Agent: h.agentID, Kind: "tool_result", Tool: name, Status: "ok", Text: result, LastPromptTokens: h.lastPromptTokens})
}
func (h *childHandler) OnUsage(promptTokens, cachedTokens, uncachedTokens int) {
	h.lastPromptTokens = promptTokens
}
func (h childHandler) OnSystem(message string) {
	h.emit(AgentActivity{Agent: h.agentID, Kind: "system", Status: "info", Text: message})
}
func (h childHandler) OnMaintenanceCall(name, args string) {
	h.emit(AgentActivity{Agent: h.agentID, Kind: "tool_call", Tool: name, Status: "running", Text: args})
}
func (h childHandler) OnMaintenanceResult(name, result string) {
	h.emit(AgentActivity{Agent: h.agentID, Kind: "tool_result", Tool: name, Status: "ok", Text: result})
}

// RequestSudoApproval declines: sudo approval is not available in workers; the runtime renders the worker wording for this decline, never a user rejection.
func (h childHandler) RequestSudoApproval(context.Context, string) (bool, string, error) {
	return false, "", nil
}

// RequestSecret declines: secret input is not available in workers; the runtime renders the worker wording for this decline. Worker children have no hidden input channel.
func (h childHandler) RequestSecret(context.Context, string) (string, error) {
	return "", nil
}

// childTimeout resolves the call's worker timeout in minutes; nil means the 20 minute default.
func childTimeout(minutes *int) time.Duration {
	if minutes == nil {
		return defaultChildOverallTimeout
	}
	return time.Duration(*minutes) * time.Minute
}

// childParent is the parent state one worker child run reads.
// WHAT: Captured on the turn goroutine when a child starts, so a background job never reads mutable Agent fields. cfg is a per-child snapshot copy, not the shared Agent.Config pointer. rules carries standalone-run profile rules to the child builder only; the worker tool path leaves it empty.
// HOW: emit receives child lifecycle and tool activity; onText receives streamed child text (nil for foreground).
type childParent struct {
	sessionFolder  string
	cfg            *config.Config
	model          string
	os             platform.OS
	promptsFS      fs.FS
	skillsFS       fs.FS
	workDir        string
	transport      string
	maxContext     int
	workerMaxTurns int
	reasoning      string
	rules          string
	loadedSkills   map[string]bool
	emit           func(AgentActivity)
	onText         func(string)
}

// childParent snapshots the parent state a worker child needs. Call on the turn goroutine only.
// HOW: cfg is copied per child, including a per-element copy of the Providers slice and of each element's OAuth credential, so a child's OAuth refresh never writes the parent's Providers backing array and a later ReloadModelAdapters replacement of the parent's catalogs never mutates a running child's config.
func (a *Agent) childParent(emit func(AgentActivity), onText func(string)) childParent {
	cfgCopy := *a.Config
	cfgCopy.Providers = append([]config.Provider(nil), a.Config.Providers...)
	for i := range cfgCopy.Providers {
		if cfgCopy.Providers[i].OAuth != nil {
			oauth := *cfgCopy.Providers[i].OAuth
			cfgCopy.Providers[i].OAuth = &oauth
		}
	}
	// Workers inherit the manual pair, never a temporary model_change pair;
	// configured overrides below still win.
	model, reasoning := a.manualPair()
	if a.Config.WorkerModel != "" {
		model = a.Config.WorkerModel
	}
	if a.Config.WorkerReasoning != "" {
		reasoning = a.Config.WorkerReasoning
	}
	return childParent{
		sessionFolder:  a.Session.Folder,
		cfg:            &cfgCopy,
		model:          model,
		os:             a.OS,
		promptsFS:      a.Builder.PromptsFS,
		skillsFS:       a.Builder.BuiltinSkillsFS,
		workDir:        a.WorkDir,
		transport:      a.Builder.TransportName,
		maxContext:     a.MaxContextTokens(),
		workerMaxTurns: a.Config.WorkerMaxTurns,
		reasoning:      reasoning,
		loadedSkills:   a.snapshotLoadedSkills(),
		emit:           emit,
		onText:         onText,
	}
}

// snapshotLoadedSkills clones the loaded-skill set for the current compaction epoch.
// WHAT: Rebuilds from session history via rebuildSkillSuggestState, so load_skill calls before
// the last compaction summary do not count. Never aliases a.skillState.
// HOW: Nil Session/Builder yields a nil map. Discovery runs only when the session history
// contains a load_skill call and is best-effort (error yields nil discovered, raw loaded
// names only), mirroring rebuildSkillSuggestions.
func (a *Agent) snapshotLoadedSkills() map[string]bool {
	if a.Session == nil || a.Builder == nil {
		return nil
	}
	var discovered map[string]*skills.Skill
	hasLoadSkill := false
	for _, msg := range a.Session.Messages {
		for _, tc := range messageToolCalls(msg) {
			if tc.name == "load_skill" {
				hasLoadSkill = true
			}
		}
	}
	if hasLoadSkill {
		if d, _, err := skills.DiscoverAll(a.WorkDir, a.Builder.BuiltinSkillsFS); err == nil {
			discovered = d
		}
	}
	loaded := rebuildSkillSuggestState(a.Session.Messages, discovered).loaded
	clone := make(map[string]bool, len(loaded))
	for name, ok := range loaded {
		clone[name] = ok
	}
	return clone
}

// runWorker executes one foreground worker task.
// WHAT: Runs a single worker child and persists its session for resume; refuses a resume of a running background worker.
// HOW: Delegates to runWorkerTask with the parent state captured on this turn goroutine.
func (a *Agent) runWorker(ctx context.Context, args tools.WorkerArgs) string {
	if id := strings.TrimSpace(args.SessionID); id != "" {
		if jobID, running := a.jobs.runningWorker(id); running {
			return workerRunningError(id, jobID)
		}
	}
	return runWorkerTask(ctx, a.childParent(a.emitAgentActivity, nil), args)
}

// runWorkerTask runs one worker child and returns its result text, or "error: ..." on failure.
// WHAT: Shared by foreground and background worker calls; skills names pass through to the child call.
// HOW: An unknown skill error is returned undecorated by runChild, so the result is exactly "error: " + that text.
func runWorkerTask(ctx context.Context, parent childParent, args tools.WorkerArgs) string {
	result, err := runChildWithSkills(ctx, parent, args.Task, args.Purpose, args.SessionID, childTimeout(args.Timeout), args.Skills, args.Name)
	if err != nil {
		return "error: " + err.Error()
	}
	return result
}

// workerRunningError is the refusal for a resume of a worker that a background job is still running.
func workerRunningError(sessionID string, jobID int) string {
	return fmt.Sprintf("error: worker %s is running as job #%d; wait for its result or kill it", sessionID, jobID)
}

// emitAgentActivity forwards transient child activity to transports that support it.
func (a *Agent) emitAgentActivity(activity AgentActivity) {
	if handler, ok := a.Handler.(AgentActivityHandler); ok {
		handler.OnAgentActivity(activity)
	}
}

// runOneChild creates, runs, and removes one ephemeral worker child session on the foreground path.
// WHAT: Snapshots the parent state, then runs runChild with foreground activity forwarding.
func (a *Agent) runOneChild(parentCtx context.Context, task string, purpose string, sessionID string, overallTimeout time.Duration) (string, error) {
	return runChild(parentCtx, a.childParent(a.emitAgentActivity, nil), task, purpose, sessionID, overallTimeout)
}

// runChild creates, runs, and removes one ephemeral worker child session.
// WHAT: Executes one worker child bounded only by the call's overall timeout (default 20 minutes) and parent cancellation.
// HOW: The overall timeout never resets and no inactivity limit applies, so a slow LLM response is not cut short.
// A failure reports the session ID and, when the session folder has summary.md or notes.md, their saved paths.
// A worker_done completion returns its report via workerReportBody; without it, the last assistant message is used.
// Reads only the parent snapshot, never the Agent, so it may run on a background job goroutine.
func runChild(parentCtx context.Context, parent childParent, task string, purpose string, sessionID string, overallTimeout time.Duration) (string, error) {
	return runChildWithSkills(parentCtx, parent, task, purpose, sessionID, overallTimeout, nil, "")
}

// runChildWithSkills is runChild with skill names resolved, stored per worker session, and rendered in the child prompt.
// WHAT: Unknown skill names fail before any session folder is created or changed and are returned undecorated; the same holds for named-worker definition and gate errors.
// HOW: Delegates to runChildCore; formatChildError decoration is skipped only for unknownSkillError, workerDefinitionError, and workerRequiredSkillsError.
func runChildWithSkills(parentCtx context.Context, parent childParent, task string, purpose string, sessionID string, overallTimeout time.Duration, skillNames []string, name string) (string, error) {
	run, err := runChildCore(parentCtx, parent, childCall{task: task, purpose: purpose, sessionID: sessionID, timeout: overallTimeout, writeReport: true, skills: skillNames, name: name})
	if err != nil {
		var unknown *unknownSkillError
		var definitionErr *workerDefinitionError
		var requiredErr *workerRequiredSkillsError
		if errors.As(err, &unknown) || errors.As(err, &definitionErr) || errors.As(err, &requiredErr) {
			return "", err
		}
		// Decorate failures before they reach the parent so resume always uses the exact session ID.
		childID := run.sessionID
		if childID == "" {
			generatedID, randErr := shortChildID()
			if randErr != nil {
				return "", errors.Join(err, randErr)
			}
			childID = generatedID
		}
		return "", formatChildError(childID, run.folder, err)
	}
	if run.status == "completed-with-warning" {
		warning := "status: completed-with-warning\n" + notesLinePath(run.notesPath) + "worker_done was not called; the last assistant message was used.\n\n"
		return formatChildResult(run.sessionID, warning, run.answer), nil
	}
	return formatChildResult(run.sessionID, "", run.body), nil
}

// WorkerRequest describes one standalone worker run for RunWorker.
// WHAT: Carries the same parent state a worker tool call snapshots, without a parent Agent. Rules is rendered in the worker system prompt on every call and is never stored in task.md or any session message. Skills names skills resolved, stored per worker session, and rendered in the worker system prompt like the worker tool path.
// HOW: Root holds workers/<id>; SessionID empty starts a new session, non-empty resumes it. OnStart runs after the
// session is opened and before the child agent is built; its error aborts the run. OnActivity may be nil.
type WorkerRequest struct {
	Root             string
	SessionID        string
	Task             string
	Name             string
	Config           *config.Config
	Model            string
	ReasoningLevel   string
	OS               platform.OS
	PromptsFS        fs.FS
	SkillsFS         fs.FS
	WorkDir          string
	MaxContextTokens int
	MaxTurns         int
	Timeout          time.Duration
	Rules            string
	Skills           []string
	OnStart          func(sessionID, folder string) error
	OnActivity       func(AgentActivity)
}

// WorkerResult is the structured outcome of RunWorker.
// WHAT: Status is done, followup, or completed-with-warning (worker_done not called; last assistant message used).
// HOW: SessionID is set whenever the session id is known, including on error. NotesPath is set when notes.md exists.
type WorkerResult struct {
	SessionID string
	Status    string
	Outcome   string
	Answer    string
	NotesPath string
}

// RunWorker runs one standalone worker child without a parent Agent and without writing a memory report.
// WHAT: Used by headless worker runs; the worker tool path keeps its own report and text formatting and never sets Rules.
// HOW: Runs the shared worker core with transport "exec" and the request's reasoning level; errors are returned plain.
func RunWorker(ctx context.Context, req WorkerRequest) (WorkerResult, error) {
	emit := req.OnActivity
	if emit == nil {
		emit = func(AgentActivity) {}
	}
	parent := childParent{
		sessionFolder:  req.Root,
		cfg:            req.Config,
		model:          req.Model,
		os:             req.OS,
		promptsFS:      req.PromptsFS,
		skillsFS:       req.SkillsFS,
		workDir:        req.WorkDir,
		transport:      "exec",
		maxContext:     req.MaxContextTokens,
		workerMaxTurns: req.MaxTurns,
		reasoning:      req.ReasoningLevel,
		rules:          req.Rules,
		emit:           emit,
	}
	run, err := runChildCore(ctx, parent, childCall{task: req.Task, sessionID: req.SessionID, timeout: req.Timeout, onStart: req.OnStart, skills: req.Skills, name: req.Name, standalone: true})
	result := WorkerResult{SessionID: run.sessionID, Status: run.status, Outcome: run.outcome, Answer: run.answer, NotesPath: run.notesPath}
	return result, err
}

// childCall is one worker child invocation.
// WHAT: Inputs of runChildCore that differ between the worker tool and RunWorker. skills holds unresolved skill names from the caller.
// HOW: writeReport saves done reports to the parent memory folder (tool path only); onStart is optional.
type childCall struct {
	task        string
	purpose     string
	sessionID   string
	timeout     time.Duration
	writeReport bool
	onStart     func(sessionID, folder string) error
	skills      []string
	name        string
	standalone  bool
}

// effectiveWorkerName returns the trimmed name, or the builtin name when empty.
func effectiveWorkerName(name string) string {
	if n := strings.TrimSpace(name); n != "" {
		return n
	}
	return workerdef.BuiltinName
}

// checkWorkerResumeName refuses a resume whose persisted worker name differs from the call name.
// WHAT: Missing folder leaves the not-found error to openWorkerSession; missing or empty persisted name and mismatch are *workerDefinitionError stating call and persisted names.
func checkWorkerResumeName(mainFolder, sessionID, effective string) error {
	id := strings.TrimSpace(sessionID)
	if id == "" || !validChildID(id) {
		return nil
	}
	folder := filepath.Join(mainFolder, "workers", id)
	if info, err := os.Stat(folder); err != nil || !info.IsDir() {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(folder, "worker"))
	if err != nil {
		if os.IsNotExist(err) {
			return &workerDefinitionError{err: fmt.Errorf("worker %q cannot resume session %s: missing persisted worker name", effective, id)}
		}
		return &workerDefinitionError{err: fmt.Errorf("cannot read persisted worker name: %w", err)}
	}
	persisted := strings.TrimSpace(string(data))
	if persisted == "" {
		return &workerDefinitionError{err: fmt.Errorf("worker %q cannot resume session %s: missing persisted worker name", effective, id)}
	}
	if persisted != effective {
		return &workerDefinitionError{err: fmt.Errorf("worker name mismatch for session %s: persisted worker %q, call worker %q", id, persisted, effective)}
	}
	return nil
}

// unknownSkillError refuses a worker call naming a skill that cannot be resolved.
// WHAT: Carries the caller-supplied name verbatim; the tool result is exactly "error: " + Error().
// HOW: Produced before any session folder is created or changed; runChild returns it undecorated.
type unknownSkillError struct{ name string }

func (e *unknownSkillError) Error() string {
	return fmt.Sprintf("unknown skill %q; use a name from [SKILLS]", e.name)
}

// resolveWorkerSkills resolves caller skill names to canonical ids.
// WHAT: Discovers skills once and resolves each name like load_skill; duplicates by resolved id collapse in first-seen order.
// HOW: Unknown name returns *unknownSkillError; discovery failure is a plain run error.
func resolveWorkerSkills(workDir string, skillsFS fs.FS, names []string) ([]string, error) {
	if len(names) == 0 {
		return nil, nil
	}
	discovered, _, err := skills.DiscoverAll(workDir, skillsFS)
	if err != nil {
		return nil, fmt.Errorf("skills discovery: %w", err)
	}
	resolved := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		id, err := skills.Resolve(name, discovered)
		if err != nil {
			return nil, &unknownSkillError{name: name}
		}
		if !seen[id] {
			seen[id] = true
			resolved = append(resolved, id)
		}
	}
	return resolved, nil
}

// readWorkerSkills reads stored resolved skill ids from <folder>/skills.
// WHAT: Absent file means no skills; one id per line.
// HOW: Read errors other than not-exist are run errors.
func readWorkerSkills(folder string) ([]string, error) {
	path := filepath.Join(folder, "skills")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("cannot read worker skills: %w", err)
	}
	var ids []string
	for _, line := range strings.Split(string(data), "\n") {
		if id := strings.TrimSpace(line); id != "" {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// persistWorkerSkills merges incoming resolved ids into stored ids and writes the file when the set changed.
// WHAT: Empty incoming leaves stored ids untouched (no write); merged order is stored ids then new ids not already present, first-seen, deduped by resolved id. Returns the final stored ids for the prompt builder.
// HOW: Writes one id per line with trailing newline via atomicfile.Write, only when the merged set differs from stored.
func persistWorkerSkills(folder string, stored, incoming []string) ([]string, error) {
	if len(incoming) == 0 {
		return stored, nil
	}
	merged := append([]string(nil), stored...)
	seen := make(map[string]bool, len(merged)+len(incoming))
	for _, id := range merged {
		seen[id] = true
	}
	changed := false
	for _, id := range incoming {
		if !seen[id] {
			seen[id] = true
			merged = append(merged, id)
			changed = true
		}
	}
	if !changed {
		return merged, nil
	}
	content := strings.Join(merged, "\n") + "\n"
	if err := atomicfile.Write(filepath.Join(folder, "skills"), []byte(content), 0600); err != nil {
		return nil, fmt.Errorf("cannot save worker skills: %w", err)
	}
	return merged, nil
}

// childRun is the structured outcome of runChildCore.
// WHAT: Holds the session identity and result fields; on error, the identity fields are set when already known.
// HOW: body is the formatted worker_done result text, set only when writeReport is true and the run completed.
type childRun struct {
	sessionID string
	folder    string
	status    string
	outcome   string
	answer    string
	notesPath string
	body      string
}

// runChildCore creates, runs, and removes one ephemeral worker child session and returns its structured result.
// WHAT: Bounded by the call's timeout and parent cancellation. Errors are plain; callers decorate them. Skill names are validated before the session folder is touched, merged into the stored skills file, and rendered from stored ids in the system prompt on every call.
// HOW: The timeout never resets and no inactivity limit applies. A worker_done completion is used as the answer; without
// it, the last assistant message is used with status completed-with-warning. Reads only the parent snapshot, never the
// Agent, so it may run on a background job goroutine.
func runChildCore(parentCtx context.Context, parent childParent, call childCall) (run childRun, err error) {
	childID := strings.TrimSpace(call.sessionID)
	if strings.TrimSpace(call.task) == "" {
		return run, fmt.Errorf("worker task is empty")
	}
	// Named tool calls load and gate the definition before any session folder is created or changed.
	// Standalone calls carry headless-resolved settings; empty/Generalist names take the plain skill path.
	effectiveName := effectiveWorkerName(call.name)
	run.sessionID = childID
	if err := checkWorkerResumeName(parent.sessionFolder, call.sessionID, effectiveName); err != nil {
		return run, err
	}
	effectiveModel := parent.model
	effectiveReasoning := parent.reasoning
	effectiveMaxTurns := parent.workerMaxTurns
	effectiveMaxContext := parent.maxContext
	var defBody string
	var named bool
	var incomingSkills []string
	if !call.standalone && strings.TrimSpace(call.name) != "" && effectiveName != workerdef.BuiltinName {
		named = true
		plan, err := prepareWorkerLaunch(parent, effectiveName, call.skills)
		if err != nil {
			return run, err
		}
		incomingSkills = plan.resolvedSkills
		effectiveModel = plan.settings.model
		effectiveReasoning = plan.settings.reasoning
		effectiveMaxTurns = plan.settings.maxTurns
		effectiveMaxContext = plan.settings.maxContextTokens
		if plan.def != nil {
			defBody = plan.def.Body
		}
	} else {
		incomingSkills, err = resolveWorkerSkills(parent.workDir, parent.skillsFS, call.skills)
		if err != nil {
			return run, err
		}
	}
	childFolder, childSession, resolvedID, resumed, err := openWorkerSession(parent.sessionFolder, call.sessionID)
	if resolvedID != "" {
		childID = resolvedID
	}
	run.sessionID = childID
	if err != nil {
		return run, err
	}
	run.folder = childFolder
	if !resumed {
		if err := atomicfile.Write(filepath.Join(childFolder, "worker"), []byte(effectiveName+"\n"), 0600); err != nil {
			return run, fmt.Errorf("cannot save worker name: %w", err)
		}
	}
	storedSkills, err := readWorkerSkills(childFolder)
	if err != nil {
		return run, err
	}
	workerSkills, err := persistWorkerSkills(childFolder, storedSkills, incomingSkills)
	if err != nil {
		return run, err
	}
	displayID := fmt.Sprintf("[%s_%s]", effectiveName, childID)

	parent.emit(AgentActivity{Agent: displayID, Kind: "started", Status: "running", Text: strings.TrimSpace(call.purpose)})
	completionStatus := "completed"
	defer func() {
		if err != nil {
			kind := "failed"
			if strings.Contains(err.Error(), "timed out") {
				kind = "timed out"
			} else if strings.Contains(err.Error(), "cancelled") {
				kind = "cancelled"
			}
			parent.emit(AgentActivity{Agent: displayID, Kind: kind, Status: "error", Text: err.Error()})
			return
		}
		parent.emit(AgentActivity{Agent: displayID, Kind: "completed", Status: "ok", Text: completionStatus})
	}()

	if call.onStart != nil {
		if err := call.onStart(childID, childFolder); err != nil {
			return run, err
		}
	}
	child, err := newAgent(parent.cfg, childSession, parent.os, parent.promptsFS, parent.skillsFS, parent.workDir, &childHandler{agentID: displayID, emit: parent.emit, onText: parent.onText}, parent.transport, effectiveModel, effectiveReasoning, effectiveMaxContext)
	if err != nil {
		return run, fmt.Errorf("cannot initialize worker child %q: %w", displayID, err)
	}
	child.TurnBudget = effectiveMaxTurns
	child.Builder.Worker = true
	child.Builder.Rules = parent.rules
	if named {
		child.Builder.Rules = defBody
	}
	child.Builder.WorkerSkills = workerSkills
	if child.Compactor != nil {
		child.Compactor.Worker = true
	}
	request, err := prepareWorkerTask(childFolder, call.task, resumed)
	if err != nil {
		return run, err
	}
	child.Builder.Request = request

	if resumed && child.Compactor != nil {
		if err := child.Compactor.RebuildForResume(childSession); err != nil {
			return run, fmt.Errorf("cannot rebuild worker session summaries: %w", err)
		}
	}

	completion := ""
	var done tools.WorkerDoneArgs
	child.BaseTools.Register(tools.NewWorkerDoneTool(func(args tools.WorkerDoneArgs) {
		done = args
		completion = args.Answer
		child.Completion = completion
	}))
	child.BaseTools.Register(tools.NewCompactTool(func() { child.compactionRequested = true }))
	child.BaseTools.Register(tools.NewAppendNoteTool(func() string { return childFolder }))
	filteredNames := make([]string, 0, len(child.BaseTools.All()))
	for _, tool := range child.BaseTools.All() {
		if tool.Name() != "worker" && tool.Name() != "load_skill" {
			filteredNames = append(filteredNames, tool.Name())
		}
	}
	if !containsToolName(filteredNames, "worker_done") {
		filteredNames = append(filteredNames, "worker_done")
	}
	child.Tools, err = child.BaseTools.Filter(filteredNames)
	if err != nil {
		return run, fmt.Errorf("cannot build worker child tool registry for %q: %w", displayID, err)
	}
	child.Completion = ""

	otctx, otCancel := context.WithTimeout(parentCtx, call.timeout)
	defer otCancel()
	child.Deadline = time.Now().Add(call.timeout)

	input := buildChildInput(resumed)
	if err := child.RunTurn(otctx, input); err != nil {
		if parentCtx.Err() != nil {
			return run, fmt.Errorf("worker child %q cancelled: %w", displayID, parentCtx.Err())
		}
		if otctx.Err() != nil {
			return run, fmt.Errorf("worker child %q timed out after %s", displayID, call.timeout)
		}
		return run, fmt.Errorf("worker child %q failed: %w", displayID, err)
	}
	run.notesPath = notesPathOf(childFolder)
	if completion == "" {
		completion = lastAssistantAnswer(childSession)
		if completion == "" {
			return run, fmt.Errorf("worker child %q incomplete: worker_done was not called and no final assistant answer was available", displayID)
		}
		completionStatus = "completed-with-warning"
		run.status = "completed-with-warning"
		run.answer = completion
		return run, nil
	}
	run.status = done.Status
	run.outcome = done.Outcome
	run.answer = done.Answer
	if call.writeReport {
		body, err := workerReportBody(parent.sessionFolder, childFolder, done)
		if err != nil {
			return run, err
		}
		run.body = body
	}
	return run, nil
}

// workerReportBody builds the worker_done result body and saves done reports to the main session.
// WHAT: followup returns the answer inline. done saves the answer as memory/<NNN>-<outcome slug>.md in the
// main session folder and return status, outcome, and a report path. When the child session folder holds notes.md,
// a "notes: <path>" line follows the status line (followup) or the report line (done).
// HOW: NNN is the highest numeric prefix of existing memory entries plus one, starting at 001; the file is
// written atomically. Write and directory failures are returned as errors, with no fallback.
func workerReportBody(mainFolder, childFolder string, done tools.WorkerDoneArgs) (string, error) {
	if done.Status == "followup" {
		return "status: followup\n" + notesLine(childFolder) + "\n" + done.Answer, nil
	}
	// Background workers may finish concurrently; the lock keeps NNN numbers distinct.
	workerReportMu.Lock()
	defer workerReportMu.Unlock()
	dir := filepath.Join(mainFolder, "memory")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", fmt.Errorf("cannot create worker memory directory: %w", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("cannot read worker memory directory: %w", err)
	}
	path := filepath.Join(dir, fmt.Sprintf("%03d-%s.md", nextMemoryNumber(entries), tools.WorkerReportName(done.Outcome)))
	content := fmt.Sprintf("status: %s\noutcome: %s\n\n%s\n", done.Status, done.Outcome, done.Answer)
	if err := atomicfile.Write(path, []byte(content), 0600); err != nil {
		return "", fmt.Errorf("cannot write worker report: %w", err)
	}
	body := fmt.Sprintf("status: %s\noutcome: %s\nreport: %s", done.Status, done.Outcome, path)
	if notes := notesLine(childFolder); notes != "" {
		body += "\n" + strings.TrimSuffix(notes, "\n")
	}
	return body, nil
}

// notesLine returns "notes: <path>\n" when the child session folder holds a regular notes.md, else "".
// WHAT: Lets the parent find the worker's saved notes in successful results.
// HOW: Read-only stat; an empty folder or a missing file adds nothing.
func notesLine(childFolder string) string {
	return notesLinePath(notesPathOf(childFolder))
}

// notesPathOf returns <childFolder>/notes.md when it is a regular file, else "".
// WHAT: Gives the saved notes location of a worker session, for results and resume metadata.
// HOW: Read-only stat; an empty folder or a missing file yields "".
func notesPathOf(childFolder string) string {
	if childFolder == "" {
		return ""
	}
	path := filepath.Join(childFolder, "notes.md")
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
		return path
	}
	return ""
}

// notesLinePath formats a "notes: <path>" line for a non-empty notes path, else "".
func notesLinePath(path string) string {
	if path == "" {
		return ""
	}
	return fmt.Sprintf("notes: %s\n", path)
}

// nextMemoryNumber returns one more than the highest numeric prefix among memory entry names.
// WHAT: Numbers report files sequentially; names without a digits-only prefix before the first '-' are ignored.
// HOW: Reads the prefix with strings.Cut; no collision handling beyond this numbering.
func nextMemoryNumber(entries []os.DirEntry) int {
	highest := 0
	for _, entry := range entries {
		prefix, _, _ := strings.Cut(entry.Name(), "-")
		if prefix == "" || strings.Trim(prefix, "0123456789") != "" {
			continue
		}
		if n, err := strconv.Atoi(prefix); err == nil && n > highest {
			highest = n
		}
	}
	return highest + 1
}

// containsToolName reports whether a capability is already explicitly declared.
func containsToolName(names []string, wanted string) bool {
	for _, name := range names {
		if name == wanted {
			return true
		}
	}
	return false
}

// lastAssistantAnswer returns a final assistant text answer when no worker_done callback ran.
// WHAT: Extracts only a plain assistant message, never a tool-call message.
// HOW: Inspects the child session backwards and accepts the last assistant string without tool calls.
func lastAssistantAnswer(child *session.Session) string {
	for i := len(child.Messages) - 1; i >= 0; i-- {
		message := child.Messages[i]
		if message.Role != "assistant" || message.ToolCalls != nil {
			continue
		}
		answer, ok := message.Content.(string)
		if ok && strings.TrimSpace(answer) != "" {
			return strings.TrimSpace(answer)
		}
		return ""
	}
	return ""
}

// formatChildResult prefixes every child result with the worker session identity.
// WHAT: Makes the worker session id available to the parent.
// HOW: Returns the optional warning, the exact id line, a blank line, then the answer.
func formatChildResult(childID, warning, answer string) string {
	return fmt.Sprintf("%sworker session id: %s\n\n%s", warning, childID, answer)
}

// formatChildError adds exact resume metadata, saved progress, and saved notes to a child failure.
// WHAT: Makes failed child sessions resumable by the parent model; a session folder holding summary.md also
// reports that file's path as saved progress, and one holding notes.md reports that file's path as saved notes.
// HOW: Read-only checks of sessionFolder/summary.md and sessionFolder/notes.md, independent of each other; an empty
// folder (session not opened) or a missing file adds no line. Lines precede the resume hint.
func formatChildError(childID, sessionFolder string, err error) error {
	savedProgress := ""
	savedNotes := ""
	if sessionFolder != "" {
		summary := filepath.Join(sessionFolder, "summary.md")
		if info, statErr := os.Stat(summary); statErr == nil && info.Mode().IsRegular() {
			savedProgress = fmt.Sprintf("Saved progress: %s\n", summary)
		}
		notes := filepath.Join(sessionFolder, "notes.md")
		if info, statErr := os.Stat(notes); statErr == nil && info.Mode().IsRegular() {
			savedNotes = fmt.Sprintf("Saved notes: %s\n", notes)
		}
	}
	return fmt.Errorf("worker session id: %s\n%s\n%s%sResume with session_id=%q", childID, err, savedProgress, savedNotes, childID)
}

// shortChildID generates a compact 6-character hex identifier for child sessions.
func shortChildID() (string, error) {
	b := make([]byte, 3)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("cannot generate child session id: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// prepareWorkerTask returns the worker prompt REQUEST and persists it as task.md in the worker folder.
// WHAT: A new worker stores the trimmed task; a resumed worker appends "\n\n[UPDATE]\n" plus the trimmed new task to the stored one.
// HOW: A missing or unreadable task.md on resume, or a write failure, is an error; the child must not run.
func prepareWorkerTask(folder, task string, resumed bool) (string, error) {
	path := filepath.Join(folder, "task.md")
	request := strings.TrimSpace(task)
	if resumed {
		data, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("cannot read worker task: %w", err)
		}
		request = string(data) + "\n\n[UPDATE]\n" + request
	}
	if err := atomicfile.Write(path, []byte(request), 0600); err != nil {
		return "", fmt.Errorf("cannot save worker task: %w", err)
	}
	return request, nil
}

// buildChildInput creates the child turn input for a new task or a resume request.
// WHAT: Sends only a marker plus a short directive; the request itself lives in the system prompt.
// HOW: New and resumed children use distinct task markers.
func buildChildInput(resumed bool) string {
	if resumed {
		return "[RESUME TASK]\nComplete the updated request in the system prompt."
	}
	return "[CHILD TASK]\nComplete the request in the system prompt."
}

// openWorkerSession creates or resumes a persistent worker session beneath the main session.
// WHAT: Resolves the workers/<session_id> sub-session for a task.
// HOW: Empty id generates a new sub-session; a present id must already exist.
func openWorkerSession(mainFolder, id string) (string, *session.Session, string, bool, error) {
	id = strings.TrimSpace(id)
	if id != "" && !validChildID(id) {
		return "", nil, id, false, fmt.Errorf("invalid child session id %q", id)
	}
	root := filepath.Join(mainFolder, "workers")
	if id == "" {
		if err := os.MkdirAll(root, 0700); err != nil {
			return "", nil, "", false, fmt.Errorf("cannot create worker sessions directory: %w", err)
		}
		for attempt := 0; attempt < 100; attempt++ {
			candidate, randErr := shortChildID()
			if randErr != nil {
				return "", nil, "", false, randErr
			}
			folder := filepath.Join(root, candidate)
			if err := os.Mkdir(folder, 0700); err != nil {
				if os.IsExist(err) {
					continue
				}
				return "", nil, candidate, false, fmt.Errorf("cannot create worker session %q: %w", candidate, err)
			}
			child := &session.Session{Messages: []session.Message{}, Folder: folder}
			if err := child.Save(); err != nil {
				return "", nil, candidate, false, fmt.Errorf("cannot initialize worker session %q: %w", candidate, err)
			}
			return folder, child, candidate, false, nil
		}
		return "", nil, "", false, fmt.Errorf("cannot generate a unique worker session id")
	}
	folder := filepath.Join(root, id)
	info, err := os.Stat(folder)
	if err == nil {
		if !info.IsDir() {
			return "", nil, id, false, fmt.Errorf("worker session path is not a directory: %s", folder)
		}
		child, err := session.Load(folder)
		if err != nil {
			return "", nil, id, false, fmt.Errorf("cannot resume worker session %q: %w", id, err)
		}
		return folder, child, id, true, nil
	} else if !os.IsNotExist(err) {
		return "", nil, id, false, fmt.Errorf("cannot inspect worker session %q: %w", id, err)
	}
	return "", nil, id, false, fmt.Errorf("worker session not found: %s", id)
}

// validChildID rejects path separators and traversal from resume identifiers.
func validChildID(id string) bool {
	if id == "" || id == "." || id == ".." || filepath.Base(id) != id {
		return false
	}
	for _, r := range id {
		if !(r == '-' || r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}
