//go:build linux || darwin

package jobsupervisor

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/procgroup"
)

// THE JOB IS OVER ON THE KERNEL'S WORD, NEVER A LISTING'S. Its listings come up
// empty while its reaper has not heard ECHILD, as they do when a chain forks and
// exits faster than the process table is read: the supervisor lists on, past
// any two of them and past its grace after SIGKILL, and is done only once none
// closes. That it is past the grace it says once.
//
// Mutation: hand procgroup no word of the kernel's (nil for none), and the
// supervisor is done on the first two empty listings; let it give up a grace
// after SIGKILL, and it is done with a child still held.
func TestTheSupervisorEndsOnTheKernelsWordNotAListings(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const grace = time.Second
		none, done, listings := make(chan struct{}), make(chan error, 1), 0
		var stderr strings.Builder
		go func() {
			done <- endLeft(t.Context(), func() ([]procgroup.Running, error) {
				listings++
				return nil, nil
			}, nil, none, grace, &stderr)
		}()
		time.Sleep(10 * grace)
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("the supervisor was done (%v) after %d empty listings, a child of its still held", err, listings)
		default:
		}
		if listings < 3 {
			t.Fatalf("it listed %d times in ten graces, want it listing on", listings)
		}
		if said := stderr.String(); strings.Count(said, "\n") != 1 || !strings.Contains(said, "still there 1s after SIGKILL") {
			t.Errorf("it said %q, want once that a process is still there", said)
		}
		close(none)
		if err := <-done; err != nil {
			t.Fatalf("once no child was left it answered %v, want nothing left", err)
		}
	})
}
