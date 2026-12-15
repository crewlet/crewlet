package sandbox

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
)

// memoryApplies records each capture handed it, and answers left.
type memoryApplies struct {
	got  []MemoryCapture
	left func(MemoryCapture) executorkeep.LeftOuts
}

func (m *memoryApplies) ApplyMemory(_ context.Context, c MemoryCapture) (executorkeep.LeftOuts, error) {
	m.got = append(m.got, c)
	if m.left == nil {
		return c.LeftOut, nil
	}
	return m.left(c), nil
}

// memoryRun is a launched run whose box recorded its memory restore under
// launch, its turn woken by senders.
func memoryRun(t *testing.T, store *CoordStore, launch string, senders []provenance.Author) PendingRun {
	t.Helper()
	if _, err := store.BeginLaunch(t.Context(), PendingRun{TurnID: "t1", AgentHandle: "swe"}, Fence{}); err != nil {
		t.Fatal(err)
	}
	if err := store.AttachSandbox(t.Context(), "t1", BoxRef{SandboxID: "box-1", CommandID: "cmd-1",
		MemoryLaunch: launch, MemoryAuthors: senders}, Fence{}); err != nil {
		t.Fatal(err)
	}
	run, _, err := store.Get(t.Context(), "t1")
	if err != nil {
		t.Fatal(err)
	}
	return run
}

// memoryChange is a change of path a take hands back.
func memoryChange(path, content string) executorkeep.FileChange {
	return executorkeep.FileChange{Path: path, Kind: executorkeep.FileMemory, Format: executorkeep.WholeFile.Name(),
		Digest: executorkeep.FileDigest(content), Size: int64(len(content)), Captured: &content}
}

// A TAKE IS APPLIED WITH WHAT ITS TURN READ, AND NEVER AGAINST A RECORD ITS
// LAUNCH DID NOT WRITE. The apply carries the turn and every author its ledger
// holds: the senders that woke it, added at attach, and a fenced read's
// authors added after the claim, which the take's own copy of the row does not
// hold. A take whose box answers another record's digest applies nothing and
// names every file unbased on the run.
//
// Mutations, each red: apply off the claimed copy (the late author is lost);
// apply a take whose digest differs; drop the senders at attach.
func TestATakeIsAppliedWithWhatItsTurnReadAndNeverAgainstAnotherLaunch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := NewCoordStore(memory.NewFleet(), fleetOf(time.Now))
	person := provenance.Author{Kind: iam.ActorHuman, Seat: "founder"}
	run := memoryRun(t, store, "launch-digest", []provenance.Author{person})
	stranger := provenance.Author{Kind: iam.ActorHuman}
	if _, err := store.AddMemoryAuthors(ctx, "t1", []provenance.Author{stranger}); err != nil {
		t.Fatal(err)
	}
	writes := &memoryApplies{}
	c := &Coordinator{pending: store, memory: writes}
	c.applyMemory(ctx, run, MemoryTake{Harness: "claude-code", Launch: "launch-digest",
		Changes: []executorkeep.FileChange{memoryChange("a.md", "a")}})
	if len(writes.got) != 1 {
		t.Fatalf("the take was applied %d times, want once", len(writes.got))
	}
	prov := writes.got[0].Provenance
	if prov.Turn != "t1" || !prov.Outside || len(prov.Authors) != 2 || writes.got[0].Handle != "swe" {
		t.Errorf("the take was applied as %+v by %s, want turn t1, the sender and the late outside author",
			prov, writes.got[0].Handle)
	}

	c.applyMemory(ctx, run, MemoryTake{Harness: "claude-code", Launch: "rewritten",
		Changes: []executorkeep.FileChange{memoryChange("b.md", "b")}})
	if len(writes.got) != 1 {
		t.Fatal("a take whose box's launch record was rewritten was applied")
	}
	got, _, err := store.Get(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if l := got.MemoryLeftOut; l == nil || len(l.Files) != 1 || l.Files[0] != (executorkeep.LeftOut{Path: "b.md",
		Why: executorkeep.LeftUnbased}) {
		t.Errorf("the run records %+v left out, want b.md unbased", l)
	}
}

// AN APPLY NO DATA NODE TOOK IS NAMED ON THE RUN, NEVER DROPPED SILENTLY:
// what the engine answers left out (each file an older node refused,
// LeftUnapplied) is what the run's record says, and a later take of the same
// launch that leaves nothing out clears it.
//
// Mutation: record nothing when the apply answers left-outs, or keep the old
// record beside an empty take.
func TestAnApplyNoDataNodeTookIsNamedOnTheRun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := NewCoordStore(memory.NewFleet(), fleetOf(time.Now))
	run := memoryRun(t, store, "launch-digest", nil)
	writes := &memoryApplies{left: func(c MemoryCapture) executorkeep.LeftOuts {
		var left executorkeep.LeftOuts
		for _, f := range c.Changes {
			left.Add(f.Path, executorkeep.LeftUnapplied)
		}
		return left
	}}
	c := &Coordinator{pending: store, memory: writes}
	c.applyMemory(ctx, run, MemoryTake{Harness: "claude-code", Launch: "launch-digest",
		Changes: []executorkeep.FileChange{memoryChange("a.md", "a")}})
	got, _, err := store.Get(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if l := got.MemoryLeftOut; l == nil || len(l.Files) != 1 || l.Files[0].Why != executorkeep.LeftUnapplied {
		t.Fatalf("the run records %+v left out, want a.md unapplied", l)
	}
	c.applyMemory(ctx, run, MemoryTake{Harness: "claude-code", Launch: "launch-digest"})
	if got, _, err = store.Get(ctx, "t1"); err != nil || got.MemoryLeftOut != nil {
		t.Errorf("a take that left nothing out keeps %+v on the run (%v)", got.MemoryLeftOut, err)
	}
}

// A TURN'S MEMORY LEDGER IS WRITTEN ONLY WHEN IT CHANGES: a read of an author
// it already names, or already counted past the named, or of nobody, leaves
// the row unwritten, so a turn reading one page a hundred times costs the
// coordination store one write.
//
// Mutation: have AddMemoryAuthors report a write whatever Add answered, or
// count every read past the named, and this goes red.
func TestAnAuthorTheLedgerHoldsIsNeverWrittenAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := NewCoordStore(memory.NewFleet(), fleetOf(time.Now))
	person := provenance.Author{Kind: iam.ActorHuman, Seat: "founder"}
	memoryRun(t, store, "launch-digest", []provenance.Author{person})
	for _, step := range []struct {
		authors []provenance.Author
		write   bool
	}{
		{[]provenance.Author{person}, false},
		{nil, false},
		{[]provenance.Author{{Kind: iam.ActorAgent, Seat: "swe"}}, true},
		{[]provenance.Author{{Kind: iam.ActorAgent, Seat: "swe"}, person}, false},
		{[]provenance.Author{{}}, true},
		{[]provenance.Author{{}}, false},
		{agents("a", 5), true},
		{agents("past", 1), true},
		{agents("past", 1), false},
		{append(agents("a", 5), agents("past", 1)...), false},
	} {
		wrote, err := store.AddMemoryAuthors(ctx, "t1", step.authors)
		if err != nil {
			t.Fatal(err)
		}
		if wrote != step.write {
			t.Errorf("adding %v wrote the row: %v, want %v", step.authors, wrote, step.write)
		}
	}
	run, _, err := store.Get(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if got := run.MemoryAuthors; len(got.Authors) != executorkeep.TurnAuthorsMax || !got.Outside ||
		got.MoreAuthors != 1 {
		t.Errorf("the ledger holds %+v, want eight named, an outside party among them, and one more", got)
	}
}

// agents is n agent seats named prefix and a number.
func agents(prefix string, n int) []provenance.Author {
	out := make([]provenance.Author, n)
	for i := range out {
		out[i] = provenance.Author{Kind: iam.ActorAgent, Seat: fmt.Sprintf("%s%d", prefix, i)}
	}
	return out
}
