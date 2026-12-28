package jsprovision

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// noLeader is a member's answer that the group asked, or the metadata group,
// has no leader, as the client decodes it.
func noLeader() error {
	return &jetstream.APIError{Code: 503, ErrorCode: errCodeNoLeader,
		Description: "JetStream system temporarily unavailable"}
}

// loops is every way this package asks a request, each asking one until it
// returns nil: a read ([ReadWith], and so [Lookup] and [SettleWith]), a write
// ([Timing.Ask], and so [Timing.Write]), a create ([Timing.Place]) and a
// consumer its maker alone reads ([MakeOwn]).
var loops = map[string]func(ctx context.Context, one func(context.Context) error) error{
	"a read": func(ctx context.Context, one func(context.Context) error) error {
		_, err := ReadWith(ctx, fast, func(ctx context.Context) (struct{}, error) {
			return struct{}{}, one(ctx)
		}, nil)
		return err
	},
	"a write":  func(ctx context.Context, one func(context.Context) error) error { return fast.Ask(ctx, one, nil) },
	"a create": func(ctx context.Context, one func(context.Context) error) error { return fast.Place(ctx, one, nil) },
	"a consumer its maker alone reads": func(ctx context.Context, one func(context.Context) error) error {
		tm := fast
		tm.AskTerm = time.Second // all the time it is given, not one ask's
		_, err := MakeOwn(ctx, tm, func(ctx context.Context, _ string) (struct{}, error) {
			return struct{}{}, one(ctx)
		}, func(string, struct{}) {})
		return err
	},
}

// A LEADERLESS ANSWER IS AN ELECTION, WAITED OUT: a member that knows the group
// has no leader answers 503, err_code 10008, and that says nothing about the
// object, so a read, a write and a create each ask again and return what the
// group answers once it leads. A node's boot failed on the first such answer
// (#2770). Mutation: take [Leaderless] as an answer in hedge or in
// [Timing.Ask], and that loop returns the election.
func TestALeaderlessAnswerIsWaitedOutByEveryLoop(t *testing.T) {
	t.Parallel()
	for name, loop := range loops {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				asks := 0
				err := loop(t.Context(), func(context.Context) error {
					if asks++; asks <= 2 {
						return noLeader()
					}
					return nil
				})
				if err != nil || asks != 3 {
					t.Errorf("returned %v after %d asks, want the third ask's answer", err, asks)
				}
			})
		})
	}
}

// A REFUSED REQUEST THAT IS STILL OUT IS LISTENED TO ([StillAsked]), since a member can refuse in
// error before the leader answers. Its answer is taken as it comes, and nobody is asked again
// before the pause after a refusal is over, nor later than after any other one.
//
// Mutation: take the refusal as the request's end, and "after the refusal" is asked twice; wait for
// the refused request's end before asking again, and "never" is asked once in the whole time.
func TestARefusedRequestThatIsStillOutIsListenedTo(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		answers time.Duration // after the refusal, 0 for never
		asks    int
		took    time.Duration
	}{
		"after the refusal":          {answers: fast.ReAsk / 2, asks: 1, took: fast.ReAsk / 2},
		"once it was asked again":    {answers: fast.ReAsk * 3 / 2, asks: 2, took: fast.ReAsk * 3 / 2},
		"never, and then the leader": {asks: 3, took: 2 * fast.ReAsk},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				asks, began := 0, time.Now()
				got, err := ReadWith(t.Context(), fast, func(ctx context.Context) (int, error) {
					asks++
					if ask := asks; ask < 3 {
						refusals := 0
						var next func() (int, error)
						next = func() (int, error) {
							// REFUSED BY TWO MEMBERS, as each may that wrongly knows no leader.
							if refusals++; refusals <= 2 {
								return 0, &StillAsked[int]{Err: noLeader(), Next: next}
							}
							var answered <-chan time.Time
							if ask == 1 && c.answers > 0 {
								answered = time.After(c.answers)
							}
							select {
							case <-answered:
								return 7, nil
							case <-ctx.Done():
								return 0, ctx.Err()
							}
						}
						return next()
					}
					return 7, nil
				}, nil)
				if err != nil || got != 7 || asks != c.asks {
					t.Errorf("read %d, %v after %d asks, want the leader's answer after %d", got, err, asks, c.asks)
				}
				if took := time.Since(began); took != c.took {
					t.Errorf("it took %v, want %v", took, c.took)
				}
			})
		})
	}
}

// A DEADLINE THAT ENDS MID-ELECTION REPORTS THE ELECTION, the last leaderless
// answer, never a bare deadline: a caller classifies it ([Leaderless]; the
// state log's barrier tells no_quorum from broker_stalled by it). Mutation:
// report the deadline, or the silence, and [Leaderless] is false.
func TestADeadlineThatEndsMidElectionReportsTheElection(t *testing.T) {
	t.Parallel()
	for name, loop := range loops {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 3*fast.ReAsk)
				defer cancel()
				asks := 0
				err := loop(ctx, func(context.Context) error {
					asks++
					return noLeader()
				})
				if !Leaderless(err) || asks < 2 {
					t.Errorf("returned %v after %d asks, want the election, asked again", err, asks)
				}
			})
		})
	}
}

// A CALLER GIVING UP IS TOLD SO, not handed the election it gave up during: a
// shutdown reads [context.Canceled]. Mutation: report the last leaderless
// answer on any ending, and the cancellation is lost.
func TestACallerThatGivesUpMidElectionIsToldItGaveUp(t *testing.T) {
	t.Parallel()
	for name, loop := range loops {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				err := loop(ctx, func(context.Context) error {
					cancel()
					return noLeader()
				})
				if !errors.Is(err, context.Canceled) || Leaderless(err) {
					t.Errorf("returned %v, want the cancellation", err)
				}
			})
		})
	}
}

// A WRITE WHOSE CALLER SET NO DEADLINE WAITS ONE ELECTION AT MOST from its
// first leaderless answer, as [ThroughElection] does: past [Election] the
// pinned server's group has a leader or none is coming. Exact, in a bubble.
// Mutation: drop the cap, and a group that never elects holds the write for
// good.
func TestAWriteWithNoDeadlineWaitsOneElectionAtMost(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		err := fast.Ask(t.Context(), func(context.Context) error { return noLeader() }, nil)
		if !Leaderless(err) {
			t.Errorf("Ask returned %v, want the election", err)
		}
		if took := time.Since(start); took > Election || took < Election-fast.ReAsk {
			t.Errorf("Ask waited %v, want one election, %v", took, Election)
		}
	})
}
