// turn_input.go — platform-neutral turn cancellation input contract.
// Purpose: Defines the watcher used to detect ESC during an active console turn.
// Layer: console transport input boundary. Dependencies: time.
package console

import (
	"sync"
	"sync/atomic"
	"time"
)

// escWindow is how long a lone ESC byte must stay unfollowed to count as the ESC key.
const escWindow = 50 * time.Millisecond

// turnKey is what escDetector reports for the bytes it consumed.
type turnKey int

const (
	turnKeyNone     turnKey = iota
	turnKeyAbort            // lone ESC
	turnKeyCtrlUp           // ESC [ 1 ; 5 A
	turnKeyCtrlDown         // ESC [ 1 ; 5 B
)

type escState int

const (
	escIdle    escState = iota
	escPending          // ESC seen, waiting for a follow-up byte
	escCSI              // inside ESC [ ... until a final byte 0x40-0x7e
	escOne              // ESC O or ESC <key>: one more byte completes it
	escPaste            // bracketed-paste payload until ESC [ 201 ~
)

// escDetector decides whether terminal input contains a lone ESC key press.
//
// WHAT: Feed() and Tick() report turnKeyAbort once a lone ESC is confirmed, and turnKeyCtrlUp or
// turnKeyCtrlDown when a complete Ctrl+Up or Ctrl+Down sequence arrives; if one read holds
// several events, Feed returns all of them in order.
// HOW: Terminals start many key, mouse, focus and paste sequences with ESC, so an
// ESC counts only when no byte follows within escWindow. Any following byte makes
// the whole sequence (including a full bracketed-paste payload) ignored.
type escDetector struct {
	state  escState
	escAt  time.Time
	params []byte // CSI parameter bytes, to recognize ESC [ 200 ~
	tail   []byte // last bytes of a paste payload, to recognize ESC [ 201 ~
}

// Tick reports turnKeyAbort when a pending ESC has stayed alone for escWindow at now.
func (d *escDetector) Tick(now time.Time) turnKey {
	if d.state == escPending && now.Sub(d.escAt) >= escWindow {
		d.state = escIdle
		return turnKeyAbort
	}
	return turnKeyNone
}

// Feed consumes bytes read at now and returns every confirmed key event, in order.
// A pending ESC older than escWindow at entry aborts, and the rest of the chunk
// is still processed in the same call.
func (d *escDetector) Feed(data []byte, now time.Time) []turnKey {
	var events []turnKey
	if d.Tick(now) == turnKeyAbort {
		events = append(events, turnKeyAbort)
	}
	for _, b := range data {
		switch d.state {
		case escIdle:
			if b == 0x1b {
				d.state = escPending
				d.escAt = now
			}
		case escPending:
			if b == '[' {
				d.state = escCSI
				d.params = d.params[:0]
			} else if b == 0x1b {
				d.escAt = now // ESC ESC: still undecided, keep waiting
			} else {
				d.state = escIdle // Alt+key
				if b == 'O' {
					d.state = escOne // SS3: one more byte
				}
			}
		case escOne:
			d.state = escIdle
		case escCSI:
			if b >= 0x40 && b <= 0x7e {
				if b == '~' && string(d.params) == "200" {
					d.state = escPaste
					d.tail = d.tail[:0]
				} else {
					d.state = escIdle
					if string(d.params) == "1;5" && b == 'A' {
						events = append(events, turnKeyCtrlUp)
					} else if string(d.params) == "1;5" && b == 'B' {
						events = append(events, turnKeyCtrlDown)
					}
				}
			} else {
				d.params = append(d.params, b)
			}
		case escPaste:
			d.tail = append(d.tail, b)
			if len(d.tail) > 6 {
				d.tail = d.tail[len(d.tail)-6:]
			}
			if string(d.tail) == "\x1b[201~" {
				d.state = escIdle
			}
		}
	}
	return events
}

// turnAbortWatcher monitors terminal input for the ESC key during one agent turn.
//
// WHAT: Exposes an abort event, Ctrl+Up/Down key events (buffered; dropped when full), and a cleanup operation.
// HOW: Platform-specific implementations put the terminal into a temporary input mode.
// While paused (an approval/secret prompt owns the terminal) the read loop
// performs zero reads from the input, so every typed byte reaches the prompt.
type turnAbortWatcher struct {
	aborted <-chan struct{}
	keys    <-chan turnKey
	stop    func() error
	paused  atomic.Bool
	readMu  sync.Mutex // held by the read loop from the paused check through the read
}

// pause stops the watcher from reading input until resume is called; no read is in progress once it returns.
func (w *turnAbortWatcher) pause() {
	w.readMu.Lock()
	defer w.readMu.Unlock()
	w.paused.Store(true)
}

// resume lets the watcher read input again after pause.
func (w *turnAbortWatcher) resume() { w.paused.Store(false) }
