//go:build linux || darwin

package jobsupervisor

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/procgroup"
)

// THE JOB IS OVER ON THE KERNEL'S WORD, NEVER A LISTING'S. Its listings come up
// empty while its reaper has not heard ECHILD, as they do when a chain forks and
// exits faster than the process table is read: the supervisor lists on, past
// any two of them, and is done only once none closes.
//
// Mutation: hand procgroup no word of the kernel's (nil for none), and the
// supervisor is done on the first two empty listings.
func TestTheSupervisorEndsOnTheKernelsWordNotAListings(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		none, done, listings := make(chan struct{}), make(chan error, 1), 0
		go func() {
			done <- endLeft(t.Context(), func() ([]procgroup.Running, error) {
				listings++
				return nil, nil
			}, none, time.Minute)
		}()
		time.Sleep(time.Second)
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("the supervisor was done (%v) after %d empty listings, a child of its still held", err, listings)
		default:
		}
		if listings < 3 {
			t.Fatalf("it listed %d times in a second, want it listing on", listings)
		}
		close(none)
		if err := <-done; err != nil {
			t.Fatalf("once no child was left it answered %v, want nothing left", err)
		}
	})
}
