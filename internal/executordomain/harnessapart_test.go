package executordomain_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// A STORE IS KEPT ONLY WITH THE FILES IT WAS WRITTEN WITH: where another run
// changed, removed or made one of those kept with it since the turn's box was given
// them, that stands, and the turn's store is left out with all of its own that rests
// on it, applied in order or late. The rest lands. One the turn left as the other
// did, one of another store, and one gone that the harness writes again split nothing.
//
// Mutations, each red: judge the store by its own copy alone; pass one gone, or one
// made anew; judge one the turn changed too by what it was given alone; hold one
// written again to its removal, or pass a change of it; judge a late turn alone.
func TestAStoreIsKeptOnlyWithTheFilesItWasWrittenWith(t *testing.T) {
	t.Parallel()
	const db = "memory/state.sqlite"
	given := map[string]string{"of/a.md": "a", "of/b.md": "b", "of/gen/x.md": "x", "by/z.md": "z"}
	for name, c := range map[string]struct {
		since *executorkeep.FileChange
		apart bool
	}{
		"nothing":                               {},
		"one the turn left, changed":            {since: new(memory("of/b.md", some("b"), some("another's"))), apart: true},
		"one the turn changed, changed":         {since: new(memory("of/a.md", some("a"), some("another's"))), apart: true},
		"one removed":                           {since: new(memory("of/b.md", some("b"), nil)), apart: true},
		"one made anew":                         {since: new(memory("of/c.md", nil, some("another's"))), apart: true},
		"one changed as the turn did":           {since: new(memory("of/a.md", some("a"), some("mine")))},
		"one the harness writes again, gone":    {since: new(memory("of/gen/x.md", some("x"), nil))},
		"one the harness writes again, changed": {since: new(memory("of/gen/x.md", some("x"), some("another's"))), apart: true},
		"one kept with another store":           {since: new(memory("by/z.md", some("z"), some("another's")))},
		"one kept with none":                    {since: new(memory("other.md", nil, some("another's")))},
	} {
		for _, waited := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, late %v", name, waited), func(t *testing.T) {
				t.Parallel()
				n := newWriteNode(t, openExecutorLog(t), "node-a")
				objects, _ := sessionStore(t, "k1")
				w := harnessWriter(t, n, objects)
				stored := []executorkeep.FileChange{storeChange(db, storeBytes(1<<10), sealStore(t, objects, db, storeBytes(1<<10)))}
				for p, content := range given {
					stored = append(stored, memory(p, nil, some(content)))
				}
				applyTurn(t, w, turnOf(newTurnID(), stored...))
				taken := takenNow(t, n)
				if c.since != nil {
					applyTurn(t, w, turnOf(newTurnID(), *c.since))
				}
				was := harnessSet(t, n)

				mine := storeChange(db, storeBytes(2<<10), sealStore(t, objects, db, storeBytes(2<<10)))
				mine.Base = storeBase(storeBytes(1 << 10))
				turn := turnOf(newTurnID(), mine, memory("of/a.md", some("a"), some("mine")), memory("free.md", nil, some("mine")))
				turn.Together = []executorkeep.Together{{Path: db, Digest: mine.Digest, With: []string{"of"}, Again: []string{"of/gen"}}}
				turn.Beside = map[string]string{"of/b.md": executorkeep.FileDigest("b"), "of/gen/x.md": executorkeep.FileDigest("x")}
				if waited {
					turn = filedAt(turn, taken)
				}
				res := applyTurn(t, w, turn)

				set := harnessSet(t, n)
				store, _ := fileIn(set, db)
				if free, _ := fileIn(set, "free.md"); free.Content != "mine" {
					t.Errorf("the turn's file of no store holds %q, want its own", free.Content)
				}
				named := map[string]executorkeep.LeftOutReason{}
				for _, f := range res.LeftOut.Files {
					named[f.Path] = f.Why
				}
				if !c.apart {
					a, _ := fileIn(set, "of/a.md")
					if store.Digest != mine.Digest || a.Content != "mine" || len(named) != 0 {
						t.Errorf("the store holds %q and its file %q, %v left out; want the turn's own and nothing", store.Digest,
							a.Content, named)
					}
					return
				}
				for _, p := range []string{db, "of/a.md", "of/b.md", "of/c.md", "of/gen/x.md"} {
					before, held := fileIn(was, p)
					after, still := fileIn(set, p)
					if held != still || before.Digest != after.Digest {
						t.Errorf("%s came to %q (held %v), want it left as the other run did, %q (%v)", p, after.Digest, still,
							before.Digest, held)
					}
				}
				if named[db] != executorkeep.LeftChangedMeanwhile || named["of/a.md"] == "" {
					t.Errorf("the apply names %v left out, want the store changed meanwhile, and its file", named)
				}
			})
		}
	}
}

// historyFile is one file as a run's box holds it.
type historyFile struct {
	text   string
	store  bool
	digest string
	size   int
}

// historyView is what a box started from set holds.
func historyView(t *testing.T, objects *executordomain.SessionStore, set executordomain.HarnessSet) map[string]historyFile {
	t.Helper()
	out := map[string]historyFile{}
	for _, f := range set.Files {
		content := f.Content
		if f.Binary {
			out[f.Path] = historyFile{store: true, digest: f.Digest, size: int(f.Size)}
			continue
		}
		if !f.Inline {
			var err error
			if content, err = objects.OpenHarnessFile(t.Context(), f); err != nil {
				t.Fatal(err)
			}
		}
		out[f.Path] = historyFile{text: content, digest: f.Digest}
	}
	return out
}

// historyRun is one run's take from a box holding view: some files and an index's
// line written or removed, and each of two databases changed, removed, left out or
// left alone, some of the files kept with one. As a take does, it says what else its
// box was given of what it changed.
func historyRun(t *testing.T, r *rand.Rand, objects *executordomain.SessionStore, view map[string]historyFile,
	nr int) executordomain.HarnessTurn {

	t.Helper()
	turn := turnOf(newTurnID())
	names := []string{"a.md", "b.md", "c.md", "of/a.md", "of/b.md", "of/gen/x.md", "of/gen/y.md", "by/a.md", "notes/u.md", "notes/v.md"}
	for _, p := range names {
		was, held := view[p]
		var base, left *string
		if held {
			base = &was.text
		}
		switch n := r.IntN(10); {
		case n < 3:
			size := 1 + r.IntN(20)
			if r.IntN(4) == 0 {
				size = 60<<10 + r.IntN(190<<10) // past a record's inline room
			}
			left = some(fmt.Sprintf("%d %s", nr, strings.Repeat(p[:1], size)))
		case n > 3 || !held:
			continue
		}
		f := memory(p, base, left)
		f.Unloaded = strings.HasPrefix(p, "notes/")
		turn.Files = append(turn.Files, f)
	}
	if was, held := view["MEMORY.md"]; r.IntN(2) == 0 {
		var base *string
		var lines []string
		if held {
			base = &was.text
			for l := range strings.Lines(was.text) {
				lines = append(lines, strings.TrimSuffix(l, "\n")+"\n")
			}
		}
		if len(lines) > 0 && r.IntN(3) == 0 {
			lines = lines[1:]
		}
		name := strings.TrimSuffix(names[r.IntN(3)], ".md")
		lines = slices.DeleteFunc(lines, func(l string) bool { return strings.HasPrefix(l, "- ["+name+"]") })
		lines = append(lines, fmt.Sprintf("- [%s](%s.md) — run %d\n", name, name, nr))
		turn.Files = append(turn.Files, change("MEMORY.md", executorkeep.ClaudeMemoryIndex, base, some(strings.Join(lines, ""))))
	}
	for _, at := range []executorkeep.Together{{Path: "memory/state.sqlite", With: []string{"of"}, Again: []string{"of/gen"}},
		{Path: "memory/two.sqlite", With: []string{"by"}}} {
		was, held := view[at.Path]
		at.Digest = was.digest
		f := executorkeep.FileChange{Path: at.Path, Kind: executorkeep.FileMemory, Format: executorkeep.WholeFile.Name(), Binary: true}
		switch n := r.IntN(6); {
		case n < 2:
			content := storeBytes(1<<10 + 1 + r.IntN(1<<12))
			f = storeChange(at.Path, content, sealStore(t, objects, at.Path, content))
			fallthrough
		case n == 2 && held:
			if held {
				f.Base = storeBase(storeBytes(was.size))
			}
			at.Digest = f.Digest
			turn.Files = append(turn.Files, f)
		case n == 3 && held:
			turn.LeftOut.AddStore(at.Path, executorkeep.LeftStoreRefused, int64(was.size))
		}
		turn.Together = append(turn.Together, at)
	}
	given := map[string]string{}
	for p, f := range view {
		given[p] = f.digest
	}
	turn.Beside = executorkeep.FilesBeside(given, turn.Files, turn.Together)
	return turn
}

// A LAUNCH IS GIVEN WHAT THE DRAIN THEN STORES, WHATEVER WENT BEFORE: over random
// histories of runs started from the stored set or from the laid one, a person's
// deletes and other runs' writes between the filings, and one capture never applied
// in most, each capture laid and then applied leaves the same files, contents,
// entries and left-outs. Some of them leave a database out for a file kept with it
// alone, or the histories say nothing of that rule.
//
// Mutations, each red: lay without what a turn is kept with; lay without what its
// box was given beside its changes.
func TestTheOverlayIsWhatTheDrainStoresOverRandomHistories(t *testing.T) {
	t.Parallel()
	const histories = 48
	var apart atomic.Int64 // databases left out though their own copy was as given
	t.Run("histories", func(t *testing.T) {
		for seed := range uint64(histories) {
			t.Run(fmt.Sprint(seed), func(t *testing.T) {
				t.Parallel()
				r := rand.New(rand.NewPCG(seed, 2947))
				n := newWriteNode(t, openExecutorLog(t), "node-a")
				objects, _ := sessionStore(t, "k1")
				w := harnessWriter(t, n, objects)
				run := func(set executordomain.HarnessSet, nr int) executordomain.HarnessTurn {
					return historyRun(t, r, objects, historyView(t, objects, set), nr)
				}
				for i := range 2 {
					applyTurn(t, w, run(harnessSet(t, n), i))
				}
				first := harnessSet(t, n)
				started, err := overlayOf(t, n, objects, time.Now())
				if err != nil {
					t.Fatal(err)
				}
				var waiting []executordomain.HarnessTurn
				var filed time.Time
				for i := range 5 {
					from := first
					if r.IntN(3) > 0 {
						from = started.Set()
					}
					if now := takenNow(t, n); now.After(filed) {
						filed = now
					} else {
						filed = filed.Add(time.Microsecond)
					}
					turn := filedAt(run(from, 10+i), filed)
					waiting = append(waiting, turn)
					if _, err := started.Lay(t.Context(), engineCall(), turn); err != nil {
						t.Fatalf("lay %d as it is filed: %v", i, err)
					}
					if files := harnessSet(t, n).Files; r.IntN(4) == 0 && len(files) > 0 {
						p := files[r.IntN(len(files))].Path
						var with []string
						if p == "memory/state.sqlite" {
							with = []string{"of"}
						}
						if _, err := w.RemoveHarnessFile(t.Context(), personDelete(p, ""), "ana", "claude-code", p, with); err != nil {
							t.Fatalf("a person's delete of %s: %v", p, err)
						}
					}
					if r.IntN(5) == 0 {
						applyTurn(t, w, run(harnessSet(t, n), 50+i))
					}
				}
				overlay, err := overlayOf(t, n, objects, time.Now().Add(-time.Duration(r.IntN(2))*time.Hour))
				if err != nil {
					t.Fatal(err)
				}
				passed := r.IntN(8)
				for i, turn := range waiting {
					if i == passed {
						continue
					}
					before := harnessSet(t, n)
					left, err := overlay.Lay(t.Context(), engineCall(), turn)
					if err != nil {
						t.Fatalf("lay %d: %v", i, err)
					}
					applied := applyTurn(t, w, turn)
					setWithinBounds(t, n, "ana")
					if !slices.Equal(left.Files, applied.LeftOut.Files) || left.More != applied.LeftOut.More {
						t.Errorf("capture %d laid leaves out %+v, and applied %+v", i, left, applied.LeftOut)
					}
					if got, want := told(t, objects, overlay.Set()), told(t, objects, harnessSet(t, n)); !slices.Equal(got, want) {
						for j := range got {
							got[j] = got[j][:min(len(got[j]), 160)]
						}
						for j := range want {
							want[j] = want[j][:min(len(want[j]), 160)]
						}
						t.Fatalf("after capture %d the launch is given\n%q\nand the drain stores\n%q", i, got, want)
					}
					for _, f := range turn.Files {
						was, held := fileIn(before, f.Path)
						asGiven := held == (f.Base != nil) && (!held || was.Digest == f.Base.Digest)
						if f.Binary && asGiven && slices.ContainsFunc(applied.LeftOut.Files, func(l executorkeep.LeftOut) bool {
							return l.Path == f.Path && l.Why == executorkeep.LeftChangedMeanwhile
						}) {
							apart.Add(1)
						}
					}
				}
			})
		}
	})
	if apart.Load() == 0 {
		t.Errorf("none of %d histories left a database out for a file kept with it", histories)
	}
}
