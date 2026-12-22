package sandbox

import (
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
)

// errReleased is what a [heldReader] answers once its holder has returned.
var errReleased = errors.New("sandbox: the command's input was released: its exec already returned")

// heldReader hands a command its input only until released, and never closes
// it: an exec's copy of its stdin may go on reading after the exec returned,
// and whatever a Read in flight at the release brings back is dropped. A
// release never waits on that Read: a source that blocks would otherwise hold
// its exec's return, its timeout and its cancel for as long as it blocks.
// failed keeps the source's own error, so a command whose input failed is
// never blamed on the box, and n and eof count what the command was handed.
type heldReader struct {
	r        io.Reader
	mu       sync.Mutex
	released bool
	n        int64
	eof      bool
	failed   atomic.Pointer[error]
}

func (h *heldReader) Read(p []byte) (int, error) {
	h.mu.Lock()
	released := h.released
	h.mu.Unlock()
	if released {
		return 0, errReleased
	}
	n, err := h.r.Read(p)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.released {
		return 0, errReleased
	}
	h.n += int64(n)
	h.eof = h.eof || errors.Is(err, io.EOF)
	if err != nil && !errors.Is(err, io.EOF) {
		h.failed.CompareAndSwap(nil, &err)
	}
	return n, err
}

// release ends what the source may hand on; from then on n and eof are final.
func (h *heldReader) release() {
	h.mu.Lock()
	h.released = true
	h.mu.Unlock()
}

// read is how much the source handed on, and whether it ended.
func (h *heldReader) read() (int64, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.n, h.eof
}

// unread is the source's own error, or nil where it failed in no Read.
func (h *heldReader) unread() error {
	if failed := h.failed.Load(); failed != nil {
		return *failed
	}
	return nil
}

// errStdinUnread is a command handed only part of its input, its source
// failing part way: the engine's failure, whatever the command made of it.
var errStdinUnread = errors.New("sandbox: the command's input could not be read")

// stdinUnread is the error of an exec whose input held failed, or nil.
func stdinUnread(held *heldReader) error {
	if held == nil {
		return nil
	}
	if err := held.unread(); err != nil {
		return fmt.Errorf("%w, so it was handed only part of it: %w", errStdinUnread, err)
	}
	return nil
}
