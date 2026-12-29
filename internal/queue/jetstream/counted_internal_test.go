package jetstream

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// A START WAITS UNTIL THE METADATA GROUP COUNTS ITS MEMBER, asking again after a "no" and after no answer
// alike, and FOR ITS BOUND AT MOST: then it goes on. What ends the start ends the wait too.
//
// Mutations: take no answer for a "yes"; wait without the bound, or fail the start at it; ask once without a
// bound of its own, and a question that was lost takes the whole wait; look at what ends the start before the
// wait alone.
func TestAStartWaitsUntilTheGroupCountsItsMember(t *testing.T) {
	t.Parallel()
	const poll, bound = 100 * time.Millisecond, countedWithin
	no := func(context.Context) (bool, error) { return false, nil }
	yes := func(context.Context) (bool, error) { return true, nil }
	lost := func(ctx context.Context) (bool, error) { <-ctx.Done(); return false, ctx.Err() }
	errOut := errors.New("it was taken out")
	for name, c := range map[string]struct {
		// says is what each ask is answered, the last one from then on.
		says []func(context.Context) (bool, error)
		// out is when the member hears that it was taken out, and left when its start is given up; zero is never.
		out, left time.Duration
		counted   bool
		want      error
		took      time.Duration
	}{
		"counted at once":              {says: []func(context.Context) (bool, error){yes}, counted: true},
		"counted at the third ask":     {says: []func(context.Context) (bool, error){no, no, yes}, counted: true, took: 2 * poll},
		"the first question got lost":  {says: []func(context.Context) (bool, error){lost, yes}, counted: true, took: time.Second + poll},
		"never counted":                {says: []func(context.Context) (bool, error){no}, took: bound},
		"no leader answers":            {says: []func(context.Context) (bool, error){lost}, took: bound},
		"taken out while it waits":     {says: []func(context.Context) (bool, error){no}, out: 3 * poll, want: errOut, took: 3 * poll},
		"its start given up meanwhile": {says: []func(context.Context) (bool, error){no}, left: 3*poll + poll/2, want: context.Canceled, took: 3*poll + poll/2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, leave := context.WithCancel(t.Context())
				defer leave()
				if c.left > 0 {
					defer time.AfterFunc(c.left, leave).Stop()
				}
				began, asks := time.Now(), 0
				counts := func(ctx context.Context) (bool, error) {
					asks++
					return c.says[min(asks, len(c.says))-1](ctx)
				}
				stopped := func() error {
					if c.out > 0 && time.Since(began) >= c.out {
						return errOut
					}
					return nil
				}
				counted, err := pollCounted(ctx, readiness{poll: poll, counted: bound}, counts, stopped)
				if counted != c.counted || !errors.Is(err, c.want) || (c.want == nil) != (err == nil) {
					t.Errorf("it ends with %v, %v, want %v, %v", counted, err, c.counted, c.want)
				}
				if took := time.Since(began); took != c.took {
					t.Errorf("it waited %s over %d asks, want %s", took, asks, c.took)
				}
			})
		})
	}
}
