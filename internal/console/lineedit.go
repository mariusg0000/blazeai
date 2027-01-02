// lineedit.go — self-owned raw-mode line editor for the console REPL.
// Purpose: Replace the vendored readline fork with a minimal editor that renders the
// prompt, notify line, and buffer with relative cursor moves only.
// Layer: console transport input. Dependencies: os, golang.org/x/term.
package console

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"
)

// ErrInterrupt is returned by ReadLine when the user presses Ctrl+C.
var ErrInterrupt = errors.New("interrupt")

// ErrWake is returned by ReadLine when an armed background job wake fires.
// The wake fires at once with an empty buffer, or once a draft has been idle for wakeIdleDelay;
// the draft is then kept and restored by the next ReadLine.
var ErrWake = errors.New("wake")

// ErrSubmitAction is returned by ReadLine when a registered submit action fires.
// The submitted line is the action's return value; the caller handles it like a
// submitted line without running the normal command path.
var ErrSubmitAction = errors.New("submit action")

// wakeIdleDelay is how long a draft must stay untouched before an armed wake fires.
const wakeIdleDelay = 10 * time.Second

// Bracketed paste DECSET/DECRST sequences. Arming makes the terminal wrap
// pasted text in ESC[200~ ... ESC[201~, so pasted newlines stay in the buffer.
const (
	bracketedPasteOn  = "\x1b[?2004h"
	bracketedPasteOff = "\x1b[?2004l"
)

// LineEditor owns raw-mode input for one console REPL.
type LineEditor struct {
	out           io.Writer
	in            *os.File
	prompt        func() string
	statusLine    func() string
	history       []string
	histPos       int
	histDraft     string
	histActive    bool
	buf           []rune
	pos           int
	notify        string
	notifyActive  bool
	header        string
	submitStyle   func(string) string
	submitWidth   func() int
	startCols     int
	rows          int
	cols          int
	lastCursorRow int
	laneRows      int
	raw           bool
	savedState    *term.State
	pasteArmed    bool
	actions       map[byte]func()
	submitActions map[byte]func() string
	keyActions    map[int]func()
	mu            sync.Mutex
	wakeCh        chan struct{}
	wakeArmed     bool
	lastKey       time.Time
	idleDelay     time.Duration
	draft         []rune
	draftPos      int
	hasDraft      bool
}

// NewLineEditor creates a line editor writing to out and reading raw keys from in.
//
// WHAT:  Builds an editor bound to a terminal input file and output writer.
// PARAMS: out — output writer; in — raw terminal input; prompt — prompt callback, may be nil.
// RETURNS: configured editor.
func NewLineEditor(out io.Writer, in *os.File, prompt func() string) *LineEditor {
	return &LineEditor{out: out, in: in, prompt: prompt, idleDelay: wakeIdleDelay}
}

// ReadLine reads one line in raw mode until Enter, Ctrl+C, Ctrl+D, or context cancel.
//
// WHAT:  Drives the interactive editor loop and returns the submitted buffer.
// HOW:   Starts from the draft saved by an earlier wake, if any; a wake that fires with a
// draft saves it and returns ErrWake, and the loop wakes on time for an idle draft.
// RETURNS: submitted line, ErrInterrupt on Ctrl+C, io.EOF on Ctrl+D with an empty buffer,
// ErrWake when an armed wake fires, ErrSubmitAction when a submit action fires,
// or a context error wrapped with the cancellation cause.
func (e *LineEditor) ReadLine(ctx context.Context) (line string, err error) {
	if err := e.enterRaw(); err != nil {
		return "", fmt.Errorf("cannot read line: %w", err)
	}
	// Disarm bracketed paste on every return path (Enter, Ctrl+C, Ctrl+D,
	// cancellation, read error) so the terminal is never left paste-armed.
	defer func() {
		e.writeBracketedPaste(false)
		if restoreErr := e.exitRaw(); restoreErr != nil && err == nil {
			line = ""
			err = restoreErr
		}
	}()
	e.writeBracketedPaste(true)

	e.mu.Lock()
	e.buf = nil
	e.pos = 0
	if e.hasDraft {
		e.buf = e.draft
		e.pos = e.draftPos
		e.draft = nil
		e.hasDraft = false
	}
	e.lastKey = time.Now()
	e.histDraft = ""
	e.histActive = false
	e.histPos = len(e.history)
	e.lastCursorRow = 0
	e.mu.Unlock()

	if err := e.updateSize(); err != nil {
		return "", err
	}
	e.render()

	for {
		if e.takeWake() {
			e.saveDraft()
			e.clearFrame()
			return "", ErrWake
		}
		woke, err := e.waitInput(ctx, e.wakeSignal(), e.wakeDeadline())
		if err == nil && woke {
			continue
		}
		var event keyEvent
		if err == nil {
			event, err = e.readKey(ctx)
		}
		if err != nil {
			e.endFrame("")
			if ctxErr := ctx.Err(); ctxErr != nil {
				return "", fmt.Errorf("line editor cancelled: %w", ctxErr)
			}
			return "", err
		}
		e.markKey()

		// Decide, mutate, and render under e.mu per keypress so a concurrent
		// lane refresh never reads a torn buffer; the lock is released before
		// the next blocking wait for input. Registered actions run after
		// unlocking, because their callbacks may re-enter the editor.
		var (
			submitLine string
			submit     bool
			interrupt  bool
			emptyEOF   bool
			skipRender bool
			action     bool
			didKeyAct  bool
			actionKey  int
		)
		e.mu.Lock()
		switch event.key {
		case keyEnter:
			submitLine = string(e.buf)
			e.wakeArmed = false
			submit = true
		case keyCtrlC:
			interrupt = true
		case keyEOF:
			if len(e.buf) == 0 {
				emptyEOF = true
			} else {
				e.deleteAt()
			}
		case keyRune:
			e.insertRunes(event.runes)
			// A repaint per pasted rune is quadratic output; the end marker repaints once.
			skipRender = e.pasteArmed
		case keyBackspace:
			e.deleteBefore()
		case keyDelete:
			e.deleteAt()
		case keyCtrlD:
			if len(e.buf) == 0 {
				emptyEOF = true
			} else {
				e.deleteAt()
			}
		case keyLeft, keyCtrlB:
			if e.pos > 0 {
				e.pos--
			}
		case keyRight:
			if e.pos < len(e.buf) {
				e.pos++
			}
		case keyUp:
			e.historyPrev()
		case keyDown:
			e.historyNext()
		case keyHome, keyCtrlA:
			e.pos = 0
		case keyEnd, keyCtrlE:
			e.pos = len(e.buf)
		case keyCtrlK:
			e.buf = e.buf[:e.pos]
		case keyCtrlU:
			e.buf = append(e.buf[:0], e.buf[e.pos:]...)
			e.pos = 0
		case keyCtrlW:
			e.deleteWordBefore()
		case keyAction:
			action = true
		case keyCtrlUp, keyCtrlDown:
			didKeyAct = true
			actionKey = event.key
		case keyPasteStart, keyUnknown:
			skipRender = true
		}
		switch {
		case submit:
			e.acceptLineLocked(submitLine)
			e.mu.Unlock()
			return submitLine, nil
		case interrupt:
			e.endFrameLocked("^C")
			e.mu.Unlock()
			return "", ErrInterrupt
		case emptyEOF:
			e.endFrameLocked("")
			e.mu.Unlock()
			return "", io.EOF
		case skipRender:
			e.mu.Unlock()
			continue
		case action:
			e.mu.Unlock()
			if fn := e.submitActionFor(event.ctrl); fn != nil {
				// HOW: The action runs unlocked because its callback locks the
				// editor itself; the frame then closes exactly like the submit
				// case, under the lock acceptLineLocked requires.
				submitLine = fn()
				e.mu.Lock()
				e.wakeArmed = false
				e.acceptLineLocked(submitLine)
				e.mu.Unlock()
				return submitLine, ErrSubmitAction
			}
			e.runAction(event.ctrl)
			e.render()
			continue
		case didKeyAct:
			e.mu.Unlock()
			e.runKeyAction(actionKey)
			e.render()
			continue
		}
		e.renderLocked()
		e.mu.Unlock()
	}
}

// Wake asks a blocked ReadLine to return ErrWake; safe to call from any goroutine.
//
// WHAT:  Arms a wake that fires with an empty buffer, or with a draft idle for wakeIdleDelay.
// HOW:   Sets the armed flag, then nudges the wake channel without blocking. A submitted
// line disarms it; a draft is saved and restored by the next ReadLine.
func (e *LineEditor) Wake() {
	e.mu.Lock()
	e.wakeArmed = true
	e.mu.Unlock()
	select {
	case e.wakeSignal() <- struct{}{}:
	default:
	}
}

// wakeSignal returns the wake channel, creating it on first use.
func (e *LineEditor) wakeSignal() chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.wakeCh == nil {
		e.wakeCh = make(chan struct{}, 1)
	}
	return e.wakeCh
}

// takeWake reports whether ReadLine must return ErrWake now and disarms it.
//
// WHAT:  An armed wake fires with an empty buffer, or with a draft idle for idleDelay.
// HOW:   Called only from the ReadLine goroutine; the idle check uses lastKey.
func (e *LineEditor) takeWake() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.wakeArmed {
		return false
	}
	if len(e.buf) > 0 && time.Since(e.lastKey) < e.idleDelay {
		return false
	}
	e.wakeArmed = false
	return true
}

// wakeDeadline returns when an armed wake with a draft becomes due, or the zero time.
//
// WHAT:  Gives waitInput the idle deadline so ReadLine wakes without a key or a Wake call.
func (e *LineEditor) wakeDeadline() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.wakeArmed || len(e.buf) == 0 {
		return time.Time{}
	}
	return e.lastKey.Add(e.idleDelay)
}

// markKey records the time of a key event for the idle wake rule.
func (e *LineEditor) markKey() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.lastKey = time.Now()
}

// saveDraft keeps the buffer and cursor for the next ReadLine when a wake fires with a draft.
//
// WHAT:  Copies a non-empty buffer and its cursor; an empty buffer saves nothing.
func (e *LineEditor) saveDraft() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.buf) == 0 {
		return
	}
	e.draft = append([]rune(nil), e.buf...)
	e.draftPos = e.pos
	e.hasDraft = true
}

// clearWake drops a remembered wake when a line is submitted.
func (e *LineEditor) clearWake() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.wakeArmed = false
}

// SetControlAction registers fn to run when raw control byte ctrl is read.
//
// WHAT:  Binds a REPL action to a Ctrl+key chord; a nil fn removes the binding.
// WHY:   Custom shortcuts must run inside the editor loop without consuming a rune.
func (e *LineEditor) SetControlAction(ctrl byte, fn func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if fn == nil {
		delete(e.actions, ctrl)
		return
	}
	if e.actions == nil {
		e.actions = make(map[byte]func())
	}
	e.actions[ctrl] = fn
}

// runAction invokes the action bound to a control byte, if any.
func (e *LineEditor) runAction(ctrl byte) {
	e.mu.Lock()
	fn := e.actions[ctrl]
	e.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// SetSubmitAction registers fn to run when raw control byte ctrl is read and
// submit the line fn returns.
//
// WHAT:  Binds a submit action to a Ctrl+key chord; a nil fn removes the binding.
// WHY:   The action returns the submitted line, so ReadLine can return
// ErrSubmitAction with that line instead of running the plain control action.
// HOW:   Also registers a placeholder control action for the byte, because
// readKey only routes a control byte to the action case when one is bound;
// the loop checks submit actions before plain control actions.
func (e *LineEditor) SetSubmitAction(ctrl byte, fn func() string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if fn == nil {
		delete(e.submitActions, ctrl)
		return
	}
	if e.submitActions == nil {
		e.submitActions = make(map[byte]func() string)
	}
	e.submitActions[ctrl] = fn
	if e.actions == nil {
		e.actions = make(map[byte]func())
	}
	if e.actions[ctrl] == nil {
		e.actions[ctrl] = func() {}
	}
}

// submitActionFor returns the submit action bound to a control byte, if any.
func (e *LineEditor) submitActionFor(ctrl byte) func() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.submitActions[ctrl]
}

// SetKeyAction registers fn to run when the decoded non-rune key is read.
//
// WHAT:  Binds a REPL action to an escape-sequence key such as Ctrl+Up or Ctrl+Down.
// WHY:   Those keys do not map to a control byte, so SetControlAction cannot bind them.
func (e *LineEditor) SetKeyAction(key int, fn func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.keyActions == nil {
		e.keyActions = make(map[int]func())
	}
	e.keyActions[key] = fn
}

// runKeyAction invokes the action bound to a decoded key, if any.
func (e *LineEditor) runKeyAction(key int) {
	e.mu.Lock()
	fn := e.keyActions[key]
	e.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// SetStatusLine registers fn as the persistent lane below the frame.
//
// WHAT:  Binds the status-bar renderer drawn under every live frame.
// WHY:   A nil fn (non-terminal output) keeps the plain frame with no lane.
// HOW:   Called back on each render under the editor lock, like prompt.
func (e *LineEditor) SetStatusLine(fn func() string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.statusLine = fn
}

// SetNotify sets the notify line shown above the prompt on the next render.
//
// WHAT:  Stores a notify line and repaints the live frame when the editor is active.
func (e *LineEditor) SetNotify(msg string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.notify = msg
	e.notifyActive = true
	if e.raw {
		e.renderLocked()
	}
}

// ClearNotify removes the notify line from the screen when one is visible.
func (e *LineEditor) ClearNotify() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.notifyActive {
		return
	}
	e.notifyActive = false
	e.notify = ""
	if e.raw {
		e.renderLocked()
	}
}

// SetHeader sets a fixed header row drawn above the buffer on every render.
//
// WHAT:  Stores the header text; an empty string removes the row.
// HOW:   The header sits below the notify row and is counted in the frame's
// row bookkeeping like the notify row; it stays in scrollback on submit.
func (e *LineEditor) SetHeader(header string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.header = header
	if e.raw {
		e.renderLocked()
	}
}

// SetSubmitStyle sets the style applied to the buffer when a non-empty line is submitted.
//
// WHAT:  fn wraps the buffer text for the final repaint; nil keeps submitted rows unstyled.
// WHY:   Submitted user text stays colored in scrollback while live typing is not.
// HOW:   The frame is repainted once with the styled text before the line is committed.
// Styles are CSI sequences, which the cursor math skips, so row bookkeeping is unchanged.
// When a submit width is also set and the buffer wraps at it, fn is applied per source line
// by wrapUserRows; the visible styling is the same.
func (e *LineEditor) SetSubmitStyle(fn func(string) string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.submitStyle = fn
}

// SetSubmitWidth registers the wrap width for the submitted repaint.
//
// WHAT:  fn returns the column width at which a submitted buffer is re-wrapped;
// a nil fn disables wrapping and keeps the full-terminal submitted repaint.
// WHY:   The editor knows the terminal width but not the configured prose width;
// the console supplies Console.proseWidth so submitted rows match other prose.
// HOW:   Read only on submit of a non-empty line; live typing render and its
// cursor math are untouched. A buffer that already fits is repainted exactly
// as without this hook.
func (e *LineEditor) SetSubmitWidth(fn func() int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.submitWidth = fn
}

// topRows returns the number of frame rows drawn above the buffer row.
func (e *LineEditor) topRows() int {
	n := 0
	if e.notifyActive {
		n++
	}
	if e.header != "" {
		n++
	}
	return n
}

// AddHistory appends a submitted line, suppressing consecutive duplicates.
func (e *LineEditor) AddHistory(line string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if line == "" || (len(e.history) > 0 && e.history[len(e.history)-1] == line) {
		return
	}
	e.history = append(e.history, line)
	e.histPos = len(e.history)
}

// NotifyActive reports whether a notify line is currently on screen.
func (e *LineEditor) NotifyActive() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.notifyActive
}

// The buffer mutation helpers below require the caller to hold e.mu;
// ReadLine is their only caller and holds it across decide+mutate+render.

// insertRunes inserts runes at the cursor.
func (e *LineEditor) insertRunes(runes []rune) {
	if len(runes) == 0 {
		return
	}
	next := make([]rune, 0, len(e.buf)+len(runes))
	next = append(next, e.buf[:e.pos]...)
	next = append(next, runes...)
	next = append(next, e.buf[e.pos:]...)
	e.buf = next
	e.pos += len(runes)
}

// deleteBefore removes the rune before the cursor.
func (e *LineEditor) deleteBefore() {
	if e.pos <= 0 || e.pos > len(e.buf) {
		return
	}
	e.buf = append(e.buf[:e.pos-1], e.buf[e.pos:]...)
	e.pos--
}

// deleteAt removes the rune at the cursor.
func (e *LineEditor) deleteAt() {
	if e.pos < 0 || e.pos >= len(e.buf) {
		return
	}
	e.buf = append(e.buf[:e.pos], e.buf[e.pos+1:]...)
}

// deleteWordBefore removes the word preceding the cursor.
func (e *LineEditor) deleteWordBefore() {
	if e.pos <= 0 {
		return
	}
	start := e.pos
	for start > 0 && isSpaceRune(e.buf[start-1]) {
		start--
	}
	for start > 0 && !isSpaceRune(e.buf[start-1]) {
		start--
	}
	e.buf = append(e.buf[:start], e.buf[e.pos:]...)
	e.pos = start
}

// historyPrev replaces the buffer with the previous history entry.
func (e *LineEditor) historyPrev() {
	if len(e.history) == 0 {
		return
	}
	if !e.histActive {
		e.histDraft = string(e.buf)
		e.histPos = len(e.history)
		e.histActive = true
	}
	if e.histPos > 0 {
		e.histPos--
	}
	e.buf = []rune(e.history[e.histPos])
	e.pos = len(e.buf)
}

// historyNext walks forward through history, restoring the draft past the newest entry.
func (e *LineEditor) historyNext() {
	if !e.histActive || len(e.history) == 0 {
		return
	}
	if e.histPos < len(e.history)-1 {
		e.histPos++
		e.buf = []rune(e.history[e.histPos])
		e.pos = len(e.buf)
		return
	}
	e.buf = []rune(e.histDraft)
	e.pos = len(e.buf)
	e.histActive = false
	e.histDraft = ""
	e.histPos = len(e.history)
}

// updateSize refreshes the terminal dimensions used for cursor math.
//
// WHAT:  Stores the terminal size, or clears it and returns an explicit error
// when the size is unavailable; there is no default or stale-size fallback.
func (e *LineEditor) updateSize() error {
	width, height, err := term.GetSize(int(e.in.Fd()))
	if err != nil {
		e.mu.Lock()
		e.cols = 0
		e.rows = 0
		e.mu.Unlock()
		return fmt.Errorf("line editor: cannot get terminal size: %w", err)
	}
	if width <= 0 {
		e.mu.Lock()
		e.cols = 0
		e.rows = 0
		e.mu.Unlock()
		return errors.New("line editor: cannot get terminal size: width unavailable")
	}
	e.mu.Lock()
	e.cols = width
	e.rows = height
	e.mu.Unlock()
	return nil
}

// render draws the frame under the editor lock.
func (e *LineEditor) render() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.renderLocked()
}

// renderLocked repaints the notify line, header, prompt, and buffer at the frame origin.
func (e *LineEditor) renderLocked() {
	e.renderBody(string(e.buf))
}

// renderBody repaints the frame with body drawn in place of the raw buffer.
//
// WHAT:  Same frame as renderLocked; body is the buffer text, possibly styled.
// HOW:   Cursor positions are computed from e.buf, so body may differ from it only
// by zero-width CSI sequences.
func (e *LineEditor) renderBody(body string) {
	prompt := ""
	if e.prompt != nil {
		prompt = e.prompt()
	}
	e.startCols = visibleWidth([]rune(prompt))

	var b strings.Builder
	b.WriteString("\x1b[?25l")
	if e.lastCursorRow > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", e.lastCursorRow)
	}
	b.WriteString("\r")
	if e.notifyActive {
		b.WriteString(e.notify)
		b.WriteString("\x1b[K")
		b.WriteString("\n")
	}
	if e.header != "" {
		b.WriteString(e.header)
		b.WriteString("\x1b[K")
		b.WriteString("\n")
	}
	b.WriteString(prompt)
	b.WriteString(body)
	endRow, endCol, endPending := advanceRunes(e.buf, e.startCols, e.cols)
	if !endPending {
		b.WriteString("\x1b[J")
	}
	targetRow, targetCol, _ := advanceRunes(e.buf[:e.pos], e.startCols, e.cols)
	lane := ""
	if e.statusLine != nil {
		lane = e.statusLine()
	}
	if lane != "" {
		// Draw the status lane rows below the buffer, then return the cursor
		// to the editing target inside the frame. "\r\n" cancels any deferred
		// wrap before moving down, so each lane row is exact.
		rows := strings.Split(lane, "\n")
		e.laneRows = len(rows)
		for _, row := range rows {
			b.WriteString("\r\n")
			b.WriteString(row)
			b.WriteString("\x1b[K")
		}
		last := rows[len(rows)-1]
		moveCursor(&b, endRow+len(rows), visibleWidth([]rune(last)), targetRow, targetCol)
	} else {
		moveCursor(&b, endRow, endCol, targetRow, targetCol)
	}
	b.WriteString("\x1b[?25h")
	fmt.Fprint(e.out, b.String())

	e.lastCursorRow = targetRow + e.topRows()
}

// writeBracketedPaste emits the DECSET/DECRST sequence that arms or disarms
// terminal bracketed-paste reporting.
//
// WHAT:  Writes bracketedPasteOn when on, otherwise bracketedPasteOff.
// WHY:   Shares e.out with renderLocked, so the write holds e.mu to avoid
// interleaving with an in-flight frame.
func (e *LineEditor) writeBracketedPaste(on bool) {
	seq := bracketedPasteOff
	if on {
		seq = bracketedPasteOn
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	fmt.Fprint(e.out, seq)
}

// endFrame moves the cursor to the end of the rendered buffer and starts a new line.
//
// WHAT:  Commits the frame without leaving the status lane in scrollback.
// HOW:   With a status lane active, steps onto its row, clears it, and
// returns to the buffer-end column before the suffix and newline.
func (e *LineEditor) endFrame(suffix string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.endFrameLocked(suffix)
}

// endFrameLocked is endFrame for a caller already holding e.mu.
func (e *LineEditor) endFrameLocked(suffix string) {
	var b strings.Builder
	targetRow, targetCol, _ := advanceRunes(e.buf[:e.pos], e.startCols, e.cols)
	endRow, endCol, _ := advanceRunes(e.buf, e.startCols, e.cols)
	moveCursor(&b, targetRow, targetCol, endRow, endCol)
	if e.statusLine != nil {
		n := max(e.laneRows, 1)
		for i := 0; i < n; i++ {
			b.WriteString("\r\n\x1b[2K")
		}
		if n == 1 {
			b.WriteString("\x1b[A")
		} else {
			fmt.Fprintf(&b, "\x1b[%dA", n)
		}
		if endCol > 0 {
			fmt.Fprintf(&b, "\x1b[%dC", endCol)
		}
	}
	b.WriteString("\x1b[?25h")
	b.WriteString(suffix)
	b.WriteString("\n")
	fmt.Fprint(e.out, b.String())
	e.lastCursorRow = 0
}

// acceptLine finalizes the frame for a submitted line.
//
// WHAT:  Commits a non-empty line with a trailing newline, or erases an empty frame.
// WHY:   Empty Enter must not leave a blank prompt line in scrollback; runTTY then
// re-prompts on a clean line. Non-empty Enter keeps the normal submitted-line layout.
// HOW:   When a submit width is set and the buffer does not fit it, the wrapped
// repaint commits the frame itself; otherwise repaints once with the submit
// style, then delegates to endFrameLocked plus eraseNotifyLineLocked; clearFrameLocked for empty.
func (e *LineEditor) acceptLine(line string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.acceptLineLocked(line)
}

// acceptLineLocked is acceptLine for a caller already holding e.mu.
func (e *LineEditor) acceptLineLocked(line string) {
	if line == "" {
		e.clearFrameLocked()
		return
	}
	if e.repaintSubmittedWrappedLocked() {
		return
	}
	e.repaintSubmittedLocked()
	e.endFrameLocked("")
	e.eraseNotifyLineLocked()
}

// repaintSubmittedLocked repaints the live frame with the buffer in the submit style.
// The caller must hold e.mu.
//
// WHAT:  Rewrites the submitted rows so they stay colored in scrollback.
// HOW:   No-op without a submit style; otherwise the frame is drawn exactly as a
// live render, with the buffer text replaced by its styled form. Used when no
// submit width is set or the buffer already fits the submit width.
func (e *LineEditor) repaintSubmittedLocked() {
	if e.submitStyle == nil {
		return
	}
	e.renderBody(e.submitStyle(string(e.buf)))
}

// repaintSubmittedWrappedLocked repaints a submitted buffer wrapped at the submit width.
// The caller must hold e.mu.
//
// WHAT:  Rewrites the frame with the buffer laid out by wrapUserRows at the
// submit width, clears to the end of the screen, commits one newline, and
// deletes the notify row when one is shown; reports whether it handled submit.
// WHY:   Submitted rows must end at the prose width instead of spanning the
// full terminal, while the user rule and turn output that follow keep their
// position on the row after the message.
// HOW:   Returns false without a submit width, or when every source line fits
// the width and the terminal, so the caller keeps the byte-identical old
// repaint. Otherwise the frame is rebuilt from its origin: notify and header
// rows as in a live render, then prompt plus wrapped rows (CSI K clears
// each shortened row tail), then CSI J erases the old full-width rows and
// any status lane below. The notify delete uses
// the wrapped row count, not the live full-width row count.
func (e *LineEditor) repaintSubmittedWrappedLocked() bool {
	if e.submitWidth == nil {
		return false
	}
	width := e.submitWidth()
	if width <= 0 {
		return false
	}
	prompt := ""
	if e.prompt != nil {
		prompt = e.prompt()
	}
	promptWidth := visibleWidth([]rune(prompt))
	if prompt == "" {
		promptWidth = e.startCols
	}
	if submitFitsWidth(string(e.buf), width, promptWidth, e.cols) {
		return false
	}
	wrapped := wrapUserRows(string(e.buf), width, promptWidth, e.submitStyle)
	wrappedRows := strings.Count(wrapped, "\n") + 1

	var b strings.Builder
	b.WriteString("\x1b[?25l")
	if e.lastCursorRow > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", e.lastCursorRow)
	}
	b.WriteString("\r")
	if e.notifyActive {
		b.WriteString(e.notify)
		b.WriteString("\x1b[K")
		b.WriteString("\n")
	}
	if e.header != "" {
		b.WriteString(e.header)
		b.WriteString("\x1b[K")
		b.WriteString("\n")
	}
	b.WriteString(prompt)
	rows := strings.Split(wrapped, "\n")
	for i, row := range rows {
		b.WriteString(row)
		if i < len(rows)-1 {
			b.WriteString("\x1b[K\n")
		}
	}
	b.WriteString("\x1b[J")
	b.WriteString("\x1b[?25h")
	b.WriteString("\n")
	if e.notifyActive {
		totalRows := e.topRows() + wrappedRows
		fmt.Fprintf(&b, "\x1b[%dA", totalRows)
		b.WriteString("\x1b[1M")
		if totalRows > 1 {
			fmt.Fprintf(&b, "\x1b[%dB", totalRows-1)
		}
		e.notifyActive = false
		e.notify = ""
	}
	fmt.Fprint(e.out, b.String())
	e.lastCursorRow = 0
	return true
}

// submitFitsWidth reports whether text already fits width on every source line.
//
// WHAT:  The first source line starts at firstCol columns, later lines at column 0;
// a line fits when its visible width plus its start fits both width and cols.
// WHY:   A fitting buffer needs no re-wrap, so the old repaint stays byte-identical.
func submitFitsWidth(text string, width, firstCol, cols int) bool {
	for i, line := range strings.Split(text, "\n") {
		start := 0
		if i == 0 {
			start = firstCol
		}
		w := visibleWidth([]rune(line))
		if start+w > width || (cols > 0 && start+w > cols) {
			return false
		}
	}
	return true
}

// wrapUserRows lays out submitted user text at a wrap width.
//
// WHAT:  Each source line (split at '\n') is laid out separately with proseRow:
// breaks only at spaces (proseRow splits a word wider than the row), and
// continuation rows are indented by firstCol spaces, under the text after the
// prompt. The first source line starts at column firstCol, later lines at 0.
// Style, when set, is applied per source line and is zero width to proseRow.
// HOW:   Rows are joined with '\n' and no trailing newline is added; a width
// of zero or less returns the styled text unchanged.
// RETURNS: wrapped rows for text, without the prompt.
func wrapUserRows(text string, width, firstCol int, style func(string) string) string {
	if style != nil && width <= 0 {
		return style(text)
	}
	if width <= 0 {
		return text
	}
	if firstCol < 0 {
		firstCol = 0
	}
	hang := strings.Repeat(" ", firstCol)
	var b strings.Builder
	for i, line := range strings.Split(text, "\n") {
		if i > 0 {
			b.WriteString("\n")
		}
		styled := line
		if style != nil {
			styled = style(line)
		}
		start := 0
		if i == 0 {
			start = firstCol
		}
		r := proseRow{widthOf: func() int { return width }, w: width, hang: hang, col: start, start: start}
		r.layout(styled)
		b.WriteString(r.out.String())
	}
	return b.String()
}

// clearFrame erases the whole live frame without emitting a newline.
//
// WHAT:  Moves to the frame origin, clears from there to the end of the screen,
// clears any notify line, and leaves the cursor at the frame origin.
// WHY:   An empty Enter must remove the prompt cleanly before runTTY re-prompts.
// HOW:   Reuses the same relative-origin tracking as renderLocked and CSI J.
// LIMITS: Clears to the end of the display, so it assumes the editor frame is the
// lowest content on screen, which holds while ReadLine owns the terminal.
func (e *LineEditor) clearFrame() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.clearFrameLocked()
}

// clearFrameLocked is clearFrame for a caller already holding e.mu.
func (e *LineEditor) clearFrameLocked() {
	var b strings.Builder
	if e.lastCursorRow > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", e.lastCursorRow)
	}
	b.WriteString("\r\x1b[J\x1b[?25h")
	fmt.Fprint(e.out, b.String())
	e.notifyActive = false
	e.notify = ""
	e.lastCursorRow = 0
}

// RefreshLane repaints the live frame in place so the status lane shows new state.
//
// WHAT:  Rerenders the frame at its current origin while raw input is active.
// WHY:   Job lanes change while the editor waits for input; Repaint would reset the
// origin to the cursor row, which is wrong when the cursor sits inside the frame.
// HOW:   No-op outside raw mode, so output is untouched when no read is active.
func (e *LineEditor) RefreshLane() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.raw {
		return
	}
	e.renderLocked()
}

// ClearForExternalOutput erases the live frame and re-anchors its origin.
//
// WHAT:  Moves to the frame origin, clears to the end of the screen, and resets
// the relative cursor tracking.
// WHY:   Console output such as an updated status bar is written above the live
// frame; the editor must redraw from a known origin afterwards.
// HOW:   Uses lastCursorRow to find the origin, then clears with CSI J.
func (e *LineEditor) ClearForExternalOutput() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.raw {
		return
	}
	var b strings.Builder
	if e.lastCursorRow > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", e.lastCursorRow)
	}
	b.WriteString("\r\x1b[J\x1b[?25h")
	fmt.Fprint(e.out, b.String())
	e.lastCursorRow = 0
}

// Repaint re-renders the live frame at the current cursor position.
//
// WHAT:  Resets the frame origin to the current row and repaints prompt and buffer.
// WHY:   After external output, the frame no longer starts at its previous row.
func (e *LineEditor) Repaint() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.raw {
		return
	}
	e.lastCursorRow = 0
	e.renderLocked()
}

// PrintAbove runs write, which prints whole lines to the terminal, above the live frame.
//
// WHAT:  Clears the frame, writes, and redraws it with the typed buffer and cursor kept.
// WHY:   Output written into a live frame is erased by the next keystroke's render.
// HOW:   Holds e.mu throughout so no keystroke render interleaves; write must not call editor methods.
//
//	Without a live frame write runs as is.
func (e *LineEditor) PrintAbove(write func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.raw {
		write()
		return
	}
	var b strings.Builder
	if e.lastCursorRow > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", e.lastCursorRow)
	}
	b.WriteString("\r\x1b[J")
	fmt.Fprint(e.out, b.String())
	write()
	e.lastCursorRow = 0
	e.renderLocked()
}

// eraseNotifyLineLocked removes the notify row after the frame has been ended.
// The caller must hold e.mu.
//
// WHAT:  Moves to the top of the just-finished frame, deletes the notify line, and
// returns the cursor to the row below the shifted buffer.
// WHY:   Submitted lines must not leave the notify row behind in scrollback.
func (e *LineEditor) eraseNotifyLineLocked() {
	if !e.notifyActive {
		return
	}
	endRow, _, _ := advanceRunes(e.buf, e.startCols, e.cols)
	totalRows := e.topRows() + endRow + 1
	var b strings.Builder
	if totalRows > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", totalRows)
	}
	b.WriteString("\x1b[1M")
	// The delete shifts rows up, so the cursor must return to the row that
	// endFrame left below the buffer; it otherwise sits on the header row.
	if totalRows > 1 {
		fmt.Fprintf(&b, "\x1b[%dB", totalRows-1)
	}
	fmt.Fprint(e.out, b.String())
	e.notifyActive = false
	e.notify = ""
}

// visibleWidth returns the on-screen column count of runes, skipping ANSI escapes
// and expanding tabs to the next multiple of four.
//
// WHAT:  Sums zero/double/single-width columns via runeWidth.
func visibleWidth(runes []rune) int {
	width := 0
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == '\x1b' && i+1 < len(runes) && runes[i+1] == '[' {
			i += 2
			for i < len(runes) {
				if runes[i] >= 0x40 && runes[i] <= 0x7e {
					break
				}
				i++
			}
			continue
		}
		switch r {
		case '\n':
			continue
		case '\t':
			width = (width/4 + 1) * 4
		default:
			width += runeWidth(r)
		}
	}
	return width
}

// advanceRunes returns the display row, column, and deferred-wrap state after runes.
//
// WHAT:  Models terminal output with deferred wrap at the last column.
// HOW:   ANSI escapes and zero-width runes do not advance; each wide rune consumes
// two columns and wraps to the next line when it does not fit.
// RETURNS: display position; pending reports that the cursor waits at the last column.
func advanceRunes(runes []rune, startCols, cols int) (row, col int, pending bool) {
	if cols <= 0 {
		cols = 80
	}
	row, col, pending = 0, startCols, false
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == '\x1b' && i+1 < len(runes) && runes[i+1] == '[' {
			i += 2
			for i < len(runes) {
				if runes[i] >= 0x40 && runes[i] <= 0x7e {
					break
				}
				i++
			}
			continue
		}
		if r != '\n' && r != '\t' {
			w := runeWidth(r)
			if w == 0 {
				continue
			}
			if pending {
				row++
				col = 0
				pending = false
			}
			if col+w > cols && col > 0 {
				row++
				col = 0
			}
			col += w
			if col == cols {
				pending = true
			} else if col > cols {
				row++
				col = w
			}
			continue
		}
		if pending {
			row++
			col = 0
			pending = false
		}
		if r == '\n' {
			row++
			col = 0
			continue
		}
		col = (col/4 + 1) * 4
		if col >= cols {
			row++
			col = 0
		}
	}
	if pending {
		return row, cols - 1, true
	}
	return row, col, false
}

// moveCursor writes relative ANSI moves from one screen position to another.
func moveCursor(b *strings.Builder, fromRow, fromCol, toRow, toCol int) {
	if toRow > fromRow {
		fmt.Fprintf(b, "\x1b[%dB", toRow-fromRow)
	} else if toRow < fromRow {
		fmt.Fprintf(b, "\x1b[%dA", fromRow-toRow)
	}
	if toCol > fromCol {
		fmt.Fprintf(b, "\x1b[%dC", toCol-fromCol)
	} else if toCol < fromCol {
		fmt.Fprintf(b, "\x1b[%dD", fromCol-toCol)
	}
}

// isSpaceRune reports whether r is whitespace for word deletion.
func isSpaceRune(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n'
}
