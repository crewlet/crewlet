package executordomain_test

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/statelog"
)

// late is ht as a capture that waited is applied, taken before anything the set
// holds was changed.
func late(ht executordomain.HarnessTurn) executordomain.HarnessTurn {
	return filedAt(ht, time.Unix(1, 0).UTC())
}

// filedAt is ht as a capture that waited, filed at.
func filedAt(ht executordomain.HarnessTurn, at time.Time) executordomain.HarnessTurn {
	ht.FiledAt = at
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

// WHAT WAS DONE TO AN ENTRY SINCE STANDS WHEN A TURN THAT REWROTE IT APPLIES
// LATE, a person's delete and another turn's rewrite alike, in a memory index, a
// skill's usage record and a memory with no name but its text, and the file is
// named on the apply and on the log's row. In order the turn's own text lands
// and nothing is named.
//
// Mutations, each red: drop its take's instant on its way to the merge; hold every apply to
// the late rule; name the file on no row, or with no size.
func TestALateApplyNeverUndoesWhatWasDoneSince(t *testing.T) {
	t.Parallel()
	joined := func(sep string, entry func(name, said string) string) func(a, b string) *string {
		return func(a, b string) *string {
			var out []string
			for _, e := range [][2]string{{"a", a}, {"b", b}} {
				if e[1] != "" {
					out = append(out, entry(e[0], e[1]))
				}
			}
			return some(strings.Join(out, sep))
		}
	}
	lines := joined("\n", func(name, said string) string { return "- [" + name + "](" + name + ".md) — " + said })
	members := joined(",\n", func(name, said string) string {
		return fmt.Sprintf("  %q: {\n    \"note\": %q\n  }", name, said)
	})
	records := func(a, b string) *string { return some("{\n" + *members(a, b) + "\n}") }
	memories := joined("\n§\n", func(name, said string) string { return name + " is " + said })
	for _, c := range []struct {
		path    string
		format  executorkeep.Format
		of      func(a, b string) *string
		inOrder string
	}{
		{"MEMORY.md", executorkeep.ClaudeMemoryIndex, lines, *lines("mine", "mine")},
		{"usage.json", executorkeep.HermesSkillUsage, records, *records("mine", "mine")},
		// Their entry is another memory, which the turn never saw.
		{"memories/MEMORY.md", executorkeep.HermesMemoryEntries, memories,
			*memories("", "theirs") + "\n§\n" + *memories("mine", "mine")},
	} {
		for waited, want := range map[bool]string{true: *c.of("", "theirs"), false: c.inOrder} {
			t.Run(fmt.Sprintf("%s, late %v", c.format.Name(), waited), func(t *testing.T) {
				t.Parallel()
				n := newWriteNode(t, openExecutorLog(t), "node-a")
				objects, _ := sessionStore(t, "k1")
				w := harnessWriter(t, n, objects)
				given := c.of("given", "given")
				applyTurn(t, w, turnOf(newTurnID(), change(c.path, c.format, nil, given)))
				key := executorkeep.BaseOf(c.format, *given).Entries[0].Key
				if _, err := w.RemoveHarnessEntry(t.Context(), personDelete(c.path, key), "ana", "claude-code",
					c.path, key); err != nil {
					t.Fatalf("the person's delete: %v", err)
				}
				applyTurn(t, w, turnOf(newTurnID(), change(c.path, c.format, given, c.of("given", "theirs"))))
				mine := turnOf(newTurnID(), change(c.path, c.format, given, c.of("mine", "mine")))
				if waited {
					mine = late(mine)
				}
				res := applyTurn(t, w, mine)
				if f, _ := fileIn(harnessSet(t, n), c.path); f.Content != want {
					t.Errorf("the file holds %q; want %q", f.Content, want)
				}
				if !waited {
					if !res.LeftOut.Empty() {
						t.Errorf("in order the apply left out %+v; want nothing", res.LeftOut)
					}
					return
				}
				named := []executorkeep.LeftOut{{Path: c.path, Why: executorkeep.LeftChangedMeanwhile,
					Size: int64(len(*c.of("mine", "mine")))}}
				if left := oneLeftOut(t, n); !slices.Equal(res.LeftOut.Files, named) || !slices.Equal(left.Files, named) {
					t.Errorf("the apply answered %+v left out and the log's row names %+v; want %+v", res.LeftOut, left, named)
				}
			})
		}
	}
}

// TEXT A LATE TURN COULD NOT KEEP HOLDS WHAT THE TURN REMOVED, as a whole file's
// does: the turn may have moved a note's text into the entry that a person
// deleted since, so the note it removed stands and is named. An entry removed,
// not rewritten, held no text, and holds nothing.
//
// Mutations, each red: name the file and let the removal land; hold it for a
// removal alone.
func TestATextALateTurnLostHoldsItsRemovals(t *testing.T) {
	t.Parallel()
	line := func(key, said string) string { return "- [" + key + "](" + key + ".md) — " + said + "\n" }
	index := func(base, captured string) executorkeep.FileChange {
		return change("MEMORY.md", executorkeep.ClaudeMemoryIndex, &base, &captured)
	}
	given := line("a", "given") + line("b", "given")
	for name, c := range map[string]struct {
		since, mine string
		stands      bool
	}{
		"a rewrite of what was deleted":   {line("b", "given"), line("a", "with the note's text") + line("b", "given"), true},
		"a removal of what was rewritten": {line("a", "theirs") + line("b", "given"), line("b", "given"), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			applyTurn(t, w, turnOf(newTurnID(), change("MEMORY.md", executorkeep.ClaudeMemoryIndex, nil, &given),
				memory("note.md", nil, some("the note"))))
			applyTurn(t, w, turnOf(newTurnID(), index(given, c.since)))
			res := applyTurn(t, w, late(turnOf(newTurnID(), index(given, c.mine), memory("note.md", some("the note"), nil))))
			set := harnessSet(t, n)
			if f, _ := fileIn(set, "MEMORY.md"); f.Content != c.since {
				t.Errorf("the index holds %q; want %q as it was changed since", f.Content, c.since)
			}
			_, kept := fileIn(set, "note.md")
			named := slices.ContainsFunc(res.LeftOut.Files, func(l executorkeep.LeftOut) bool {
				return l.Path == "note.md" && l.Why == executorkeep.LeftRemovalHeld
			})
			if kept != c.stands || named != c.stands {
				t.Errorf("the note it removed is kept %v and named held %v, %+v left out; want both %v", kept, named,
					res.LeftOut.Files, c.stands)
			}
		})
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

// A SET TELLS WHETHER ITS NEWEST TAKE LEFT ANYTHING OUT: a take that left nothing
// out leads the ones that did, which stay, only the newest such has a row, and
// none does where every take left nothing out or the newest left something.
//
// Mutations, each red: write no row for a clean take, or one where nothing was
// left out before; keep each clean take's; keep one behind a newer take that left
// a file out; count one for the bound or drop the others for it.
func TestATakeThatLeftNothingOutIsKnownWhileItIsTheNewest(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	var last string
	take := func(left string) string {
		t.Helper()
		content := newTurnID()
		ht := turnOf(newTurnID(), memory("memory/kept.md", nil, &content))
		if last != "" {
			ht.Files[0] = memory("memory/kept.md", &last, &content)
		}
		last = content
		if left != "" {
			ht.LeftOut.Add(left, executorkeep.LeftNotText)
		}
		applyTurn(t, w, ht)
		return ht.Provenance.Turn
	}
	holds := func(when string, want ...string) {
		t.Helper()
		var got []string
		for _, l := range listedTakes(t, n) {
			got = append(got, l.Turn)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s the set's rows are of turns %v; want %v", when, got, want)
		}
	}
	take("")
	holds("after a clean take alone")
	first := take("memory/a.bin")
	holds("after one that left a file out", first)
	take("")
	clean := take("")
	holds("after two clean ones", clean, first)
	second := take("memory/b.bin")
	holds("after another that left a file out", second, first)
	want := []string{second, first}
	for len(want) < executorkeep.HarnessLeftOutTakes {
		want = slices.Insert(want, 0, take("memory/c.bin"))
	}
	clean = take("")
	holds("with every row in use, after a clean one", slices.Insert(want, 0, clean)...)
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

// A TURN LOSES NOTHING TO AN EARLIER ONE APPLIED AFTER IT, as one passed for want of
// its key is once that returns: every file and entry the later one wrote or removed
// stands as it left it, whether it had waited too or not, and the earlier one's files
// that the later left alone land. What the earlier lost is named on it.
//
// Mutations, each red: judge the earlier one as in order; write a file kept whole
// over what changed it.
func TestATurnLosesNothingToAnEarlierOneAppliedAfterIt(t *testing.T) {
	t.Parallel()
	const db = "memory/state.sqlite"
	given := saidLines("given", "given")
	whole := func(base, captured *string) func(*testing.T, *executordomain.SessionStore) executorkeep.FileChange {
		return func(*testing.T, *executordomain.SessionStore) executorkeep.FileChange {
			return memory("memory/a.md", base, captured)
		}
	}
	lines := func(base, captured *string) func(*testing.T, *executordomain.SessionStore) executorkeep.FileChange {
		return func(*testing.T, *executordomain.SessionStore) executorkeep.FileChange {
			return change("MEMORY.md", executorkeep.ClaudeMemoryIndex, base, captured)
		}
	}
	database := func(base, size int) func(*testing.T, *executordomain.SessionStore) executorkeep.FileChange {
		return func(t *testing.T, objects *executordomain.SessionStore) executorkeep.FileChange {
			f := storeChange(db, storeBytes(size), sealStore(t, objects, db, storeBytes(size)))
			if base > 0 {
				f.Base = storeBase(storeBytes(base))
			}
			return f
		}
	}
	for name, c := range map[string]struct {
		base, earlier, later func(*testing.T, *executordomain.SessionStore) executorkeep.FileChange
		named                bool
	}{
		"a file both rewrote":                 {whole(nil, some("given")), whole(some("given"), some("earlier")), whole(some("given"), some("later")), true},
		"a file the earlier removed":          {whole(nil, some("given")), whole(some("given"), nil), whole(some("given"), some("later")), true},
		"a file the later removed":            {whole(nil, some("given")), whole(some("given"), some("earlier")), whole(some("given"), nil), true},
		"a file both made":                    {nil, whole(nil, some("earlier")), whole(nil, some("later")), true},
		"an entry both rewrote":               {lines(nil, given), lines(given, saidLines("earlier", "given")), lines(given, saidLines("later", "given")), true},
		"an entry the earlier removed":        {lines(nil, given), lines(given, saidLines("", "given")), lines(given, saidLines("later", "given")), true},
		"an entry the later removed":          {lines(nil, given), lines(given, saidLines("earlier", "given")), lines(given, saidLines("", "given")), true},
		"an index the earlier removed":        {lines(nil, given), lines(given, nil), lines(given, saidLines("later", "later")), true},
		"a database both changed":             {database(0, 1<<10), database(1<<10, 2<<10), database(1<<10, 3<<10), true},
		"a database the later made anew":      {nil, database(0, 2<<10), database(0, 3<<10), true},
		"an entry each made, by its own name": {nil, lines(nil, saidLines("earlier", "")), lines(nil, saidLines("", "later")), false},
	} {
		for _, waited := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, the later waited %v", name, waited), func(t *testing.T) {
				t.Parallel()
				n := newWriteNode(t, openExecutorLog(t), "node-a")
				objects, _ := sessionStore(t, "k1")
				w := harnessWriter(t, n, objects)
				if c.base != nil {
					applyTurn(t, w, turnOf(newTurnID(), c.base(t, objects)))
				}
				taken := takenNow(t, n)
				free := memory("memory/free.md", nil, some("the earlier's own"))
				earlier := filedAt(turnOf(newTurnID(), c.earlier(t, objects), free), taken)
				changed := c.later(t, objects)
				later := turnOf(newTurnID(), changed)
				if waited {
					later = filedAt(later, taken.Add(time.Microsecond))
				}
				applyTurn(t, w, later)
				kept, held := fileIn(harnessSet(t, n), changed.Path)

				res := applyTurn(t, w, earlier)
				set := harnessSet(t, n)
				got, still := fileIn(set, changed.Path)
				if c.named && (still != held || got.Digest != kept.Digest) {
					t.Errorf("the later turn left %q (held %v), and the earlier one after it %q (held %v)", kept.Content,
						held, got.Content, still)
				}
				if !c.named && got.Content != *saidLines("earlier", "later") && got.Content != "- [b](b.md) — later\n- [a](a.md) — earlier\n" {
					t.Errorf("the index holds %q, want each turn's own line", got.Content)
				}
				if own, _ := fileIn(set, free.Path); own.Content != "the earlier's own" {
					t.Errorf("the earlier turn's own file holds %q, want it applied", own.Content)
				}
				if named := slices.ContainsFunc(res.LeftOut.Files, func(f executorkeep.LeftOut) bool {
					return f.Path == changed.Path && f.Why == executorkeep.LeftChangedMeanwhile
				}); named != c.named {
					t.Errorf("the earlier apply left out %+v; want %s named: %v", res.LeftOut.Files, changed.Path, c.named)
				}
			})
		}
	}
}

// WHAT MEANS NOTHING WITHOUT ITS DATABASE STAYS OUT WITH IT when an earlier turn is
// applied after a later one that changed the same database, waited or not: the later
// one's stands, and the rest of the earlier one's lands. Mutation: apply the earlier
// one without what its files are kept with.
func TestAnEarlierTurnsDatabaseTakesItsFilesWithIt(t *testing.T) {
	t.Parallel()
	const db = "memory/state.sqlite"
	for _, waited := range []bool{true, false} {
		t.Run(fmt.Sprintf("the later waited %v", waited), func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			turn := func(base, size int, files ...executorkeep.FileChange) executordomain.HarnessTurn {
				f := storeChange(db, storeBytes(size), sealStore(t, objects, db, storeBytes(size)))
				if base > 0 {
					f.Base = storeBase(storeBytes(base))
				}
				ht := turnOf(newTurnID(), append(files, f)...)
				ht.Together = []executorkeep.Together{{Path: db, Digest: f.Digest, With: []string{"of"}}}
				return ht
			}
			applyTurn(t, w, turn(0, 1<<10, memory("of/a.md", nil, some("given"))))
			taken := takenNow(t, n)
			earlier := filedAt(turn(1<<10, 2<<10, memory("of/a.md", some("given"), some("the earlier's")),
				memory("of/new.md", nil, some("the earlier's")), memory("memory/free.md", nil, some("the earlier's"))), taken)
			later := turn(1<<10, 3<<10, memory("of/b.md", nil, some("the later's")))
			if waited {
				later = filedAt(later, taken.Add(time.Microsecond))
			}
			applyTurn(t, w, later)
			res := applyTurn(t, w, earlier)

			set, got := harnessSet(t, n), map[string]string{}
			for _, f := range set.Files {
				if got[f.Path] = f.Content; f.Binary {
					got[f.Path] = f.Digest
				}
			}
			want := map[string]string{db: executorkeep.FileDigest(string(storeBytes(3 << 10))), "of/a.md": "given",
				"of/b.md": "the later's", "memory/free.md": "the earlier's"}
			if !maps.Equal(got, want) {
				t.Errorf("the set holds %v, want %v", got, want)
			}
			var named []string
			for _, f := range res.LeftOut.Files {
				named = append(named, f.Path)
			}
			if slices.Sort(named); !slices.Equal(named, []string{db, "of/a.md", "of/new.md"}) {
				t.Errorf("the earlier apply left out %v, want its database and what rests on it", named)
			}
		})
	}
}

// A LATE TURN MAKES ROOM IN A FULL SET AS IT HAD IN ORDER: out of the older files
// its harness never loads first, then for a file its harness loads out of the newer
// ones, which in order had found no room beside it. One it never loads takes none of
// those, and is named. What a turn filed before it brought is older, though it landed
// just now.
//
// Mutations, each red: an unloaded file pushes out what is newer; a loaded one does
// not; take one landed since for one written since; take the newer before the older.
func TestALateTurnMakesRoomAsInOrder(t *testing.T) {
	t.Parallel()
	note := func(path string, loaded bool) executorkeep.FileChange {
		f := memory(path, nil, some("said"))
		f.Unloaded = !loaded
		return f
	}
	for name, c := range map[string]struct {
		loaded bool          // what the late turn brings
		waited bool          // the turn that fills the set waited too
		filed  time.Duration // the late turn's filing, that one's a microsecond in
		both   bool          // it finds room for both of its files
	}{
		"unloaded, against a newer turn's":             {},
		"unloaded, against a newer one's that waited":  {waited: true},
		"loaded, against a newer turn's":               {loaded: true, both: true},
		"loaded, against a newer one's that waited":    {loaded: true, waited: true, both: true},
		"unloaded, against an older one's that waited": {waited: true, filed: 2 * time.Microsecond, both: true},
		"loaded, against an older one's that waited":   {loaded: true, waited: true, filed: 2 * time.Microsecond, both: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			applyTurn(t, w, turnOf(newTurnID(), note("notes/old.md", false)))
			taken := takenNow(t, n)
			var files []executorkeep.FileChange
			for i := range executorkeep.HarnessSetMaxFiles - 1 {
				files = append(files, note(fmt.Sprintf("notes/filled-%03d.md", i), false))
			}
			fills := turnOf(newTurnID(), files...)
			if c.waited {
				fills = filedAt(fills, taken.Add(time.Microsecond))
			}
			applyTurn(t, w, fills)
			own := []executorkeep.FileChange{note("own/a.md", c.loaded), note("own/b.md", c.loaded)}
			res := applyTurn(t, w, filedAt(turnOf(newTurnID(), own...), taken.Add(c.filed)))

			want := map[string]executorkeep.LeftOutReason{"notes/old.md": executorkeep.LeftEvicted}
			if c.both {
				want["notes/filled-000.md"] = executorkeep.LeftEvicted
			} else {
				want["own/b.md"] = executorkeep.LeftOverSet
			}
			named, set := map[string]executorkeep.LeftOutReason{}, harnessSet(t, n)
			for _, f := range res.LeftOut.Files {
				named[f.Path] = f.Why
			}
			if !maps.Equal(named, want) {
				t.Errorf("the late turn names %v, want %v", named, want)
			}
			for _, f := range append(files, own...) {
				if _, held := fileIn(set, f.Path); held != (want[f.Path] == "") {
					t.Errorf("the set holds %s %v, want %v", f.Path, held, !held)
				}
			}
		})
	}
}

// WHAT A LATE TURN BROUGHT IS AS OLD AS ITS TURN: the next to need room in a full set
// takes the late one's before what was written since, though that landed first.
//
// Mutation, red: go by when a file landed.
func TestALateTurnsFileGoesBeforeWhatWasWrittenSince(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	note := func(path string) executorkeep.FileChange { return unloadedOf(memory(path, nil, some("said"))) }
	applyTurn(t, w, turnOf(newTurnID(), memory("memory/first.md", nil, some("said"))))
	taken := takenNow(t, n)
	var newer []executorkeep.FileChange
	for i := range executorkeep.HarnessSetMaxFiles - 2 {
		newer = append(newer, note(fmt.Sprintf("notes/a-%03d.md", i)))
	}
	applyTurn(t, w, turnOf(newTurnID(), newer...))
	if res := applyTurn(t, w, filedAt(turnOf(newTurnID(), note("notes/late.md")), taken)); !res.LeftOut.Empty() {
		t.Fatalf("the premise: the late turn left out %+v", res.LeftOut)
	}
	res := applyTurn(t, w, turnOf(newTurnID(), memory("memory/next.md", nil, some("said"))))
	if len(res.LeftOut.Files) != 1 || res.LeftOut.Files[0].Path != "notes/late.md" ||
		res.LeftOut.Files[0].Why != executorkeep.LeftEvicted {
		t.Errorf("the next turn's note pushed out %+v, want the late turn's file alone", res.LeftOut.Files)
	}
}

// TURNS THAT WAITED LEAVE THE SET THEY HAD LEFT IN ORDER, over random histories that
// fill it: files a harness loads, files it never does and, in every second one, files
// it writes again, which later runs rewrite. All waiting and applied in order, the set
// is the same, file by file. One of them passed and applied last, every file stands
// that did in order but those of its own its harness never loads. After every turn the
// set is within its bounds.
//
// Mutations, each red: an unloaded file pushes out what is newer; a loaded one does
// not; take one landed since for one written since.
func TestTurnsThatWaitedLeaveTheSetTheyHadInOrder(t *testing.T) {
	t.Parallel()
	const histories, turns, store = 12, 6, "memory/state.sqlite"
	var unloaded, again atomic.Int64 // histories in order that pushed one out
	t.Run("histories", func(t *testing.T) {
		for seed := range uint64(histories) {
			t.Run(fmt.Sprint(seed), func(t *testing.T) {
				t.Parallel()
				r, rewrites := rand.New(rand.NewPCG(seed, 2947)), seed%2 == 1
				text := func(from, to int) *string {
					return some(fmt.Sprint(r.Int()) + strings.Repeat("n", from<<10+r.IntN((to-from)<<10)))
				}
				objects, _ := sessionStore(t, "k1")
				kept := storeChange(store, storeBytes(1<<10), sealStore(t, objects, store, storeBytes(1<<10)))
				first := turnOf(newTurnID(), memory("memory/first.md", nil, some("said")), kept)
				start := func() (*writeNode, *executordomain.Writer, time.Time) {
					n := newWriteNode(t, openExecutorLog(t), "node-a")
					w := harnessWriter(t, n, objects)
					applyTurn(t, w, first)
					return n, w, takenNow(t, n)
				}
				land := func(n *writeNode, w *executordomain.Writer, turn executordomain.HarnessTurn) executordomain.HarnessResult {
					res := applyTurn(t, w, turn)
					setWithinBounds(t, n, "ana")
					return res
				}
				holds := func(n *writeNode) map[string]string {
					out := map[string]string{}
					for _, f := range harnessSet(t, n).Files {
						out[f.Path] = f.Digest
					}
					return out
				}

				n, w, _ := start()
				var ran []executordomain.HarnessTurn
				texts, pushed := map[string]*string{}, map[string]bool{}
				for i := range turns {
					given, turn := holds(n), turnOf(newTurnID())
					for k := range 1 + r.IntN(3) {
						// MORE THAN A FULL SET HAS FREE, and all of them together less than it holds.
						from, to := 20, 60
						if rewrites { // SO THAT THE LOADED ONES ALONE COME TO A FULL SET'S TEXT, and past it
							from, to = 100, 300
						}
						turn.Files = append(turn.Files, memory(fmt.Sprintf("memory/r%d-%d.md", i, k), nil, text(from, to)))
					}
					for k := range 4 + r.IntN(6) {
						turn.Files = append(turn.Files, unloadedOf(memory(fmt.Sprintf("notes/r%d-%d.md", i, k), nil, text(40, 120))))
					}
					for k := range 5 {
						if path := fmt.Sprintf("of/%d.md", k); rewrites && r.IntN(2) == 0 {
							turn.Files = append(turn.Files, memory(path, texts[given[path]], text(30, 90)))
						}
					}
					for _, f := range turn.Files {
						texts[f.Digest] = f.Captured
					}
					turn.Together = []executorkeep.Together{{Path: store, Digest: kept.Digest, With: []string{"of"}, Again: []string{"of"}}}
					ran = append(ran, turn)
					for _, f := range land(n, w, turn).LeftOut.Files {
						if f.Why == executorkeep.LeftEvicted {
							pushed[strings.Split(f.Path, "/")[0]] = true
						}
					}
				}
				inOrder := holds(n)
				if pushed["notes"] {
					unloaded.Add(1)
				}
				if pushed["of"] {
					again.Add(1)
				}

				n, w, taken := start()
				for i, turn := range ran {
					land(n, w, filedAt(turn, taken.Add(time.Duration(i+1)*time.Microsecond)))
				}
				if waited := holds(n); !maps.Equal(waited, inOrder) {
					t.Errorf("waited and applied in order the set holds\n%v\nwant what it held in order\n%v",
						slices.Sorted(maps.Keys(waited)), slices.Sorted(maps.Keys(inOrder)))
				}
				if rewrites {
					return // WHAT A LATER RUN REWROTE RESTS ON THE PASSED ONE'S, so the sets differ by right
				}

				n, w, taken = start()
				passed := r.IntN(2) // SO THAT WHAT FILLS THE SET IS NEWER, nearly all of it
				for i, turn := range slices.Concat(ran[:passed], ran[passed+1:], ran[passed:passed+1]) {
					at := i + 1
					if i == turns-1 {
						at = passed + 1
					} else if i >= passed {
						at++
					}
					land(n, w, filedAt(turn, taken.Add(time.Duration(at)*time.Microsecond)))
				}
				last := holds(n)
				for path := range inOrder {
					if last[path] == "" && !strings.HasPrefix(path, fmt.Sprintf("notes/r%d-", passed)) {
						t.Errorf("%s is gone once turn %d of %d is applied last, want it to stand as in order", path, passed, turns)
					}
				}
			})
		}
	})
	if unloaded.Load() == 0 || again.Load() == 0 {
		t.Errorf("of %d histories %d pushed out an unloaded file and %d one written again, want some of each", histories,
			unloaded.Load(), again.Load())
	}
}

// A LATE NOTE GETS ITS ROOM FROM A FILE ITS HARNESS WRITES AGAIN, as in order, also
// where that was written since the filing and where the turn changed it too, the two
// merged: what is written again never outranks what nothing writes again.
//
// Mutations, each red: hold one written since; hold one the turn changed.
func TestALateNoteTakesTheRoomOfAFileWrittenAgain(t *testing.T) {
	t.Parallel()
	const store, again, note = "memory/state.sqlite", "of/again.md", "notes/new.md"
	line := func(names ...string) *string {
		var b strings.Builder
		for _, name := range names {
			fmt.Fprintf(&b, "- [%s](%s.md) — said\n", name, name)
		}
		return new(b.String())
	}
	index := func(base, left *string) executorkeep.FileChange {
		return change(again, executorkeep.ClaudeMemoryIndex, base, left)
	}
	for name, c := range map[string]struct{ since, merged bool }{
		"written before":                       {},
		"written before, the turn's too":       {merged: true},
		"written since":                        {since: true},
		"written since, and the turn's merged": {since: true, merged: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			kept := storeChange(store, storeBytes(1<<10), sealStore(t, objects, store, storeBytes(1<<10)))
			full := []executorkeep.FileChange{kept, index(nil, line("given"))}
			for i := range executorkeep.HarnessSetMaxFiles - len(full) {
				full = append(full, memory(fmt.Sprintf("notes/n%03d.md", i), nil, some("said")))
			}
			if res := applyTurn(t, w, turnOf(newTurnID(), full...)); !res.LeftOut.Empty() {
				t.Fatalf("the premise: the full set left out %+v", res.LeftOut)
			}
			taken := takenNow(t, n)
			if c.since {
				applyTurn(t, w, turnOf(newTurnID(), index(line("given"), line("given", "since"))))
			}
			late := turnOf(newTurnID(), memory(note, nil, some("said")))
			if c.merged {
				late.Files = append(late.Files, index(line("given"), line("given", "late")))
			}
			late.Together = []executorkeep.Together{{Path: store, Digest: kept.Digest, With: []string{"of"}, Again: []string{"of"}}}
			res := applyTurn(t, w, filedAt(late, taken))

			set := harnessSet(t, n)
			_, noted := fileIn(set, note)
			_, held := fileIn(set, again)
			if !noted || held || len(res.LeftOut.Files) != 1 || res.LeftOut.Files[0].Path != again ||
				res.LeftOut.Files[0].Why != executorkeep.LeftEvicted {
				t.Errorf("the note is kept %v, the file written again %v, and %+v is named; want the note in its room, and it named",
					noted, held, res.LeftOut.Files)
			}
		})
	}
}
