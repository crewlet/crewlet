package host

import (
	"fmt"
	"strings"
	"sync"
)

// ends keeps the start and the end of what is written to it, where a program that
// fails says why: some say it first and then where they were, some last.
type ends struct {
	mu          sync.Mutex
	first, last []byte
	left        int // how many bytes between the two were let go
}

// endBytes is how much of each end is kept.
const endBytes = 2 << 10

func (e *ends) Write(p []byte) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := min(len(p), endBytes-len(e.first))
	e.first = append(e.first, p[:n]...)
	e.last = append(e.last, p[max(n, len(p)-endBytes):]...)
	e.left += max(n, len(p)-endBytes) - n
	if over := len(e.last) - endBytes; over > 0 {
		e.last = append(e.last[:0], e.last[over:]...)
		e.left += over
	}
	return len(p), nil
}

// words is what a worker says of itself, as text: a fault in one could have it say
// anything, and as much as a frame holds.
func words(said []byte) string {
	return strings.ToValidUTF8(string(said[:min(len(said), endBytes)]), "\uFFFD")
}

// String is what was kept, as text.
func (e *ends) String() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	between := ""
	if e.left > 0 {
		between = fmt.Sprintf("\n[%d bytes left out]\n", e.left)
	}
	return strings.TrimSpace(strings.ToValidUTF8(string(e.first)+between+string(e.last), "\uFFFD"))
}
