package engine

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
)

// harnessLog answers every apply with err and outcome, keeping each turn it was
// handed, the operation it was handed under and its encoded weight.
type harnessLog struct {
	err     error
	refuse  error // answers every turn that changes a file
	seats   map[string]error
	before  func(executordomain.HarnessTurn)
	within  func(context.Context)
	outcome statelog.Outcome
	yielded bool                                   // answers every turn that yields to another as yielding
	landed  *executorkeep.LeftOuts                 // what the turn yielded to left out
	judge   func(executordomain.HarnessTurn) error // refuses a turn, or nil
	turns   []executordomain.HarnessTurn
	ops     []string
	weights []int
}

func (l *harnessLog) ApplyHarnessTurn(ctx context.Context, call executordomain.Call,
	t executordomain.HarnessTurn) (executordomain.HarnessResult, error) {
	raw, err := json.Marshal(t)
	if err != nil {
		return executordomain.HarnessResult{}, err
	}
	if l.within != nil {
		l.within(ctx)
	}
	if l.before != nil {
		l.before(t)
	}
	l.turns, l.ops, l.weights = append(l.turns, t), append(l.ops, call.OpID), append(l.weights, len(raw))
	res := executordomain.HarnessResult{LeftOut: t.LeftOut, Yielded: l.yielded && t.Unless != ""}
	res.Outcome = l.outcome
	if res.Yielded && l.landed != nil {
		res.LeftOut = *l.landed
	}
	if l.judge != nil {
		if err := l.judge(t); err != nil {
			return res, err
		}
	}
	switch {
	case l.refuse != nil && len(t.Files) > 0:
		return res, l.refuse
	case l.seats[t.Handle] != nil:
		return res, l.seats[t.Handle]
	}
	return res, l.err
}

// harnessSeals seals every file it is handed, by path, a store by what it
// read of it, or refuses each with refuse.
type harnessSeals struct {
	sealed []string
	stores map[string]string
	refuse error
	lost   error            // answers every store opened
	silent string           // the path of a store that does not answer
	unheld bool             // holds no object it is asked for
	now    func() time.Time // mints a store's key, at random where nil
}

func (s *harnessSeals) PutHarnessStore(_ context.Context, _, _, path string, r io.Reader, size int64,
	_ string) (executorkeep.SealedObject, error) {
	if s.refuse != nil {
		return executorkeep.SealedObject{}, s.refuse
	}
	raw, err := io.ReadAll(r)
	if s.stores == nil {
		s.stores = map[string]string{}
	}
	s.stores[path] = string(raw)
	key := objstore.KeyAt(time.Now())
	if s.now != nil {
		key = objstore.KeyAt(s.now())
	}
	return executorkeep.SealedObject{Object: objstore.Object{Key: key, Size: size},
		ContentKey: "k1"}, err
}

func (s *harnessSeals) OpenHarnessStore(_ context.Context, f executordomain.HarnessFile) (io.ReadCloser, error) {
	if s.lost != nil {
		return nil, s.lost
	}
	if f.Path == s.silent {
		return nil, errors.New("the object store does not answer")
	}
	return io.NopCloser(strings.NewReader("the store at " + f.Path)), nil
}

func (s *harnessSeals) PutHarnessFile(_ context.Context, _, _, path, content string) (executorkeep.SealedObject, error) {
	if s.refuse != nil {
		return executorkeep.SealedObject{}, s.refuse
	}
	s.sealed = append(s.sealed, path)
	return executorkeep.SealedObject{Object: objstore.Object{Key: objstore.Key(uuid.New()),
		Size: int64(len(content))}, ContentKey: "k1"}, nil
}

func (*harnessSeals) HarnessFileSealed(size int64) (string, int64) { return "k1", size }

func (s *harnessSeals) HoldsHarnessObject(context.Context, objstore.Key) (bool, error) {
	return !s.unheld, nil
}

func (s *harnessSeals) OpenHarnessFile(context.Context, executordomain.HarnessFile) (string, error) {
	return "", nil
}

// capturedOf is a capture of n files of size bytes each.
func capturedOf(n, size int) sandbox.MemoryCapture {
	c := sandbox.MemoryCapture{Handle: "swe", Harness: "claude-code",
		Provenance: executorkeep.TurnProvenance{Turn: "t1"}, State: executorkeep.TakeFinal}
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
	answer := harnessReaders{reads: true}
	if !readers {
		answer = harnessReaders{below: "node n2 does not read HarnessFiles.Put.Executable"}
	}
	return writesWith(log, seals, answer)
}

// writesWith is harness memory writes over log and seals whose readers gate
// answers readers.
func writesWith(log *harnessLog, seals *harnessSeals, readers harnessReaders) harnessMemoryWrites {
	return harnessMemoryWrites{log: log,
		objects: func() (harnessObjects, error) { return seals, nil },
		readers: func(context.Context, bool) harnessReaders { return readers }}
}

// A TURN PAST THE QUEUE'S PAYLOAD BOUND IS APPLIED IN ONE REQUEST: nine
// files at the per-file bound and four small ones, past eight MiB in all, go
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
	script := "echo deployed"
	c.Changes = append(c.Changes, executorkeep.FileChange{Path: "skills/deploy/run.sh", Kind: executorkeep.FileSkill,
		Format: executorkeep.WholeFile.Name(), Digest: executorkeep.FileDigest(script), Size: int64(len(script)),
		Captured: &script})
	c.Beside = map[string]string{"skills/deploy/SKILL.md": executorkeep.FileDigest("page")}
	left, as, _ := writesOver(log, seals, true).ApplyMemory(t.Context(), c)
	if as != executorkeep.TakeFinal {
		t.Fatalf("the apply was not taken, leaving %+v out", left)
	}
	if len(log.turns) != 1 {
		t.Fatalf("the turn went as %d requests, want one", len(log.turns))
	}
	if !maps.Equal(log.turns[0].Beside, c.Beside) {
		t.Errorf("the request names %v beside its changes, want %v", log.turns[0].Beside, c.Beside)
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
	if inline != 4 || objects != 9 || len(seals.sealed) != 9 {
		t.Errorf("the request carries %d inline and %d objects of %d sealed, want the four small inline and "+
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
	left, as, _ := writesOver(log, seals, true).ApplyMemory(t.Context(), c)
	if as != executorkeep.TakeFinal {
		t.Fatalf("the apply was not taken, leaving %+v out", left)
	}
	if len(log.turns) != 1 || !left.Empty() {
		t.Fatalf("the turn went as %d requests leaving %+v out, want one leaving nothing", len(log.turns), left)
	}
	if log.weights[0] > harnessRequestBytes || len(seals.sealed) == 0 || len(seals.sealed) == 100 {
		t.Errorf("the request weighs %d of %d with %d of 100 sealed, want it within the budget, "+
			"some inline and the rest sealed", log.weights[0], harnessRequestBytes, len(seals.sealed))
	}
}

// AN APPLY NOBODY TOOK IS NAMED, NEVER DROPPED SILENTLY: a router answering
// the wire rule's refusal (an older build mid-roll that does not know the
// request's keys), any other failure, or an outcome nobody can say leaves every
// file named LeftUnapplied beside what the take already left out; so does a
// fleet whose readers are below the harness records' version, which no apply is
// sent to.
//
// Mutations, each red: answer nothing left out, or taken, at any of them; send
// the apply past a reader below the version.
func TestAnApplyNobodyTookIsNamedUnapplied(t *testing.T) {
	t.Parallel()
	refused := &harnessLog{err: &estate.ErrUnknownKeys{Op: "executor.apply_harness_turn",
		Keys: []string{"args.Turn.Files[].Base"}}}
	c := capturedOf(2, 10)
	c.LeftOut.Add("big.md", executorkeep.LeftTooLarge)
	for name, w := range map[string]harnessMemoryWrites{
		"refused by a data node":    writesOver(refused, &harnessSeals{}, true),
		"readers below the version": writesOver(&harnessLog{}, &harnessSeals{}, false),
		"failed":                    writesOver(&harnessLog{err: errors.New("no data node answered")}, &harnessSeals{}, true),
		"of no known outcome": writesOver(&harnessLog{outcome: statelog.OutcomeUnknown}, &harnessSeals{},
			true),
	} {
		left, as, _ := w.ApplyMemory(t.Context(), c)
		if as != "" {
			t.Errorf("%s: the apply reads as taken", name)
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

// A READERS GATE THAT COULD NOT BE READ APPLIES NOTHING: a take whose gate could
// not tell what the log's readers read is sent nowhere, every file named
// unapplied beside what the take left out, as where a reader is below.
//
// Mutation: send the apply where the gate is not read.
func TestATakeWhoseReadersAreUnreadIsAppliedNowhere(t *testing.T) {
	t.Parallel()
	log := &harnessLog{}
	c := capturedOf(1, 10)
	c.LeftOut.Add("big.md", executorkeep.LeftTooLarge)
	left, as, _ := writesWith(log, &harnessSeals{}, harnessReaders{unread: "node n3 has not said"}).
		ApplyMemory(t.Context(), c)
	if as != "" {
		t.Error("an apply sent nowhere reads as taken")
	}
	want := []executorkeep.LeftOut{{Path: c.Changes[0].Path, Why: executorkeep.LeftUnapplied},
		{Path: "big.md", Why: executorkeep.LeftTooLarge}}
	if !slices.Equal(left.Files, want) || len(log.turns) != 0 {
		t.Errorf("an unread gate left %+v out and sent %d applies, want %v and none", left.Files,
			len(log.turns), want)
	}
}

// EVERY READ OF ONE BOX APPLIES UNDER ONE OPERATION, whatever its scrub left of
// a file, and a read that could keep nothing under another; a job read past the
// operation ledger's horizon applies under the instant the first such read
// recorded, though that read's apply was never made.
//
// Mutations, each red: mint an id per apply; put the content in it; drop the
// state from it; answer the instant of the read without recording it.
func TestEveryReadOfABoxAppliesUnderOneOperation(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
	log, rig := &harnessLog{}, newRebaseRig(t)
	w := writesOver(log, &harnessSeals{}, true)
	w.rebases = func() rebaseStore { return rig.store }
	minted := func(after time.Duration) time.Time {
		t.Helper()
		w.now = func() time.Time { return started.Add(after) }
		at, err := w.MintedAt(t.Context(), "t1", "launch-1", started)
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	apply := func(at time.Time, size int, state executorkeep.TakeState) {
		c := capturedOf(1, size)
		c.Launch, c.State, c.MintedAt = "launch-1", state, at
		w.ApplyMemory(t.Context(), c)
	}
	const day = 24 * time.Hour
	apply(minted(0), 10, executorkeep.TakeUntaken)
	apply(minted(time.Minute), 10, executorkeep.TakeFinal)
	apply(minted(20*day), 20, executorkeep.TakeFinal)
	if got := log.ops; got[0] == got[1] || got[1] != got[2] {
		t.Errorf("a read that took nothing, then two that took the box, applied under %v, want one id for the two", got)
	}
	lost := minted(31 * day) // the read that crashed before its apply
	if again := minted(32 * day); !lost.Equal(started.Add(31*day)) || !again.Equal(lost) {
		t.Errorf("two reads past the horizon mint at %s and %s, want the first's instant for both", lost, again)
	}
}

// A TAKE THAT IS NOT THE JOB'S FINAL ONE YIELDS TO IT: its apply names the
// operation the final take applies under, and where that had landed the job
// reads as taken by it. The final take yields to nothing, a place it left
// untaken or not: the take's state says which it is, never why a file was left.
//
// Mutations, each red: name no operation to yield to; read a yielded apply as
// the take's own; let a place named untaken decide instead of the state.
func TestATakeThatIsNotFinalYieldsToTheFinalOne(t *testing.T) {
	t.Parallel()
	for state, want := range map[executorkeep.TakeState]executorkeep.TakeState{
		executorkeep.TakeFinal: executorkeep.TakeFinal, executorkeep.TakeUntaken: executorkeep.TakeFinal,
		executorkeep.TakeUnbased: executorkeep.TakeFinal, executorkeep.TakeStillRunning: executorkeep.TakeFinal} {
		log := &harnessLog{yielded: true}
		w := writesOver(log, &harnessSeals{}, true)
		c := capturedOf(1, 10)
		c.Launch, c.MintedAt = "launch-1", time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
		c.LeftOut.Add("memory/behind", executorkeep.LeftUntaken)
		w.ApplyMemory(t.Context(), c)
		c.State = state
		if _, as, _ := w.ApplyMemory(t.Context(), c); as != want {
			t.Errorf("a %s take beside a final one on the log reads as %q, want %q", state, as, want)
		}
		unless := log.ops[0]
		if state == executorkeep.TakeFinal {
			unless = ""
		}
		if got := log.turns[1].Unless; got != unless {
			t.Errorf("a %s take yields to %q, want %q", state, got, unless)
		}
	}
}

// harnessReads answers every read of a set with files.
type harnessReads struct{ files []executordomain.HarnessFile }

func (harnessReads) HarnessInstants(context.Context, string, string, statelog.Freshness) (
	executordomain.HarnessInstants, error) {
	return executordomain.HarnessInstants{}, errors.New("no launch asks when nothing waits")
}

func (r harnessReads) HarnessSet(_ context.Context, handle, harness string,
	_ statelog.Freshness) (executordomain.HarnessRead, error) {
	return executordomain.HarnessRead{Set: executordomain.HarnessSet{Handle: handle, Harness: harness,
		Files: r.files}, Complete: true}, nil
}

// A LAUNCH HANDS ITS BOX EACH STORED FILE WITH ITS EXECUTABLE BIT, so a skill's
// script runs on whichever node the seat's next turn does, AND WITH WHEN THE SEAT
// LAST WROTE IT, so a note is as old there as it is. Mutations, each red: leave
// the bit, or the time, off the file handed over.
func TestALaunchHandsItsBoxEachFilesExecutableBitAndAge(t *testing.T) {
	t.Parallel()
	old, newer := time.Date(2026, 9, 1, 8, 0, 5, 0, time.UTC), time.Date(2026, 12, 1, 8, 0, 5, 0, time.UTC)
	mem, err := harnessLaying{}.memory(t.Context(), harnessReads{files: []executordomain.HarnessFile{
		{Path: "skills/deploy/SKILL.md", Inline: true, Content: "a", WrittenAt: old},
		{Path: "skills/deploy/run.sh", Inline: true, Content: "b", Executable: true, WrittenAt: newer},
	}}, &harnessSeals{}, "swe", "hermes", memoryWork{})
	if err != nil {
		t.Fatal(err)
	}
	want := []sandbox.HarnessMemoryFile{{Path: "skills/deploy/SKILL.md", Content: "a", WrittenAt: old},
		{Path: "skills/deploy/run.sh", Content: "b", Executable: true, WrittenAt: newer}}
	if !slices.Equal(mem.Files, want) {
		t.Errorf("the box is handed %+v, want %+v", mem.Files, want)
	}
}

// A TAKE'S STORE IS SEALED FROM WHERE THE TAKE HELD IT, whatever its size, and
// its change names the object; one that cannot be sealed is named with its
// size and handed on as no change, which would read as its removal. A store
// the run removed is handed on as it is.
//
// Mutations, each red: send a store with no object, leave a failed one in the
// apply, drop its size, or seal a removal.
func TestATakesStoreIsSealedOrNamedWithItsSize(t *testing.T) {
	t.Parallel()
	const at, content = "db/state.sqlite", "a store's bytes"
	store := executorkeep.FileChange{Path: at, Kind: executorkeep.FileMemory, Format: executorkeep.WholeFile.Name(),
		Digest: executorkeep.FileDigest(content), Size: int64(len(content)), Binary: true}
	gone := executorkeep.FileChange{Path: "db/old.sqlite", Kind: executorkeep.FileMemory, Binary: true,
		Format: executorkeep.WholeFile.Name(), Base: &executorkeep.FileBase{Digest: store.Digest}}
	c := sandbox.MemoryCapture{Handle: "swe", Harness: "codex", State: executorkeep.TakeFinal,
		Changes: []executorkeep.FileChange{store, gone},
		Stores: map[string]*sandbox.HarnessStore{at: {Size: store.Size, Digest: store.Digest,
			Open: func(context.Context) (io.ReadCloser, error) {
				return io.NopCloser(strings.NewReader(content)), nil
			}}}}
	for name, refuse := range map[string]error{"sealed": nil, "refused": errors.New("the object store is full")} {
		log, seals := &harnessLog{}, &harnessSeals{refuse: refuse}
		left, as, _ := writesOver(log, seals, true).ApplyMemory(t.Context(), c)
		if as != executorkeep.TakeFinal || len(log.turns) != 1 {
			t.Fatalf("%s: the apply was taken as %q with %d turns", name, as, len(log.turns))
		}
		files := log.turns[0].Files
		if last := files[len(files)-1]; last.Path != gone.Path || !last.Removed() {
			t.Errorf("%s: the removed store was handed on as %+v", name, last)
		}
		want := []executorkeep.LeftOut{{Path: at, Why: executorkeep.LeftNoRoom, Size: store.Size}}
		switch {
		case refuse == nil && (len(files) != 2 || files[0].Object == nil || seals.stores[at] != content || !left.Empty()):
			t.Errorf("the store was handed on as %+v, sealed as %q, with %+v left out", files, seals.stores[at], left)
		case refuse != nil && (len(files) != 1 || !slices.Equal(left.Files, want)):
			t.Errorf("a store not sealed was handed on in %+v with %+v left out, want %+v", files, left.Files, want)
		}
	}
}

// A TEXT NO OBJECT TOOK LEAVES THE WHOLE TAKE UNAPPLIED, to be tried again whole,
// never the rest applied without it. Mutation: leave that file out and apply.
func TestATextNoObjectTookIsTriedAgainWhole(t *testing.T) {
	t.Parallel()
	log := &harnessLog{}
	c := capturedOf(2, 10)
	big := strings.Repeat("p", executordomain.HarnessInlineMaxBytes+1)
	c.Changes[0].Captured, c.Changes[0].Size = &big, int64(len(big))
	left, as, _ := writesOver(log, &harnessSeals{refuse: errors.New("the object store is full")}, true).
		ApplyMemory(t.Context(), c)
	if as != "" || len(log.turns) != 0 || len(left.Files) != 2 {
		t.Errorf("the take came to %+v, taken as %q in %d applies, want both files unapplied and none", left, as,
			len(log.turns))
	}
}

// A SKILL'S FILE NO OBJECT TOOK IS NAMED BESIDE THE REST BY THE COPY ITS BOX WAS
// GIVEN, so the apply does not read the stored one as another's change; where
// it was the skill's one change, nothing is named beside. Mutations, each red:
// hand the take's own naming on; drop the dropped file's base.
func TestASkillsFileNoObjectTookIsNamedByItsBase(t *testing.T) {
	t.Parallel()
	const page, script = "skills/deploy/SKILL.md", "skills/deploy/run.sh"
	changed := func(path, content string) executorkeep.FileChange {
		return executorkeep.FileChange{Path: path, Kind: executorkeep.FileSkill, Format: executorkeep.WholeFile.Name(),
			Binary: path == page,
			Base:   &executorkeep.FileBase{Digest: executorkeep.FileDigest("was " + path)},
			Digest: executorkeep.FileDigest(content), Size: int64(len(content)), Captured: &content}
	}
	ref := map[string]string{"skills/deploy/ref.md": executorkeep.FileDigest("ref")}
	for name, c := range map[string]struct {
		changes []executorkeep.FileChange
		want    map[string]string
	}{
		"beside a change carried": {[]executorkeep.FileChange{changed(page, "p"), changed(script, "s")},
			map[string]string{"skills/deploy/ref.md": ref["skills/deploy/ref.md"],
				page: executorkeep.FileDigest("was " + page)}},
		"alone": {[]executorkeep.FileChange{changed(page, "p")}, nil},
	} {
		log := &harnessLog{}
		w := writesOver(log, &harnessSeals{}, true)
		w.objects = func() (harnessObjects, error) { return nil, errors.New("no object store") }
		left, as, _ := w.ApplyMemory(t.Context(), sandbox.MemoryCapture{Handle: "swe", Harness: "qwen-code",
			Provenance: executorkeep.TurnProvenance{Turn: "t1"}, Changes: c.changes, Beside: ref,
			State: executorkeep.TakeFinal})
		if as != executorkeep.TakeFinal || len(log.turns) != 1 || !slices.Equal(left.Files,
			[]executorkeep.LeftOut{{Path: page, Why: executorkeep.LeftNoRoom, Size: 1}}) {
			t.Fatalf("%s: the apply came to %+v, taken as %q, with %d turns", name, left, as, len(log.turns))
		}
		if got := log.turns[0].Beside; !maps.Equal(got, c.want) || (got == nil) != (c.want == nil) {
			t.Errorf("%s: the request names %v beside its changes, want %v", name, got, c.want)
		}
	}
}

// A LAUNCH HANDS ITS BOX A STORE TO STREAM, never its bytes as text. Mutation:
// open it as a text file.
func TestALaunchHandsItsBoxAStoreToStream(t *testing.T) {
	t.Parallel()
	mem, err := harnessLaying{}.memory(t.Context(), harnessReads{files: []executordomain.HarnessFile{
		{Path: "db/state.sqlite", Binary: true, Size: 30, Digest: "d"}}}, &harnessSeals{}, "swe", "codex", memoryWork{})
	if err != nil || len(mem.Files) != 1 || mem.Files[0].Store == nil {
		t.Fatalf("the box is handed %+v, %v, want one store", mem, err)
	}
	f := mem.Files[0]
	body, err := f.Store.Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(body)
	if string(raw) != "the store at db/state.sqlite" || f.Store.Size != 30 || f.Store.Digest != "d" || f.Content != "" {
		t.Errorf("the store handed over is %+v reading %q", f, raw)
	}
}

// A STORE ONE RUN'S TAKE KEEPS REACHES THE SEAT'S NEXT BOX BYTE FOR BYTE, over
// a booted node's own log, object store and keyring: taken in the take's room,
// sealed, applied, read back by the next launch and streamed into its box by
// the runner that launches there. The take's copy is gone before the launch
// reads, so nothing but the object can have carried it.
//
// AND A TEXT THAT BOX LOSES TO ANOTHER RUN'S IS KEPT WITHOUT A SECRET, one its job
// was handed or one told by its shape: read from its row, which a person is shown.
//
// Mutations, each red: seal the store under another path; hand the launch the
// store as text; apply the change without its store; leave the kept copy out of
// the box; take the box's files without what its job was handed.
func TestAStoreReachesTheSeatsNextBoxByteForByte(t *testing.T) {
	t.Parallel()
	e := bootDirectoryNode(t, nil)
	const seat, path = "ceo", ".claude/projects/crewlet/memory/state.sqlite"
	content := make([]byte, 3*secrets.StreamChunkBytes+17)
	for i := range content {
		content[i] = byte(i * 31 >> 3)
	}
	first := sandbox.NewFakeRunner(executor.ClaudeCodeName)
	first.Memory = func(ctx context.Context, _ sandbox.Sandbox, room sandbox.MemoryRoom) sandbox.MemoryTake {
		at, err := room(ctx)
		file := filepath.Join(at.Dir, "kept")
		if err = errors.Join(err, os.WriteFile(file, content, 0o600)); err != nil {
			t.Errorf("keeping the store in the take's room: %v", err)
		}
		digest := executorkeep.FileDigest(string(content))
		return sandbox.MemoryTake{Harness: executor.ClaudeCodeName,
			Changes: []executorkeep.FileChange{{Path: path, Kind: executorkeep.FileMemory, Binary: true,
				Format: executorkeep.WholeFile.Name(), Digest: digest, Size: int64(len(content))}},
			Stores: map[string]*sandbox.HarnessStore{path: {Size: int64(len(content)), Digest: digest,
				Open: func(context.Context) (io.ReadCloser, error) { return os.Open(file) }}}}
	}
	room := t.TempDir()
	take, err := first.TakeMemory(t.Context(), nil, nil, func(context.Context) (sandbox.SessionSpool, error) {
		return sandbox.SessionSpool{Dir: room}, nil
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "every node to say it reads a seat's harness files", func() bool {
		return e.executorMediaRead(t.Context()).harness.reads
	})
	left, as, _ := harnessMemoryOf(e).ApplyMemory(t.Context(), sandbox.MemoryCapture{Handle: seat,
		Harness: take.Harness, Provenance: executorkeep.TurnProvenance{Turn: uuid.NewString()},
		Changes: take.Changes, Stores: take.Stores, Launch: "launch-1", State: executorkeep.TakeFinal,
		MintedAt: time.Now()})
	if as != executorkeep.TakeFinal || !left.Empty() {
		t.Fatalf("the apply was taken as %q and left out %+v, want it whole", as, left.Files)
	}
	if err = os.RemoveAll(room); err != nil {
		t.Fatal(err)
	}

	mem := e.launchMemory(t.Context(), seat, executor.ClaudeCodeName, memoryWork{})
	if mem == nil || len(mem.Files) != 1 || mem.Files[0].Store == nil || mem.Files[0].Content != "" {
		t.Fatalf("the next launch is handed %+v, want the one store to stream", mem)
	}
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	box, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { box.Close(context.WithoutCancel(t.Context())) })
	next := executor.NewClaudeCode()
	paths := executor.PathsFor(box)
	// THE HARNESS ITSELF is a stand-in that ends at once: the restore is done
	// before the job starts.
	if err = box.WriteFile(t.Context(), paths.BinDir()+"/claude", []byte("#!/bin/sh\nexit 0\n")); err != nil {
		t.Fatal(err)
	}
	if res, err := box.Exec(t.Context(), "chmod 700 '"+paths.BinDir()+"/claude'", sandbox.ExecOptions{}); err != nil ||
		res.ExitCode != 0 {
		t.Fatalf("making the stand-in executable: %+v, %v", res, err)
	}
	handle, err := next.Start(t.Context(), box, sandbox.RunRequest{Brief: "go on", Memory: mem,
		MemorySetup: sandbox.MemorySetup{Made: true}})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	eventually(t, "the stand-in's job to end", func() bool {
		state, err := next.Poll(t.Context(), box, handle)
		return err == nil && state.Over()
	})
	got, err := os.ReadFile(filepath.Join(paths.Home, path))
	if err != nil || !bytes.Equal(got, content) {
		t.Errorf("the next box holds %d bytes of the store (%v), want the %d taken", len(got), err, len(content))
	}

	const note, handed = ".claude/projects/crewlet/memory/release.md", "made-up-handed-value-0123456789"
	theirs, shaped := "the first's\n", "gh"+"p_"+strings.Repeat("aB3dE6", 6)
	apply := func(launch string, take sandbox.MemoryTake) {
		t.Helper()
		left, as, _ := harnessMemoryOf(e).ApplyMemory(t.Context(), sandbox.MemoryCapture{Handle: seat,
			Harness: executor.ClaudeCodeName, Provenance: executorkeep.TurnProvenance{Turn: uuid.NewString()},
			Changes: take.Changes, LeftOut: take.LeftOut, Beside: take.Beside, Launch: launch,
			State: executorkeep.TakeFinal, MintedAt: time.Now()})
		if as != executorkeep.TakeFinal {
			t.Fatalf("%s was taken as %q and left out %+v", launch, as, left.Files)
		}
	}
	apply("launch-2", sandbox.MemoryTake{Changes: []executorkeep.FileChange{{Path: note,
		Kind: executorkeep.FileMemory, Format: executorkeep.WholeFile.Name(),
		Digest: executorkeep.FileDigest(theirs), Size: int64(len(theirs)), Captured: &theirs}}})
	if err = os.WriteFile(filepath.Join(paths.Home, note),
		[]byte("the second's\nhanded "+handed+"\nshaped "+shaped+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if take, err = next.TakeMemory(t.Context(), box, []string{handed}, nil, true); err != nil {
		t.Fatalf("the take of the next box: %v", err)
	}
	apply("launch-3", take)
	var kept []string
	if err = e.backends.Store.Replicated().Read(t.Context(), func(tx *sql.Tx) error {
		kept = nil
		rows, err := tx.QueryContext(t.Context(), "SELECT content FROM executor_harness_unmerged WHERE path = ?", note)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var text string
			if err = rows.Scan(&text); err != nil {
				return err
			}
			kept = append(kept, text)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if len(kept) != 1 || !strings.HasPrefix(kept[0], "the second's\nhanded [REDACTED") ||
		strings.Contains(kept[0], handed) || strings.Contains(kept[0], shaped) {
		t.Errorf("the text kept to merge is %q; want the second run's, both secrets out", kept)
	}
}

// A STATE FILE NO OBJECT TOOK IS NAMED ONE on a take that comes to nothing, as
// any text's does, so nothing the run removed waits for it. Mutations, each red:
// name it by why the take was not made; apply the take without it.
func TestAStateFileNoObjectTookHoldsNothing(t *testing.T) {
	t.Parallel()
	const at = "projects/p/dream-baseline.json"
	big := strings.Repeat("s", executordomain.HarnessInlineMaxBytes+1)
	log := &harnessLog{}
	left, as, _ := writesOver(log, &harnessSeals{refuse: errors.New("the object store is full")}, true).ApplyMemory(
		t.Context(), sandbox.MemoryCapture{Handle: "swe", Harness: "qwen-code", State: executorkeep.TakeFinal,
			Changes: []executorkeep.FileChange{{
				Path: at, Kind: executorkeep.FileMemory, Format: executorkeep.WholeFile.Name(), StateFile: true,
				Digest: executorkeep.FileDigest(big), Size: int64(len(big)), Captured: &big}}})
	if want := []executorkeep.LeftOut{{Path: at, Why: executorkeep.LeftStateFile}}; as != "" || len(log.turns) != 0 ||
		!slices.Equal(left.Files, want) || left.HoldRemovals() {
		t.Errorf("the apply left out %+v (taken as %q in %d applies), want %+v unapplied and none", left.Files, as,
			len(log.turns), want)
	}
}
