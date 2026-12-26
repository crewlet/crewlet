package jsprovision

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
)

// question is a [Question] a case answers itself.
type question func(context.Context) error

func (q question) Ask(ctx context.Context) error { return q(ctx) }

// A REQUEST THE LEADER NEVER ANSWERED IS TOLD FROM A REPLY STILL CROSSING by a small
// question behind it: its answer comes after any reply the leader sent, so one heard
// first means there is none. The reply here may cross for five and a half minutes, past
// its callers' ends, so a request an election dropped was waited for to them.
//
// Mutation: ask nothing behind a request, and the dropped one is never asked again.
// Mutation: presume it lost where the question got no answer, and the reply still
// crossing is asked for twice.
func TestARequestTheLeaderNeverAnsweredIsAskedAgain(t *testing.T) {
	t.Parallel()
	const handling, crossing = 10 * time.Second, 320 * time.Second
	const built, lost = ReadTerm + handling, time.Duration(-1)
	for _, c := range []struct {
		name string
		// arrives is how long the first request's reply takes, and told how long the
		// question's answer does: lost for one that never comes.
		arrives, told time.Duration
		answer        error
		asked         []time.Duration
	}{
		{"dropped, and the leader answers", lost, 3 * time.Second, nil,
			[]time.Duration{0, built + 3*time.Second + ReAsk}},
		{"still crossing, the question behind it", 90 * time.Second, lost, nil, []time.Duration{0}},
		{"still crossing, and another member refused the question", 90 * time.Second,
			time.Second, nats.ErrTimeout, []time.Duration{0}},
		{"heard, and decoded as the answer behind it is", built + ReAsk/2, 0, nil, []time.Duration{0}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
				defer cancel()
				after := func(ctx context.Context, d time.Duration, err error) error {
					if d == lost {
						<-ctx.Done()
						return ctx.Err()
					}
					due := time.NewTimer(d)
					defer due.Stop()
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-due.C:
						return err
					}
				}
				behind := question(func(ctx context.Context) error { return after(ctx, c.told, c.answer) })
				start := time.Now()
				var at []time.Duration
				v, err := ReadWith(ctx, Clustered(true).Timing().Crossing(handling, crossing, behind),
					func(ctx context.Context) (int, error) {
						at = append(at, time.Since(start)) // one at a time: seconds apart
						if len(at) > 1 {
							return 7, nil
						}
						return 7, after(ctx, c.arrives, nil)
					}, nil)
				if err != nil || v != 7 {
					t.Errorf("the read answered (%d, %v), want its reply", v, err)
				}
				if !slices.Equal(at, c.asked) {
					t.Errorf("the read asked at %v, want %v", at, c.asked)
				}
			})
		})
	}
}
