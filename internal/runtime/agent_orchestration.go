// agent_orchestration.go — ephemeral worker child execution.
// Runs a single generalist worker child and returns its result.
// Layer: runtime orchestration. Dependencies: provider, session, tools.
package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
	"github.com/mariusg0000/blazeai/internal/tools"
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
func (h childHandler) RequestSudoApproval(context.Context, string) (bool, string, error) {
	return false, "", nil
}

// RequestSecret declines: worker children have no hidden input channel.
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
// WHAT: Captured on the turn goroutine when a child starts, so a background job never reads mutable Agent fields.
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
	emit           func(AgentActivity)
	onText         func(string)
}

// childParent snapshots the parent state a worker child needs. Call on the turn goroutine only.
func (a *Agent) childParent(emit func(AgentActivity), onText func(string)) childParent {
	model := ""
	if a.Config != nil {
		model = strings.TrimSpace(a.Config.Roles.Worker)
	}
	if model == "" {
		model = a.ModelID
	}
	return childParent{
		sessionFolder:  a.Session.Folder,
		cfg:            a.Config,
		model:          model,
		os:             a.OS,
		promptsFS:      a.Builder.PromptsFS,
		skillsFS:       a.Builder.BuiltinSkillsFS,
		workDir:        a.WorkDir,
		transport:      a.Builder.TransportName,
		maxContext:     a.MaxContextTokens(),
		workerMaxTurns: a.Config.WorkerMaxTurns,
		emit:           emit,
		onText:         onText,
	}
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
// WHAT: Shared by foreground and background worker calls.
func runWorkerTask(ctx context.Context, parent childParent, args tools.WorkerArgs) string {
	result, err := runChild(ctx, parent, args.Task, args.Purpose, args.SessionID, childTimeout(args.Timeout))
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
func runChild(parentCtx context.Context, parent childParent, task string, purpose string, sessionID string, overallTimeout time.Duration) (result string, err error) {
	childID := strings.TrimSpace(sessionID)
	childFolder := ""
	// Decorate failures before they reach the parent so resume always uses the exact session ID.
	defer func() {
		if err != nil {
			if childID == "" {
				childID = shortChildID()
			}
			err = formatChildError(childID, childFolder, err)
		}
	}()

	if strings.TrimSpace(task) == "" {
		return "", fmt.Errorf("worker task is empty")
	}
	childFolder, childSession, resolvedID, resumed, err := openWorkerSession(parent.sessionFolder, sessionID)
	if resolvedID != "" {
		childID = resolvedID
	}
	if err != nil {
		return "", err
	}
	if childID == "" {
		childID = resolvedID
	}
	displayID := fmt.Sprintf("[worker_%s]", childID)

	parent.emit(AgentActivity{Agent: displayID, Kind: "started", Status: "running", Text: strings.TrimSpace(purpose)})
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

	child, err := newChildAgent(parent.cfg, childSession, parent.os, parent.promptsFS, parent.skillsFS, parent.workDir, &childHandler{agentID: displayID, emit: parent.emit, onText: parent.onText}, parent.transport, parent.model, parent.maxContext)
	if err != nil {
		return "", fmt.Errorf("cannot initialize worker child %q: %w", displayID, err)
	}
	child.TurnBudget = parent.workerMaxTurns
	child.Builder.Worker = true
	if child.Compactor != nil {
		child.Compactor.Worker = true
	}
	request, err := prepareWorkerTask(childFolder, task, resumed)
	if err != nil {
		return "", err
	}
	child.Builder.Request = request

	if resumed && child.Compactor != nil {
		if err := child.Compactor.RebuildForResume(childSession); err != nil {
			return "", fmt.Errorf("cannot rebuild worker session summaries: %w", err)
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
		return "", fmt.Errorf("cannot build worker child tool registry for %q: %w", displayID, err)
	}
	child.Completion = ""

	otctx, otCancel := context.WithTimeout(parentCtx, overallTimeout)
	defer otCancel()
	child.Deadline = time.Now().Add(overallTimeout)

	input := buildChildInput(resumed)
	if err := child.RunTurn(otctx, input); err != nil {
		if parentCtx.Err() != nil {
			return "", fmt.Errorf("worker child %q cancelled: %w", displayID, parentCtx.Err())
		}
		if otctx.Err() != nil {
			return "", fmt.Errorf("worker child %q timed out after %s", displayID, overallTimeout)
		}
		return "", fmt.Errorf("worker child %q failed: %w", displayID, err)
	}
	if completion == "" {
		completion = lastAssistantAnswer(childSession)
		if completion == "" {
			return "", fmt.Errorf("worker child %q incomplete: worker_done was not called and no final assistant answer was available", displayID)
		}
		warning := "status: completed-with-warning\n" + notesLine(childFolder) + "worker_done was not called; the last assistant message was used.\n\n"
		completionStatus = "completed-with-warning"
		return formatChildResult(childID, warning, completion), nil
	}
	body, err := workerReportBody(parent.sessionFolder, childFolder, done)
	if err != nil {
		return "", err
	}
	return formatChildResult(childID, "", body), nil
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
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", fmt.Errorf("cannot create worker memory directory: %w", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("cannot read worker memory directory: %w", err)
	}
	path := filepath.Join(dir, fmt.Sprintf("%03d-%s.md", nextMemoryNumber(entries), tools.WorkerReportName(done.Outcome)))
	content := fmt.Sprintf("status: %s\noutcome: %s\n\n%s\n", done.Status, done.Outcome, done.Answer)
	if err := atomicfile.Write(path, []byte(content), 0644); err != nil {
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
	if childFolder == "" {
		return ""
	}
	path := filepath.Join(childFolder, "notes.md")
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
		return fmt.Sprintf("notes: %s\n", path)
	}
	return ""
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

// shortChildID generates a compact 5-character hex identifier for child sessions.
func shortChildID() string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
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
	if err := atomicfile.Write(path, []byte(request), 0644); err != nil {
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
		if err := os.MkdirAll(root, 0755); err != nil {
			return "", nil, "", false, fmt.Errorf("cannot create worker sessions directory: %w", err)
		}
		for attempt := 0; attempt < 100; attempt++ {
			candidate := shortChildID()
			folder := filepath.Join(root, candidate)
			if err := os.Mkdir(folder, 0755); err != nil {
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
