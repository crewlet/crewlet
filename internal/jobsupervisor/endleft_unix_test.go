//go:build linux || darwin

package jobsupervisor

import (
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/procgroup"
)

// THE JOB IS OVER ON THE KERNEL'S WORD, NEVER A LISTING'S. Its listings come up
// empty while its reaper has not heard ECHILD, as they do when a chain forks and
// exits faster than the process table is read: the supervisor lists on, past any
// two of them. Only a whole grace after SIGKILL in which nothing was named does
// it leave what the kernel says is there, with an error.
//
// Mutation: hand procgroup no word of the kernel's (nil for none), and the
// supervisor is done on the first two empty listings.
func TestTheSupervisorEndsOnTheKernelsWordNotAListings(t *testing.T) {
	t.Parallel()
	const grace = time.Second
	for name, tc := range map[string]struct {
		// gone is when the last child is waited on, 0 for never.
		gone, after time.Duration
	}{
		"its last child is waited on": {gone: grace + grace/2, after: grace + grace/2},
		"a child that nothing names":  {after: 2 * grace},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				began, none, listings := time.Now(), make(chan struct{}), 0
				if tc.gone > 0 {
					time.AfterFunc(tc.gone, func() { close(none) })
				}
				var stderr strings.Builder
				err := endLeft(t.Context(), func() ([]procgroup.Listed, error) {
					listings++
					return nil, nil
				}, nil, none, grace, &stderr, &leftFile{})
				if left, _ := errors.AsType[*procgroup.LeftError](err); (left == nil) != (tc.gone > 0) || (err == nil) != (left == nil) {
					t.Fatalf("after %d empty listings it answered %v", listings, err)
				}
				if took := time.Since(began); took < tc.after || took > tc.after+grace/5 {
					t.Errorf("it was done after %v and %d empty listings, want %v", took, listings, tc.after)
				}
			})
		})
	}
}

// PAST ITS GRACE IT SAYS SO, ONCE, and goes on: a job that starts the next
// process as each exits is still there, and gone with its supervisor it would be
// nobody's.
//
// Mutation: give up a grace after SIGKILL, or say it at each listing.
func TestASupervisorPastItsGraceSaysSoOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const grace, goesOn = time.Second, 5 * time.Second
		began, none, pid := time.Now(), make(chan struct{}), 1<<30
		time.AfterFunc(goesOn, func() { close(none) })
		var stderr strings.Builder
		err := endLeft(t.Context(), func() ([]procgroup.Listed, error) {
			if time.Since(began) >= goesOn {
				return nil, nil
			}
			// No process has this pid: each is gone by its signal.
			time.Sleep(time.Millisecond)
			pid++
			return []procgroup.Listed{{Running: procgroup.Running{PID: pid, Start: "boot:1"}}}, nil
		}, nil, none, grace, &stderr, &leftFile{})
		if took := time.Since(began); err != nil || took < goesOn {
			t.Fatalf("it answered %v after %v, want it to go on for %v", err, took, goesOn)
		}
		if said := stderr.String(); strings.Count(said, "\n") != 1 || !strings.Contains(said, "still there 1s after SIGKILL") {
			t.Errorf("it said %q, want once that a process is still there", said)
		}
	})
}
