package statelog_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
)

// AN ANSWER THAT ISN'T TAKEN IS TOLD: a loop that starts reads its checkpoint again, and a judgement from before that is
// about rows that may be others since. Whoever made it takes it for settled otherwise, and nobody is asked. What somebody
// gave up is given up whichever rows the node holds.
//
// Mutations: drop such an answer without a word; take it all the same; give up only for the rows it was judged on.
func TestAnAnswerAboutEarlierRowsIsRefusedNotDropped(t *testing.T) {
	t.Parallel()
	h := newApplyHarness(t, probeDomain{})
	lost := &statelog.LostRead{Read: statelog.HeldRecord{Seq: 9}, By: statelog.WitnessNode}
	starts := func(seq uint64) (before statelog.Stance) {
		t.Helper()
		before = h.runner.Stance()
		h.fetch.offer(seq, env(seq, "edit", fmt.Sprint(seq), fmt.Sprintf("op-%d", seq), nil))
		if err := h.run(seq); err != nil {
			t.Fatalf("run: %v", err)
		}
		return before
	}
	starts(1)

	before := starts(2)
	if established, _, err := h.runner.ObserveRead(before, lost); established || !errors.Is(err, statelog.ErrRowsMoved) || h.runner.LostRead() != nil {
		t.Fatalf("a question judged before the loop started = %v (%v), and the runner asks %+v, want it refused",
			established, err, h.runner.LostRead())
	}
	if established, _, err := h.runner.ObserveRead(h.runner.Stance(), lost); !established || err != nil || h.runner.LostRead() != lost {
		t.Fatalf("the same judged once more = %v (%v), and the runner asks %+v, want it asked", established, err, h.runner.LostRead())
	}

	before = starts(3)
	if _, cleared, err := h.runner.ObserveRead(before, nil); cleared || !errors.Is(err, statelog.ErrRowsMoved) || h.runner.LostRead() != lost {
		t.Fatalf("an all-clear judged before the loop started = %v (%v), and the runner asks %+v, want it refused",
			cleared, err, h.runner.LostRead())
	}
	h.runner.GivesUpRead()
	if asks := h.runner.LostRead(); asks != nil {
		t.Fatalf("once it is given up the runner asks %+v", asks)
	}
}
