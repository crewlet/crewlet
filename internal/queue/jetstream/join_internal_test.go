package jetstream

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// A MEMBER IS STARTED OVER WHILE IT HEARS OF ITS OWN REMOVAL, less and less often and for three minutes, in which the others' leader compacts
// its log at least twice. Whatever else a start fails with is its end, and so is somebody's stopping it.
//
// Mutations: go on whatever a start fails with; go on for good; wait a second each time; wait on once it was stopped.
func TestAMemberIsStartedOverWhileItHearsOfItsRemoval(t *testing.T) {
	t.Parallel()
	other := errors.New("no room on its disk")
	for name, tc := range map[string]struct {
		heard  int // how many starts hear of it
		then   error
		stop   time.Duration // after which somebody stops it, where that isn't zero
		starts []time.Duration
		ends   []error
	}{
		"never":              {starts: seconds(0)},
		"twice":              {heard: 2, starts: seconds(0, 1, 3)},
		"once, then another": {heard: 1, then: other, starts: seconds(0, 1), ends: []error{other}},
		"as it is stopped":   {heard: 9, stop: 5 * time.Second, starts: seconds(0, 1, 3), ends: []error{ErrTakenOut, context.Canceled}},
		"for good": {heard: 99, starts: seconds(0, 1, 3, 7, 15, 30, 45, 60, 75, 90, 105, 120, 135, 150, 165, 180),
			ends: []error{ErrTakenOut}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if tc.stop > 0 {
					time.AfterFunc(tc.stop, cancel)
				}
				at := time.Now()
				var starts []time.Duration
				err := startsOver(ctx, "node-c", func() (bool, error) {
					starts = append(starts, time.Since(at))
					if len(starts) <= tc.heard {
						return true, ErrTakenOut
					}
					return false, tc.then
				})
				if !slices.Equal(starts, tc.starts) {
					t.Errorf("it starts after %v, want %v", starts, tc.starts)
				}
				if (err == nil) != (len(tc.ends) == 0) || slices.ContainsFunc(tc.ends, func(want error) bool { return !errors.Is(err, want) }) {
					t.Errorf("it ends with %v, want %v", err, tc.ends)
				}
			})
		})
	}
}

// seconds is each n as a duration.
func seconds(n ...int) (out []time.Duration) {
	for _, s := range n {
		out = append(out, time.Duration(s)*time.Second)
	}
	return out
}
