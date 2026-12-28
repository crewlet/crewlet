package statelog_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/statelog"
)

// WHAT A LOSS NEEDS DONE FIRST IS DONE BEFORE ANYTHING OF THE REANCHOR IS WRITTEN, and only for one that gives records up:
// for whichever flag let it, for what evicted nodes wrote, which nobody is asked about, and also where it goes on in a
// generation that is open already. One that is refused, or that loses nothing, has nothing done.
//
// Mutations: call it for every reanchor, or before it is permitted; leave out either call, the force flag, or the evicted
// nodes' records; go by the plan's discarded record alone; go on over its error.
func TestWhatALossNeedsIsDoneBeforeTheReanchorIsWritten(t *testing.T) {
	t.Parallel()
	guard := func(force, discard bool) statelog.ReanchorGuard {
		g := confirmed()
		g.Force, g.Discard = force, discard
		return g
	}
	unheld := func(in *statelog.ReanchorInputs) {
		in.KeyedTo, in.FirstSeq, in.LastSeq = reanchorCreated, 1, 3
		in.Unheld = &statelog.TailRecord{Seq: 3, Writer: "node-b", OpID: "op-3"}
	}
	readBefore := func(in *statelog.ReanchorInputs) {
		in.ReadBefore = &statelog.HeldRecord{StreamCreatedAt: keyedCreated, Generation: 1, Seq: 9_400}
	}
	open := func(in *statelog.ReanchorInputs) {
		in.KeyedTo, in.FirstSeq, in.LastSeq = reanchorCreated, 1, 9_500
		in.Followed = &statelog.Followed{Off: true, Generation: 2, Writer: "node-c", Cursor: 9_100}
	}
	for name, tc := range map[string]struct {
		in    func(*statelog.ReanchorInputs)
		guard statelog.ReanchorGuard
		done  bool // what the loss needs
	}{
		"nothing is lost":                    {func(*statelog.ReanchorInputs) {}, guard(false, false), false},
		"a flag that nothing asked for":      {func(*statelog.ReanchorInputs) {}, guard(false, true), false},
		"it is forced":                       {func(*statelog.ReanchorInputs) {}, guard(true, false), true},
		"it discards a record":               {unheld, guard(false, true), true},
		"it would, and nobody accepted that": {unheld, guard(false, false), false},
		"a replaced database had read more":  {readBefore, guard(false, true), true},
		"in an open generation, with less":   {func(in *statelog.ReanchorInputs) { open(in); readBefore(in) }, guard(false, true), true},
		"evicted nodes' records go with it":  {func(in *statelog.ReanchorInputs) { in.Skipped.Evicted = 3 }, guard(false, false), true},
		"more of them than anybody counted": {func(in *statelog.ReanchorInputs) {
			in.Skipped.AtLeast, in.Skipped.NewestEvicted = true, &statelog.TailRecord{Seq: 3}
		}, guard(false, false), true},
	} {
		f := newReanchorFixture(t)
		in := reanchorInputs()
		tc.in(&in)
		seedCursor(t, f.estate, probeStream,
			statelog.Position{Stream: probeStream, Generation: 1, Seq: 9_000}, in.KeyedTo)
		if err := f.estate.Tx(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(t.Context(), probeDDL)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if in.Unheld != nil { // the reanchor reads what it would go on without
			for seq := uint64(1); seq <= in.LastSeq; seq++ {
				op := fmt.Sprintf("op-%d", seq)
				f.log.put(fmt.Sprintf("probe.object.o%d", seq), op, probeBody(t, seq, op))
			}
		}
		stops, done := errors.New("the store is gone"), false
		deps := f.deps(probeDomain{})
		deps.BeforeLoss = func(context.Context) error {
			done = true
			return stops
		}
		_, err := statelog.Reanchor(t.Context(), deps, in, tc.guard)
		if done != tc.done || errors.Is(err, stops) != tc.done {
			t.Errorf("%s: done=%v, and the reanchor answers %v; want done=%v", name, done, err, tc.done)
		}
		if tc.done && len(f.order) > 0 {
			t.Errorf("%s: it couldn't be done, and the reanchor went on to %v", name, f.order)
		}
	}

	// IT STAYS DONE where the reanchor fails after it, and comes before the record.
	f := newReanchorFixture(t)
	seedCursor(t, f.estate, probeStream, statelog.Position{Stream: probeStream, Generation: 1, Seq: 9_000}, keyedCreated)
	f.log.refuse = &natsjs.APIError{ErrorCode: 10999, Code: 400, Description: "something the server named"}
	deps := f.deps(probeDomain{})
	deps.BeforeLoss = func(context.Context) error {
		f.order = append(f.order, "loss")
		return nil
	}
	if _, err := statelog.Reanchor(t.Context(), deps, reanchorInputs(), guard(true, false)); err == nil {
		t.Fatal("the premise: the broker takes no record")
	}
	if len(f.order) == 0 || f.order[0] != "loss" || slices.Contains(f.order, "consumer") {
		t.Errorf("the steps ran as %s, want what the loss needs first", strings.Join(f.order, ", "))
	}
}
