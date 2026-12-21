//go:build unix

package console

import (
	"slices"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// startPipeWatcher runs pollLoop on the read end of a raw nonblocking pipe
// (os.Pipe would fight the runtime poller over the fd flags), returning the
// watcher, both ends, and a cleanup that stops the loop exactly once.
func startPipeWatcher(t *testing.T, paused bool) (w *turnAbortWatcher, rfd, wfd int, aborted chan struct{}, keys chan turnKey) {
	t.Helper()
	var fds [2]int
	if err := unix.Pipe2(fds[:], unix.O_NONBLOCK); err != nil {
		t.Fatal(err)
	}
	rfd, wfd = fds[0], fds[1]
	aborted = make(chan struct{}, 1)
	keys = make(chan turnKey, 8)
	w = &turnAbortWatcher{aborted: aborted, keys: keys}
	if paused {
		w.pause()
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go w.pollLoop(rfd, aborted, keys, stop, done)
	var once sync.Once
	t.Cleanup(func() {
		once.Do(func() {
			close(stop)
			<-done
			unix.Close(rfd)
			unix.Close(wfd)
		})
	})
	return w, rfd, wfd, aborted, keys
}

func writePipe(t *testing.T, wfd int, b []byte) {
	t.Helper()
	if _, err := unix.Write(wfd, b); err != nil {
		t.Fatal(err)
	}
}

func assertNoAbort(t *testing.T, aborted chan struct{}, keys chan turnKey, what string) {
	t.Helper()
	select {
	case <-aborted:
		t.Fatalf("aborted %s", what)
	default:
	}
	select {
	case k := <-keys:
		t.Fatalf("key %v %s", k, what)
	default:
	}
}

func expectAbort(t *testing.T, aborted chan struct{}, what string) {
	t.Helper()
	select {
	case <-aborted:
	case <-time.After(2 * time.Second):
		t.Fatalf("no abort %s", what)
	}
}

// TestTurnAbortWatcherPauseGate verifies a paused watcher performs zero reads:
// bytes written while paused stay in the pipe for the prompt, no ESC abort or
// Ctrl+Up key fires, and after resume a fresh ESC aborts again.
func TestTurnAbortWatcherPauseGate(t *testing.T) {
	w, rfd, wfd, aborted, keys := startPipeWatcher(t, true)
	typed := []byte{0x1b, '[', '1', ';', '5', 'A', 0x1b} // Ctrl+Up sequence, then lone ESC
	writePipe(t, wfd, typed)
	time.Sleep(250 * time.Millisecond) // many polls, well past the 50 ms ESC window
	assertNoAbort(t, aborted, keys, "while paused")

	// Every typed byte is still there for the prompt to read.
	buf := make([]byte, len(typed))
	n, err := unix.Read(rfd, buf)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(buf[:n], typed) {
		t.Fatalf("pipe holds %q after pause, want typed bytes untouched %q", buf[:n], typed)
	}

	w.resume()
	writePipe(t, wfd, []byte{0x1b})
	expectAbort(t, aborted, "after resume on fresh ESC")
}

// TestTurnAbortWatcherPauseDiscardsPendingESC verifies an ESC the watcher read
// just before a pause does not abort during or after the pause (detector reset),
// while a later ESC still aborts.
func TestTurnAbortWatcherPauseDiscardsPendingESC(t *testing.T) {
	w, _, wfd, aborted, keys := startPipeWatcher(t, false)
	writePipe(t, wfd, []byte{0x1b})
	time.Sleep(20 * time.Millisecond) // loop fed the ESC; still inside the 50 ms window
	w.pause()
	time.Sleep(250 * time.Millisecond)
	assertNoAbort(t, aborted, keys, "while paused with pending ESC")
	w.resume()
	time.Sleep(250 * time.Millisecond)
	assertNoAbort(t, aborted, keys, "after resume with stale ESC")
	writePipe(t, wfd, []byte{0x1b})
	expectAbort(t, aborted, "on fresh ESC after resume")
}
