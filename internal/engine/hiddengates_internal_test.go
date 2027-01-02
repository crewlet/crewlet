package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// forgesGate appends a record nobody signed on subject of e's tracker log, and answers where it is once e stands at it or at one before.
func forgesGate(t *testing.T, e *Engine, subject fmt.Stringer) statelog.Position {
	t.Helper()
	running := e.core.Load().log.Domain(worklet.Domain{}.Name())
	seq, _, err := running.log.Append(t.Context(), running.spec.SubjectPrefix+"."+subject.String(), "", nil, []byte("nobody signed this"))
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, time.Minute, "the node to stand at the forged record", func() bool {
		_, stands := running.runner.StandsAt()
		return stands
	})
	return statelog.Position{Stream: running.spec.Name, Generation: running.runner.Committed().Generation, Seq: seq}
}

// forgesOpener is forgesGate for the record that would open the next generation.
func forgesOpener(t *testing.T, e *Engine) statelog.Position {
	t.Helper()
	running := e.core.Load().log.Domain(worklet.Domain{}.Name())
	enc, err := generationEncoder(running.domain)
	if err != nil {
		t.Fatal(err)
	}
	opener, _ := enc.GenerationSubject(running.runner.Committed().Generation + 1)
	return forgesGate(t, e, opener)
}

// readsAsFarAs has the register say that node stands where e does on every log.
func readsAsFarAs(t *testing.T, e *Engine, node string) {
	t.Helper()
	s := e.core.Load().log
	s.publishPositions(t.Context())
	row, found, err := s.fleet.PositionsOf(t.Context(), e.id)
	if err != nil || !found {
		t.Fatalf("this node's row: %t, %v", found, err)
	}
	row.NodeID = node
	if err := s.fleet.PutPositions(t.Context(), row); err != nil {
		t.Fatal(err)
	}
}

// evictedEverywhere is a node that has node-x evicted on each log, by its rows.
func evictedEverywhere(t *testing.T, node string) *Engine {
	t.Helper()
	e, _, _ := bootRejoinNode(t)
	e.stopNodeRemovals()
	quietHeartbeat(e.core.Load().log)
	quietTheCollector(e)
	readsAsFarAs(t, e, node)
	res, err := e.NodeGate().Evict(t.Context(), GateRequest{Node: node, OpID: statelog.NewOpID(time.Now(), "evict"), By: gateOperator})
	if err != nil || !res.Complete() {
		t.Fatalf("evict %s: %+v, %v", node, res.Domains, err)
	}
	waitUntil(t, time.Minute, "the eviction in every log's rows", func() bool { return len(unevictedOn(t, e, node)) == 0 })
	return e
}

// seesToRemovals is e's part in the removals with the duty its own, and a look by it at node's: false once that is off the record.
func seesToRemovals(t *testing.T, e *Engine, node string) (d *nodeRemovalsDuty, looks func() (coord.NodeRemoval, bool)) {
	d = e.nodeRemovalsHere()
	d.declines, d.claim = nil, func(context.Context) (bool, error) { return true, nil }
	return d, func() (coord.NodeRemoval, bool) {
		t.Helper()
		if _, err := d.look(t.Context()); err != nil {
			t.Fatal(err)
		}
		is, found, err := e.backends.Fleet.NodeRemoval(t.Context(), node)
		if err != nil {
			t.Fatal(err)
		}
		return is, found
	}
}

// trackerGate is what a gate answered for the tracker log.
func trackerGate(t *testing.T, res GateResult) DomainGate {
	t.Helper()
	i := slices.IndexFunc(res.Domains, func(d DomainGate) bool { return d.Domain == worklet.Domain{}.Name() })
	if i < 0 {
		t.Fatalf("the gate says nothing of the tracker log: %+v", res.Domains)
	}
	return res.Domains[i]
}

// A NODE OF WHICH NOBODY CAN TELL WHETHER A LOG HAS IT EVICTED IS NEVER SHOWN AS ONE THAT ISN'T: a backup says that it can't name everybody,
// the status names it with the log, and a gate on it that no later one can count by says that its node goes on being counted.
//
// Mutations, each red: have the backup's list leave it out in silence; name only a log that can't be read at all; leave what still hides the
// node out of the gate's answer.
func TestNobodyIsShownAsNotEvictedWhereThatCantBeTold(t *testing.T) {
	t.Parallel()
	const goes = "node-x"
	e := evictedEverywhere(t, goes)
	tracker := worklet.Domain{}.Name()
	untold := func() (logs []string) {
		t.Helper()
		report, ok := e.RetentionReport(t.Context())
		if !ok {
			t.Fatal("no report")
		}
		for _, d := range report.Domains {
			if row, err := json.Marshal(d); err != nil || strings.Contains(string(row), `"evictions_untold":["`+goes+`"]`) {
				logs = append(logs, d.Domain)
			}
		}
		return logs
	}
	if ids, err := e.evictedAnywhere(t.Context()); err != nil || !slices.Equal(ids, []string{goes}) || untold() != nil {
		t.Fatalf("with every record read the logs have %v evicted (%v), and %v can't tell it of %s", ids, err, untold(), goes)
	}

	gate := forgesGate(t, e, worklet.EvictionSubject(goes))
	if _, err := e.evictedAnywhere(t.Context()); err == nil || !strings.Contains(err.Error(), tracker+" (of "+goes+")") {
		t.Errorf("a backup's list has the error %v, want it to say that the %s log can't tell it of %s", err, tracker, goes)
	}
	if got := untold(); !slices.Equal(got, []string{tracker}) {
		t.Errorf("the status says that %v can't tell it of %s, want %s", got, goes, tracker)
	}

	opener := forgesOpener(t, e)
	again := GateRequest{Node: goes, OpID: statelog.NewOpID(time.Now(), "evict"), By: gateOperator, Past: []statelog.Position{gate, opener}}
	res, err := e.NodeGate().Evict(t.Context(), again)
	if err != nil || !res.Complete() {
		t.Fatalf("evicted past both records: %+v, %v", res.Domains, err)
	}
	if said := trackerGate(t, res).Remedy().Detail; !strings.Contains(said, "goes on counting the node: "+gate.String()) ||
		!strings.Contains(said, opener.String()+" (opens a generation) can't be read here. Nothing ends that") {
		t.Errorf("the eviction beside a record nobody can read that opened a generation says %q, want that its node is still counted", said)
	}
}

// A NODE SOMEBODY HAS BACK IS BACK ONCE NO LOG MAY STILL HAVE IT EVICTED, and one that can't tell may: the return stays on the record, with the
// command for that log, until somebody has run it.
//
// Mutation: take a log that can't tell for one that has it back.
func TestAReturnWaitsForALogThatCantTellWhetherItsNodeIsEvicted(t *testing.T) {
	t.Parallel()
	const back = "node-x"
	e := evictedEverywhere(t, back)
	readsAsFarAs(t, e, back)
	gate := forgesGate(t, e, worklet.EvictionSubject(back))
	presentAsDataNode(t, e, back)
	asksFor(t, e.backends.Fleet, func(is *coord.NodeRemoval) { is.Step = coord.RemovalReturns }, back)
	_, looks := seesToRemovals(t, e, back)
	var is coord.NodeRemoval
	for i := range 4 {
		var found bool
		if is, found = looks(); !found {
			t.Fatalf("look %d takes the return off the record, and nobody can tell whether the log still has the node evicted", i+1)
		}
		if command := " -op-id " + is.OpID + " -past " + gate.String() + "`"; !strings.Contains(is.Waits, "`crewlet retention readmit "+back) ||
			!strings.Contains(is.Waits, command) {
			t.Fatalf("look %d has the return wait for %q, want the command with %s", i+1, is.Waits, command)
		}
	}
	res, err := e.NodeGate().Readmit(t.Context(), GateRequest{Node: back, OpID: is.OpID, By: gateOperator, Past: []statelog.Position{gate}})
	if err != nil || !res.Complete() {
		t.Fatalf("the command ended as %+v, %v, want the readmission on every log", res.Domains, err)
	}
	if said := trackerGate(t, res); said.Hidden != nil {
		t.Errorf("the readmission says %q, want nothing left that hides the node", said.Remedy().Detail)
	}
	if is, found := looks(); found {
		t.Errorf("with the command run the return stands as %q and waits for %q, want it off the record", is.Step, is.Waits)
	}
}

// BESIDE A RECORD NOBODY CAN READ THAT OPENED A GENERATION NO REMOVAL ENDS, and it says so: whoever is evicted can't be told from that log any
// more, by no eviction and no re-anchor after it.
//
// Mutations, each red: say only that the log can't be read; name a way on that isn't one.
func TestARemovalBesideAnOpenerNobodyCanReadSaysThatNothingEndsIt(t *testing.T) {
	t.Parallel()
	const goes = "node-x"
	e, _, _ := bootRejoinNode(t)
	e.stopNodeRemovals()
	quietHeartbeat(e.core.Load().log)
	quietTheCollector(e)
	readsAsFarAs(t, e, goes)
	view, err := e.ReanchorStatus(t.Context(), worklet.Domain{}.Stream().Name) // while the log can still be read
	if err != nil {
		t.Fatal(err)
	}
	opener := forgesOpener(t, e)
	asksFor(t, e.backends.Fleet, func(is *coord.NodeRemoval) { is.Step = coord.RemovalLeaves }, goes)
	_, looks := seesToRemovals(t, e, goes)
	waits := func(when string) coord.NodeRemoval {
		t.Helper()
		is, _ := looks()
		if is.Step != coord.RemovalLeaves || !strings.Contains(is.Waits, opener.String()+" (opens a generation) can't be read here: Nothing ends that, "+
			"no eviction and no re-anchor") {
			t.Errorf("%s the removal stands as %q and waits for %q, want it to name %s and say that nothing ends it", when, is.Step, is.Waits, opener)
		}
		return is
	}
	is := waits("at first")

	if _, err := e.ReanchorStatus(t.Context(), opener.Stream); !errors.Is(err, statelog.ErrReanchorRefused) {
		t.Errorf("what a re-anchor would do is answered with %v, want it refused", err)
	}
	for _, force := range []bool{false, true} {
		if _, err := e.Reanchor(t.Context(), ReanchorRequest{Stream: opener.Stream, By: reanchorOperator,
			Confirm: statelog.ConfirmationOf(view.CreatedAt), Force: force, Discard: force}); !errors.Is(err, statelog.ErrReanchorRefused) {
			t.Errorf("with force and discard %t the re-anchor ends as %v, want it refused", force, err)
		}
	}
	waits("after the re-anchor")

	res, err := e.NodeGate().Evict(t.Context(), GateRequest{Node: goes, OpID: is.OpID, By: gateOperator, Past: []statelog.Position{opener}})
	if err != nil || !res.Complete() {
		t.Fatalf("evicted by hand: %+v, %v", res.Domains, err)
	}
	waits("with the eviction on the log")
}
