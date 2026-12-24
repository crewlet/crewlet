package jetstream

import (
	"context"
	"io"
	"log/slog"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/queue"
)

// A HELD INBOX'S GATE NEVER OPENS AS ITS CLIENT LETS GO OF IT: a detach (a seat
// moving) and a stop drop the pair's holds, and a loop reading its gate at that
// moment must find it detached instead, or it starts a turn on a parked seat
// (#2874). Both wait on the queue's lock, the let-go in front, and past the
// millisecond after which a mutex passes straight to the next in line: the gate is
// then read the instant the let-go gives the lock up.
//
// Mutations, each red: shut the gates once the lock is given up, or read detached
// ahead of the holds (attachment.blocked).
func TestAHeldGateStaysShutAsItsClientLetsGo(t *testing.T) {
	t.Parallel()
	const rounds = 20
	key := attachKey{"seat.inbox", "grp"}
	for _, tc := range []struct {
		name  string
		letGo func(ctx context.Context, q *Queue) error
	}{
		{"Detach", func(ctx context.Context, q *Queue) error {
			_, err := q.Detach(ctx, key.topic, key.group)
			return err
		}},
		{"Stop", func(ctx context.Context, q *Queue) error { return q.Stop(ctx) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opened, inLine := 0, 0
			for range rounds {
				q := &Queue{
					log:   slog.New(slog.NewTextHandler(io.Discard, nil)),
					holds: map[attachKey]map[string]struct{}{key: {"parked": {}}}, retired: map[*attachment]struct{}{},
					current: map[attachKey]queue.Attachment{key: 1},
				}
				// Its loop has returned: only the gate is under test.
				a := &attachment{q: q, key: key, ended: true, done: make(chan struct{})}
				close(a.done)
				q.attachments = map[attachKey][]*attachment{key: {a}}

				gone, read := make(chan error, 1), make(chan bool, 1)
				q.mu.Lock()
				go func() { gone <- tc.letGo(t.Context(), q) }()
				awaitLocking(t, "(*Queue)."+tc.name+"(", nil)
				go func() { read <- !a.blocked() }()
				awaitLocking(t, "(*Queue).held(", nil)
				// TAKEN AGAIN AHEAD OF THE ONE JUST WOKEN, until that one waits again: it
				// finds that it waited too long, and from then on the lock goes from each
				// waiter to the next. Scheduled out in between, this comes too late to
				// be ahead, and the round orders nothing.
				q.mu.Unlock()
				q.mu.Lock()
				if awaitLocking(t, "(*Queue)."+tc.name+"(", func() bool { return len(gone) > 0 }) {
					inLine++
				}
				q.mu.Unlock()
				if <-read {
					opened++
				}
				if err := <-gone; err != nil {
					t.Fatalf("letting go: %v", err)
				}
			}
			if inLine == 0 {
				t.Errorf("the let-go waited a second time in none of %d rounds, so none ordered it before the read", rounds)
			}
			if opened > 0 {
				t.Errorf("the gate of a held inbox read open in %d of %d rounds", opened, rounds)
			}
		})
	}
}

// awaitLocking waits until a goroutine running fn waits for a mutex, and has for
// longer than the millisecond that has the mutex passed to it; false says it ended
// instead. Another case's waiting counts too, which costs its caller a round and
// never a verdict.
func awaitLocking(t *testing.T, fn string, ended func() bool) bool {
	t.Helper()
	buf := make([]byte, 1<<22)
	for deadline := time.Now().Add(30 * time.Second); ; {
		time.Sleep(2 * time.Millisecond) //fixedwait:liveness
		for goroutine := range strings.SplitSeq(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
			state, _, _ := strings.Cut(goroutine, "\n")
			if strings.Contains(state, "sync.Mutex.Lock") && strings.Contains(goroutine, fn) {
				return true
			}
		}
		if ended != nil && ended() {
			return false
		}
		if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			t.Fatalf("no goroutine in %s waits for the lock", fn)
		}
	}
}
