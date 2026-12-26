package engine

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/version"
)

// WHICH RELEASE WOULDN'T START IS SAID WHERE IT ISN'T THE ONE THAT RUNS: whoever upgraded
// the program has that to undo, and a file that was fine an hour ago.
//
// Mutation: name the release every time, or never.
func TestARefusedStartNamesTheReleaseThatRefusesIt(t *testing.T) {
	t.Parallel()
	for says, want := range map[string]string{
		version.String(): "node-a wouldn't start again: no such key",
		"v9.9.9":         "node-a wouldn't start again with v9.9.9, the release installed now: no such key",
		// A program that couldn't be started at all.
		"": "node-a wouldn't start again: no such key",
	} {
		e := &Engine{id: "node-a", checkStart: func(context.Context, string) error {
			return &engineparent.WouldFail{Reason: "no such key", Version: says}
		}}
		err := e.startsAgain(t.Context())
		if fails, is := errors.AsType[*WouldNotStart](err); !is || fails.Why() != want {
			t.Errorf("refused by %q it says %v, want %q", says, err, want)
		}
	}
}

// THE NEXT START IS CHECKED WHILE THE FLEET IS ASKED, and for less than whoever asked waits:
// one that hangs, on a keyring nobody serves, leaves the order undecided, not unanswered.
//
// Mutation: check it before the fleet is asked, or after; give the check no end of its own.
func TestTheNextStartIsCheckedWhileTheFleetIsAsked(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newToldFleet().started(t, "node-a", &fakeMember{group: groupOf("node-a", "node-b", "node-c")})
		listed, checked := make(chan struct{}), make(chan struct{})
		list := sync.OnceFunc(func() { close(listed) })
		e.backends.streams = unlistedFor{e.backends.streams, func() bool {
			list()
			select {
			case <-checked:
			case <-time.After(nodeJudgeWait):
				t.Error("the next start waits for what the fleet answers")
			}
			return false
		}}
		e.checkStart = func(ctx context.Context, _ string) error {
			close(checked)
			select {
			case <-listed:
			case <-ctx.Done():
				t.Error("the fleet is asked only once the next start was checked")
			}
			<-ctx.Done()
			return ctx.Err()
		}
		before := time.Now()
		_, err := e.orderSelf(t.Context(), restart, "node-a")
		if took := time.Since(before); !errors.Is(err, ErrNodeUndecided) || took >= nodeJudgeWait {
			t.Errorf("answered %v after %v, want it undecided within the %v a node has", err, took, nodeJudgeWait)
		}
	})
}
