package jsapi

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// PASSES ARE MADE UNTIL ONE COMES TO ITS END. Where this leader alone can answer, three that are
// lost say that none gets through, and whoever has another way to read goes that way. While one
// before it may still answer, more are made, for as long as a read of the leader is asked.
//
// Mutations: give up on the third whoever may answer; ask a server that makes no such pass for as
// long as a lost one is made again; make a pass again whatever ended it; make them without an end.
func TestPassesAreMadeUntilOneComesToItsEnd(t *testing.T) {
	t.Parallel()
	const client = 5 * time.Second
	broken := errors.New("anything else")
	for _, tc := range []struct {
		name    string
		settled bool
		failed  int // how many passes fail, with err
		err     error
		made    int   // 0 is more than PassesMost
		other   bool  // whether it is read otherwise
		want    error // where it is not
	}{
		{name: "the first", settled: true, made: 1},
		{name: "two lost", settled: true, failed: 2, err: ErrPassLost, made: 3},
		{name: "every one lost", settled: true, failed: 1 << 30, err: ErrPassLost, made: PassesMost, other: true, want: ErrPassLost},
		{name: "five lost, a member away", failed: 5, err: ErrPassLost, made: 6},
		{name: "every one lost, a member away", failed: 1 << 30, err: ErrPassLost, want: context.DeadlineExceeded},
		{name: "no such pass", settled: true, failed: 1 << 30, err: ErrOtherCopy, made: 1, other: true, want: ErrOtherCopy},
		{name: "no such pass, a member away", failed: 1 << 30, err: ErrOtherCopy, made: PassesMost, other: true, want: ErrOtherCopy},
		{name: "anything else", failed: 1 << 30, err: broken, made: 1, want: broken},
	} {
		for _, has := range []bool{true, false} {
			synctest.Test(t, func(t *testing.T) {
				l, made, given := &Leader{timeout: client}, 0, 0
				var otherwise func(int, error) error
				if has {
					otherwise = func(n int, last error) error {
						if given = n; !errors.Is(last, tc.err) {
							t.Errorf("%s: read otherwise for %v, want %v", tc.name, last, tc.err)
						}
						return nil
					}
				}
				began := time.Now()
				err := l.Passes(t.Context(), func() (bool, error) {
					if made++; made <= tc.failed {
						return tc.settled, tc.err
					}
					return tc.settled, nil
				}, otherwise)
				took := time.Since(began)
				want := tc.want
				if tc.other && has {
					want = nil
				}
				if !errors.Is(err, want) || want != nil && !errors.Is(err, tc.err) {
					t.Errorf("%s (another way %v): %v, want %v", tc.name, has, err, want)
				}
				if tc.made == 0 && (made <= PassesMost || took != client) || tc.made != 0 && made != tc.made {
					t.Errorf("%s (another way %v): %d passes in %v, want %d", tc.name, has, made, took, tc.made)
				}
				if (given != 0) != (tc.other && has) || given != 0 && given != made {
					t.Errorf("%s: read otherwise after %d of %d passes, want it %v", tc.name, given, made, tc.other && has)
				}
			})
		}
	}
}

// A READING IS TRIED FOR AS LONG AS A READ OF THE LEADER IS ASKED: a caller without a deadline
// was sized against the client's own bound, and no other waits past the longest silence the
// broker keeps.
//
// Mutation: answer one bound for both.
func TestAReadingIsTriedForAsLongAsALeadersReadIsAsked(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		deadline  bool
		own, want time.Duration
	}{
		{"no deadline", false, 7 * time.Second, 7 * time.Second},
		{"no deadline, a client that waits longer", false, time.Hour, jsprovision.LookupBudget},
		{"a deadline", true, 7 * time.Second, jsprovision.LookupBudget},
	} {
		ctx, cancel := t.Context(), func() {}
		if tc.deadline {
			ctx, cancel = context.WithTimeout(ctx, time.Hour)
		}
		got := (&Leader{timeout: tc.own}).asked(ctx)
		cancel()
		if got != tc.want {
			t.Errorf("%s: tried for %v, want %v", tc.name, got, tc.want)
		}
	}
}
