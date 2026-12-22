package executordomain_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/statelog"
)

// late is ht as a capture that waited is applied.
func late(ht executordomain.HarnessTurn) executordomain.HarnessTurn {
	ht.Late = true
	return ht
}

// TWO TURNS THAT STARTED FROM ONE BASE AND APPLY LATE KEEP THE FIRST'S FILE: the
// second's copy of what both rewrote is named, never written over the first's
// nor joined with it, and the rest of what it changed is applied.
//
// Mutations, each red: write the later capture over the set; name the whole
// capture left out where one file of it is.
func TestALateTurnFromTheSameBaseLosesOnlyTheFileBothRewrote(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	applyTurn(t, w, turnOf(newTurnID(), memory("memory/a.md", nil, some("given"))))
	const second = "the second's own"
	applyTurn(t, w, late(turnOf(newTurnID(), memory("memory/a.md", some("given"), some("the first's")))))
	res := applyTurn(t, w, late(turnOf(newTurnID(), memory("memory/a.md", some("given"), some(second)),
		memory("memory/b.md", nil, some("B")))))

	want := []executorkeep.LeftOut{{Path: "memory/a.md", Why: executorkeep.LeftChangedMeanwhile, Size: int64(len(second))}}
	if left := oneLeftOut(t, n); !slices.Equal(res.LeftOut.Files, want) || !slices.Equal(left.Files, want) {
		t.Errorf("the second apply answered %+v left out and the set names %+v; want %+v", res.LeftOut, left, want)
	}
	set := harnessSet(t, n)
	if a, _ := fileIn(set, "memory/a.md"); a.Content != "the first's" {
		t.Errorf("the file both rewrote holds %q; want the first's", a.Content)
	}
	if b, _ := fileIn(set, "memory/b.md"); b.Content != "B" {
		t.Errorf("the second's other file holds %q; want it applied", b.Content)
	}
}

// AN ENTRY A PERSON DELETED STAYS GONE WHEN A TURN THAT REWROTE IT APPLIES LATE,
// a memory index's line and a skill's usage record alike, and one another turn
// changed meanwhile takes the late text. In order the deleted one comes back:
// the turn wrote it after.
//
// Mutations, each red: drop Late on its way to the merge; hold every apply to
// the late rule.
func TestALateApplyBringsBackNoEntryAPersonDeleted(t *testing.T) {
	t.Parallel()
	lines := func(a, b string) *string {
		var out string
		for _, l := range [][2]string{{"a", a}, {"b", b}} {
			if l[1] != "" {
				out += "- [" + l[0] + "](" + l[0] + ".md) — " + l[1] + "\n"
			}
		}
		return &out
	}
	records := func(a, b string) *string {
		var out []string
		for _, r := range [][2]string{{"a", a}, {"b", b}} {
			if r[1] != "" {
				out = append(out, fmt.Sprintf("  %q: {\n    \"note\": %q\n  }", r[0], r[1]))
			}
		}
		return some("{\n" + strings.Join(out, ",\n") + "\n}")
	}
	for _, c := range []struct {
		path, key string
		format    executorkeep.Format
		of        func(a, b string) *string
	}{
		{"MEMORY.md", "a.md", executorkeep.ClaudeMemoryIndex, lines},
		{"usage.json", "a", executorkeep.HermesSkillUsage, records},
	} {
		for waited, want := range map[bool]*string{true: c.of("", "mine"), false: c.of("mine", "mine")} {
			t.Run(fmt.Sprintf("%s, late %v", c.format.Name(), waited), func(t *testing.T) {
				t.Parallel()
				n := newWriteNode(t, openExecutorLog(t), "node-a")
				objects, _ := sessionStore(t, "k1")
				w := harnessWriter(t, n, objects)
				given := c.of("given", "given")
				applyTurn(t, w, turnOf(newTurnID(), change(c.path, c.format, nil, given)))
				if _, err := w.RemoveHarnessEntry(t.Context(), personDelete(c.path, c.key), "ana", "claude-code",
					c.path, c.key); err != nil {
					t.Fatalf("the person's delete: %v", err)
				}
				applyTurn(t, w, turnOf(newTurnID(), change(c.path, c.format, given, c.of("given", "theirs"))))
				mine := turnOf(newTurnID(), change(c.path, c.format, given, c.of("mine", "mine")))
				mine.Late = waited
				applyTurn(t, w, mine)
				if f, _ := fileIn(harnessSet(t, n), c.path); f.Content != *want {
					t.Errorf("the file holds %q; want %q", f.Content, *want)
				}
			})
		}
	}
}

// A NEW SEAT OF A REMOVED ONE'S HANDLE IS GIVEN NONE OF ITS MEMORY: a late apply
// of a job that started before the removal is refused for good, judged by the
// operation it yields to where its own was minted again since, and writes
// nothing; a job started after the removal applies late as any other.
//
// Mutations, each red: judge no removal; judge the apply's own operation alone;
// refuse every late apply of a handle once removed.
func TestALateApplyIsRefusedOnceItsSeatWasRemoved(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	before, after := engineCall(), engineCall()
	before.OpID = statelog.NewOpID(time.Now().Add(-time.Minute), "executor")
	if _, err := n.writer.DeleteSeat(t.Context(), engineCall(), "ana"); err != nil {
		t.Fatalf("remove the seat: %v", err)
	}
	after.OpID = statelog.NewOpID(time.Now().Add(time.Minute), "executor")
	waited := late(turnOf(newTurnID(), memory("memory/a.md", nil, some("the old seat's"))))
	yields := waited
	yields.Unless = before.OpID
	for name, c := range map[string]struct {
		call executordomain.Call
		turn executordomain.HarnessTurn
	}{"its operation is older": {before, waited}, "the one it yields to is older": {after, yields}} {
		if res, err := w.ApplyHarnessTurn(t.Context(), c.call, c.turn); !errors.Is(err, executordomain.ErrSeatRemoved) {
			t.Errorf("%s than the removal: it answered (%+v, %v); want ErrSeatRemoved", name, res, err)
		}
	}
	if set := harnessSet(t, n); len(set.Files) != 0 {
		t.Fatalf("the new seat holds %+v of the removed one's", set.Files)
	}
	res, err := w.ApplyHarnessTurn(t.Context(), after, late(turnOf(newTurnID(), memory("memory/a.md", nil, some("its own")))))
	if f, _ := fileIn(harnessSet(t, n), "memory/a.md"); err != nil || !res.Recorded || f.Content != "its own" {
		t.Errorf("a job started since the removal answered (%+v, %v) and the set holds %q; want it applied", res, err,
			f.Content)
	}
}

// A RECORD NAMES NO OBJECT ITS COLLECTOR MAY ALREADY BE DELETING: an apply whose
// capture sealed a file longer than objstore.RecordWithin ago is refused stale
// and writes nothing, and at the bound it applies.
//
// Mutations, each red: judge no key's age; refuse at the bound.
func TestAnApplyNamingAnOldUploadIsRefused(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		age   time.Duration
		stale bool
	}{"an hour past the bound": {objstore.RecordWithin + time.Hour, true}, "at the bound": {objstore.RecordWithin, false}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			uploaded := func() time.Time { return writerClock.Add(-c.age) }
			store, err := objstore.NewStoreAt(memobj.NewAt(uploaded), uploaded)
			if err != nil {
				t.Fatal(err)
			}
			objects := over(t, store, "k1")
			big := strings.Repeat("m", executordomain.HarnessInlineMaxBytes+1)
			sealed, err := objects.PutHarnessFile(t.Context(), "ana", "claude-code", "memory/big.md", big)
			if err != nil {
				t.Fatalf("seal the captured file: %v", err)
			}
			f := memory("memory/big.md", nil, nil)
			f.Object, f.Digest, f.Size = &sealed, executorkeep.FileDigest(big), int64(len(big))
			res, err := harnessWriter(t, n, objects).ApplyHarnessTurn(t.Context(), engineCall(),
				late(turnOf(newTurnID(), f)))
			_, kept := fileIn(harnessSet(t, n), "memory/big.md")
			if errors.Is(err, executordomain.ErrUploadStale) != c.stale || (err == nil) == c.stale || kept == c.stale {
				t.Errorf("a file sealed %s ago answered (%+v, %v), kept %v; want it refused stale: %v", c.age, res, err,
					kept, c.stale)
			}
		})
	}
}

// A FULL QUEUE DROPPED AT ONCE STAYS READ FOR AS MANY TAKES AGAIN, and a set
// keeps no more: every end of [executorkeep.HarnessPendingMax] captures given up
// still stands after as many later takes that each left a file out, and the next
// one drops the oldest alone.
//
// Mutations, each red: keep only the queue's own count; keep one more than the
// bound; drop the newest.
func TestAFullQueueDroppedIsStillReadAfterAsManyTakes(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	var want []string // every take's turn, the newest first
	take := func(why executorkeep.LeftOutReason, state executorkeep.TakeState) {
		t.Helper()
		ht := turnOf(newTurnID())
		ht.LeftOut.Add("memory/a.md", why)
		call := engineCall()
		call.OpID = executordomain.HarnessApplyOpID(time.Now(), "ana", "claude-code", ht.Provenance.Turn, "launch-1",
			state)
		if state == executorkeep.TakeDropped {
			ht = late(ht)
			ht.Unless = executordomain.HarnessApplyOpID(time.Now(), "ana", "claude-code", ht.Provenance.Turn, "launch-1",
				executorkeep.TakeFinal)
		}
		if _, err := w.ApplyHarnessTurn(t.Context(), call, ht); err != nil {
			t.Fatal(err)
		}
		want = slices.Insert(want, 0, ht.Provenance.Turn)
	}
	named := func() (turns []string) {
		for _, l := range leftOuts(t, n) {
			turns = append(turns, l.Turn)
		}
		return turns
	}
	for range executorkeep.HarnessPendingMax {
		take(executorkeep.LeftUnapplied, executorkeep.TakeDropped)
	}
	for range executorkeep.HarnessPendingMax {
		take(executorkeep.LeftNotText, executorkeep.TakeFinal)
	}
	if got := named(); !slices.Equal(got, want) {
		t.Fatalf("after as many takes again the set names %d takes, want all %d, the newest first", len(got), len(want))
	}
	take(executorkeep.LeftNotText, executorkeep.TakeFinal)
	if got := named(); !slices.Equal(got, want[:executorkeep.HarnessLeftOutTakes]) {
		t.Errorf("one take more and the set names %d takes, want the newest %d", len(got), executorkeep.HarnessLeftOutTakes)
	}
}
