package jsapi

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// PASSES ARE MADE UNTIL ONE COMES TO ITS END. Three that are lost say that none gets through, and
// whoever has another way to read goes that way; for whoever has none, more are made for as long as a
// read of the leader is asked. A server that makes no such pass is asked for one alone, and so is one of
// which nothing arrives here, where there is another way.
//
// Mutations: give up on the third with no other way to read; ask a server that makes no such pass
// again; make a pass again whatever ended it; make them without an end, or with no pause; make another where not one word of the leader arrived.
func TestPassesAreMadeUntilOneComesToItsEnd(t *testing.T) {
	t.Parallel()
	const client = 5 * time.Second
	broken := errors.New("anything else")
	for _, tc := range []struct {
		name   string
		failed int // how many passes fail, with err
		err    error
		// How many are made with another way to read, and with none: 0 is until the time is over.
		made, alone int
		other       bool  // whether the other way is gone
		want        error // with no other way
	}{
		{name: "the first", made: 1, alone: 1},
		{name: "two lost", failed: 2, err: ErrPassLost, made: 3, alone: 3},
		{name: "five lost", failed: 5, err: ErrPassLost, made: PassesMost, alone: 6, other: true},
		{name: "every one lost", failed: 1 << 30, err: ErrPassLost, made: PassesMost, other: true, want: context.DeadlineExceeded},
		{name: "no such pass", failed: 1 << 30, err: ErrOtherCopy, made: 1, alone: 1, other: true, want: ErrOtherCopy},
		{name: "not a word of the leader", failed: 1 << 30, err: fmt.Errorf("%w: %w", ErrPassLost, errNoWord), made: 1, other: true, want: context.DeadlineExceeded},
		{name: "anything else", failed: 1 << 30, err: broken, made: 1, alone: 1, want: broken},
	} {
		for _, has := range []bool{true, false} {
			synctest.Test(t, func(t *testing.T) {
				l, made, given := &Leader{timeout: client}, 0, 0
				var otherwise func(int, error) error
				want, passes := tc.want, tc.alone
				if has {
					passes = tc.made
					otherwise = func(n int, last error) error {
						if given = n; !errors.Is(last, tc.err) {
							t.Errorf("%s: read otherwise for %v, want %v", tc.name, last, tc.err)
						}
						return nil
					}
					if tc.other {
						want = nil
					}
				}
				began := time.Now()
				err := l.Passes(t.Context(), func() error {
					if made++; made <= tc.failed {
						return tc.err
					}
					return nil
				}, otherwise)
				took := time.Since(began)
				if !errors.Is(err, want) || want != nil && !errors.Is(err, tc.err) {
					t.Errorf("%s (another way %v): %v, want %v", tc.name, has, err, want)
				}
				if most := PassesMost + int(client/betweenTries); passes == 0 && (made <= PassesMost || made > most || took != client) ||
					passes != 0 && made != passes {
					t.Errorf("%s (another way %v): %d passes in %v, want %d", tc.name, has, made, took, passes)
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

// A LOST PASS IS MADE AGAIN WHERE THE LEADER'S WORD CAME, since what it sends gets here; where not even that
// came in the pass's whole wait, whoever has another way to read goes it at once, and waits no second time.
//
// Mutations: say of a pass whose word came that none did; make another pass where none did.
func TestAPassIsMadeAgainOnlyWhereTheLeadersWordCame(t *testing.T) {
	t.Parallel()
	const quiet = PassIdle + time.Minute
	for _, tc := range []struct {
		came bool
		made int
		took time.Duration
	}{{true, PassesMost, PassesMost * PassIdle}, {false, 1, quiet}} {
		synctest.Test(t, func(t *testing.T) {
			l, made, otherwise, began := &Leader{timeout: time.Hour}, 0, false, time.Now()
			err := l.Passes(t.Context(), func() error {
				made++
				_, err := word(t.Context(), quiet, func(ctx context.Context) (*nats.Msg, error) {
					<-ctx.Done()
					return nil, ctx.Err()
				}, func(ctx context.Context) error {
					if tc.came {
						return nil
					}
					<-ctx.Done()
					return ctx.Err()
				})
				return l.lost(t.Context(), err)
			}, func(int, error) error { otherwise = true; return nil })
			if took := time.Since(began); err != nil || !otherwise || made != tc.made || took != tc.took {
				t.Errorf("the word came %t: %d passes in %v, then another way %t, %v; want %d in %v",
					tc.came, made, took, otherwise, err, tc.made, tc.took)
			}
		})
	}
}
