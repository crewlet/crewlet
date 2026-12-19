package engine

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
)

// harnessLog answers every apply with err, keeping each turn it was handed
// and its encoded weight.
type harnessLog struct {
	err     error
	turns   []executordomain.HarnessTurn
	weights []int
}

func (l *harnessLog) ApplyHarnessTurn(_ context.Context, _ executordomain.Call,
	t executordomain.HarnessTurn) (executordomain.HarnessResult, error) {
	raw, err := json.Marshal(t)
	if err != nil {
		return executordomain.HarnessResult{}, err
	}
	l.turns, l.weights = append(l.turns, t), append(l.weights, len(raw))
	return executordomain.HarnessResult{LeftOut: t.LeftOut}, l.err
}

// harnessSeals seals every file it is handed, by path.
type harnessSeals struct{ sealed []string }

func (s *harnessSeals) PutHarnessFile(_ context.Context, _, _, path, content string) (executorkeep.SealedObject, error) {
	s.sealed = append(s.sealed, path)
	return executorkeep.SealedObject{Object: objstore.Object{Key: objstore.Key(uuid.New()),
		Size: int64(len(content))}, ContentKey: "k1"}, nil
}

func (s *harnessSeals) OpenHarnessFile(context.Context, executordomain.HarnessFile) (string, error) {
	return "", nil
}

// capturedOf is a capture of n files of size bytes each.
func capturedOf(n, size int) sandbox.MemoryCapture {
	c := sandbox.MemoryCapture{Handle: "swe", Harness: "claude-code",
		Provenance: executorkeep.TurnProvenance{Turn: "t1"}}
	for i := range n {
		content := strings.Repeat(string(rune('a'+i%26)), size)
		c.Changes = append(c.Changes, executorkeep.FileChange{Path: string(rune('a'+i%26)) + strings.Repeat("x", i/26) + ".md",
			Kind: executorkeep.FileMemory, Format: executorkeep.WholeFile.Name(), Digest: executorkeep.FileDigest(content),
			Size: int64(size), Captured: &content})
	}
	return c
}

// writesOver is harness memory writes over log and seals, every reader
// reading harness records where readers is true and one below them where it
// is false.
func writesOver(log *harnessLog, seals *harnessSeals, readers bool) harnessMemoryWrites {
	answer := harnessReaders{reads: true, places: true}
	if !readers {
		answer = harnessReaders{below: "node n2 reads to record version 15"}
	}
	return writesWith(log, seals, answer)
}

// writesWith is harness memory writes over log and seals whose readers gate
// answers readers.
func writesWith(log *harnessLog, seals *harnessSeals, readers harnessReaders) harnessMemoryWrites {
	return harnessMemoryWrites{log: log,
		objects: func() (harnessObjects, error) { return seals, nil },
		readers: func(context.Context) harnessReaders { return readers }}
}

// A TURN PAST THE QUEUE'S PAYLOAD BOUND IS APPLIED IN ONE REQUEST: nine
// files at the per-file bound and three small ones, past eight MiB in all, go
// as one routed apply within harnessRequestBytes, the small ones inline and
// the rest sealed into objects first and named by them, nothing left out for
// the request's size.
//
// Mutations, each red: inline every file (the request passes the bound); seal
// none and drop the rest; leave a sealed file's inline copy beside its object.
func TestATurnPastThePayloadBoundIsAppliedInOneRequest(t *testing.T) {
	t.Parallel()
	log, seals := &harnessLog{}, &harnessSeals{}
	c := capturedOf(9, executorkeep.HarnessFileMaxBytes)
	small := capturedOf(12, 10).Changes[9:]
	c.Changes = append(c.Changes, small...)
	var total int64
	for _, f := range c.Changes {
		total += f.Size
	}
	if total <= 8<<20 {
		t.Fatalf("the case's turn is %d bytes, not past 8 MiB", total)
	}
	left, err := writesOver(log, seals, true).ApplyMemory(t.Context(), c)
	if err != nil {
		t.Fatalf("ApplyMemory: %v", err)
	}
	if len(log.turns) != 1 {
		t.Fatalf("the turn went as %d requests, want one", len(log.turns))
	}
	if !left.Empty() {
		t.Errorf("the apply left %+v out for the request's size", left)
	}
	if log.weights[0] > harnessRequestBytes {
		t.Errorf("the request weighs %d, past the %d it may", log.weights[0], harnessRequestBytes)
	}
	inline, objects := 0, 0
	for _, f := range log.turns[0].Files {
		switch {
		case f.Captured != nil && f.Object != nil:
			t.Errorf("%s rides inline and as an object", f.Path)
		case f.Captured != nil:
			inline++
		case f.Object != nil:
			objects++
		}
	}
	if inline != 3 || objects != 9 || len(seals.sealed) != 9 {
		t.Errorf("the request carries %d inline and %d objects of %d sealed, want the three small inline and "+
			"the nine large sealed", inline, objects, len(seals.sealed))
	}
}

// FILES EACH SMALL ENOUGH TO INLINE ARE SEALED PAST THE REQUEST'S BUDGET: a
// hundred files at the inline bound, past eight MiB together, go as one
// request within harnessRequestBytes, the smallest inline until the budget
// is spent and the rest sealed, none left out.
//
// Mutation: inline every file the per-file bound admits, and the request
// passes the budget.
func TestInlineFilesPastTheRequestBudgetAreSealed(t *testing.T) {
	t.Parallel()
	log, seals := &harnessLog{}, &harnessSeals{}
	c := capturedOf(100, executordomain.HarnessInlineMaxBytes)
	left, err := writesOver(log, seals, true).ApplyMemory(t.Context(), c)
	if err != nil {
		t.Fatalf("ApplyMemory: %v", err)
	}
	if len(log.turns) != 1 || !left.Empty() {
		t.Fatalf("the turn went as %d requests leaving %+v out, want one leaving nothing", len(log.turns), left)
	}
	if log.weights[0] > harnessRequestBytes || len(seals.sealed) == 0 || len(seals.sealed) == 100 {
		t.Errorf("the request weighs %d of %d with %d of 100 sealed, want it within the budget, "+
			"some inline and the rest sealed", log.weights[0], harnessRequestBytes, len(seals.sealed))
	}
}

// AN APPLY AN OLDER DATA NODE REFUSES IS NAMED, NEVER DROPPED SILENTLY: a
// router answering the wire rule's refusal (an older build mid-roll that does
// not know the request's keys) leaves every file named LeftUnapplied beside
// what the take already left out; so does a fleet whose readers are below
// the harness records' version, which no apply is sent to.
//
// Mutations, each red: return the refusal as an error; answer nothing left
// out; send the apply past a reader below the version.
func TestAnApplyAnOlderNodeRefusesIsNamedUnapplied(t *testing.T) {
	t.Parallel()
	refused := &harnessLog{err: &estate.ErrUnknownKeys{Op: "executor.apply_harness_turn",
		Keys: []string{"args.Turn.Files[].Base"}}}
	c := capturedOf(2, 10)
	c.LeftOut.Add("big.md", executorkeep.LeftTooLarge)
	for name, w := range map[string]harnessMemoryWrites{
		"refused by a data node":    writesOver(refused, &harnessSeals{}, true),
		"readers below the version": writesOver(&harnessLog{}, &harnessSeals{}, false),
	} {
		left, err := w.ApplyMemory(t.Context(), c)
		if err != nil {
			t.Fatalf("%s: ApplyMemory = %v, want the files named", name, err)
		}
		want := map[string]executorkeep.LeftOutReason{"big.md": executorkeep.LeftTooLarge,
			c.Changes[0].Path: executorkeep.LeftUnapplied, c.Changes[1].Path: executorkeep.LeftUnapplied}
		if len(left.Files) != len(want) {
			t.Errorf("%s: left out %+v, want %v", name, left.Files, want)
		}
		for _, f := range left.Files {
			if want[f.Path] != f.Why {
				t.Errorf("%s: %s left out as %q, want %q", name, f.Path, f.Why, want[f.Path])
			}
		}
	}
	if len(refused.turns) != 1 {
		t.Errorf("the refused apply was sent %d times, want once", len(refused.turns))
	}
}

// A READERS GATE THAT COULD NOT BE READ IS ITS OWN ANSWER, NEVER "BELOW": a
// take whose gate could not tell what the log's readers read is sent nowhere
// and waits for nothing, every file named readers_unknown beside what the
// take left out, which a person tells apart from an older node's refusal.
//
// Mutation: read an unknown gate as below, or send the apply, and this goes
// red.
func TestAnUnreadReadersGateNamesItsFilesUnknown(t *testing.T) {
	t.Parallel()
	log := &harnessLog{}
	c := capturedOf(1, 10)
	c.LeftOut.Add("big.md", executorkeep.LeftTooLarge)
	left, err := writesWith(log, &harnessSeals{}, harnessReaders{unread: "node n3 has not said"}).
		ApplyMemory(t.Context(), c)
	if err != nil {
		t.Fatalf("ApplyMemory: %v", err)
	}
	want := []executorkeep.LeftOut{{Path: c.Changes[0].Path, Why: executorkeep.LeftReadersUnknown},
		{Path: "big.md", Why: executorkeep.LeftTooLarge}}
	if !slices.Equal(left.Files, want) || len(log.turns) != 0 {
		t.Errorf("an unread gate left %+v out and sent %d applies, want %v and none", left.Files,
			len(log.turns), want)
	}
}

// harnessReads answers every read of a set with files.
type harnessReads struct{ files []executordomain.HarnessFile }

func (r harnessReads) HarnessSet(_ context.Context, handle, harness string,
	_ statelog.Freshness) (executordomain.HarnessRead, error) {
	return executordomain.HarnessRead{Set: executordomain.HarnessSet{Handle: handle, Harness: harness,
		Files: r.files}, Complete: true}, nil
}

// A LAUNCH HANDS ITS BOX EACH STORED FILE WITH ITS EXECUTABLE BIT, so a skill's
// script runs on whichever node the seat's next turn does. Mutation: leave the
// bit off the file handed over.
func TestALaunchHandsItsBoxEachFilesExecutableBit(t *testing.T) {
	t.Parallel()
	mem, err := readMemory(t.Context(), harnessReads{files: []executordomain.HarnessFile{
		{Path: "skills/deploy/SKILL.md", Inline: true, Content: "a"},
		{Path: "skills/deploy/run.sh", Inline: true, Content: "b", Executable: true},
	}}, &harnessSeals{}, "swe", "hermes")
	if err != nil {
		t.Fatal(err)
	}
	want := []sandbox.HarnessMemoryFile{{Path: "skills/deploy/SKILL.md", Content: "a"},
		{Path: "skills/deploy/run.sh", Content: "b", Executable: true}}
	if !slices.Equal(mem.Files, want) {
		t.Errorf("the box is handed %+v, want %+v", mem.Files, want)
	}
}

// A PLACE GOES ONLY WHERE EVERY READER READS ONE, AND ITS FILES GO REGARDLESS:
// with every log reader past the place's version the take's place rides its
// apply; with one between the files' version and the place's, the files apply
// and the place is dropped, never held. Mutations, each red: send the place
// past a reader below it; hold the files behind the place's gate.
func TestAPlaceGoesOnlyWhereEveryReaderReadsOne(t *testing.T) {
	t.Parallel()
	placed := map[string]string{".claude/projects/crewlet/memory": "notes"}
	for name, tc := range map[string]struct {
		places bool
		want   map[string]string
	}{"every reader reads a place": {true, placed}, "a reader below the place's version": {false, nil}} {
		log := &harnessLog{}
		c := capturedOf(1, 10)
		c.Placed = placed
		left, err := writesWith(log, &harnessSeals{}, harnessReaders{reads: true, places: tc.places}).
			ApplyMemory(t.Context(), c)
		if err != nil || !left.Empty() || len(log.turns) != 1 || len(log.turns[0].Files) != 1 ||
			!maps.Equal(log.turns[0].Placed, tc.want) {
			t.Errorf("%s: applied %+v leaving %+v (%v), want the file with places %v", name, log.turns, left,
				err, tc.want)
		}
	}
}
