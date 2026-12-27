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
