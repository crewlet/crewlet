package engine

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/search"
)

// THE SEMANTIC INDEX'S DUTY READS THIS NODE AS CURRENT ON THE VECTOR LOG once
// it has applied everything the log holds: the step decides nothing from a
// node behind it, so a node with nothing left to apply read as behind would
// never take one.
func TestTheIndexDutyReadsANodeThatAppliedTheLogAsCurrent(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	duty := &embedDuty{engine: e, log: s.Domain(search.Domain{}.Name())}
	standing, err := duty.standing(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !standing.Current {
		t.Fatal("a node with nothing on its vector log to apply is read as behind it")
	}
}

// A NODE THAT RETAINS A RECORD IS NOT CURRENT, though its position is at the log's end: a
// record under a key it lacks has no row here, and a comparison with a restored log would
// take that for a page that was withdrawn, and withdraw a good vector.
//
// Mutation: ask the position alone.
func TestTheDutyReadsANodeThatRetainsAVectorAsNotCurrent(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	running := e.core.Load().log.Domain(search.Domain{}.Name())
	putVector(t, e, "held", "here", 1)
	theirs := vectorOf(e, "theirs", "peer", 1)
	body, err := theirs.Encode()
	if err != nil {
		t.Fatal(err)
	}
	signer, err := recordseal.NewSigner(running.domain.Name(), recordseal.OneKey("peers", "a key this node does not hold"))
	if err != nil {
		t.Fatal(err)
	}
	seq, _, err := running.log.Append(t.Context(), running.spec.SubjectPrefix+"."+theirs.Subject.String(),
		theirs.OpID, nil, signer.Seal(body))
	if err != nil {
		t.Fatalf("append a peer's vector: %v", err)
	}
	waitUntil(t, 15*time.Second, "the node to pass the record", func() bool { return running.runner.Reached().Seq >= seq })
	if _, retains := running.runner.Deferred(); !retains {
		t.Fatal("the node retained nothing: the premise fails")
	}
	standing, err := (&embedDuty{engine: e, log: running}).standing(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if standing.Current {
		t.Error("a node that retains a record under a key it lacks is read as current on the vector log")
	}
}
