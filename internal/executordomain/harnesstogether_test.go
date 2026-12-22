package executordomain_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// WHAT MEANS NOTHING WITHOUT ITS STORE LANDS WITH IT OR NOT AT ALL: where the set
// would not hold the store as the turn left it, no other file of the turn is
// written or removed, each named for the store's own reason. It was changed
// meanwhile, by a turn applied first; or deleted, by a person whose delete took the
// files of it, so the set holds neither; or left alone by the turn and changed by
// another; or had no room, of the set or the record; or its take left it out. Where
// the set holds it, all of the turn is; and another store's files, or a file of
// none, are never held back for it.
//
// Mutations, each red: keep the files whatever became of the store; hold back every
// file for any store; stop at the first; judge only one the turn changed, or by its
// digest alone, or a removed one as standing; name each as changed meanwhile.
func TestATurnsMemoryLandsWithItsStoreOrNotAtAll(t *testing.T) {
	t.Parallel()
	const store, a, b = "state.sqlite", "of/a.md", "of/b.md"
	wide := strings.Repeat("<", 200) // each stored as six bytes, so few fill a record
	d0, d1, d2 := storeBytes(1<<10), storeBytes(2<<10), storeBytes(3<<10)
	digest := func(content []byte) string { return executorkeep.FileDigest(string(content)) }
	sealed := func(t *testing.T, objects *executordomain.SessionStore, path string, base, content []byte) executorkeep.FileChange {
		f := storeChange(path, content, sealStore(t, objects, path, content))
		if base != nil {
			f.Base = storeBase(base)
		}
		return f
	}
	with := func(turn executordomain.HarnessTurn, path string, left []byte) executordomain.HarnessTurn {
		turn.Together = append(turn.Together, executorkeep.Together{Path: path, Digest: digest(left), With: []string{"of"}})
		return turn
	}
	ran := memory(a, some("a"), some("a, by the run"))
	removed, added := memory(b, some("b"), nil), memory("of/c.md", nil, some("c"))
	first := map[string]string{store: digest(d0), a: executorkeep.FileDigest("a"), b: executorkeep.FileDigest("b")}
	moved := maps.Clone(first)
	moved[store] = digest(d1)
	for name, c := range map[string]struct {
		meanwhile func(*testing.T, *executordomain.Writer, *executordomain.SessionStore)
		turn      func(*testing.T, *executordomain.SessionStore) executordomain.HarnessTurn
		want      map[string]string // the set then, by path and digest
		why       executorkeep.LeftOutReason
		named     int
	}{
		"nobody else changed it": {
			turn: func(t *testing.T, o *executordomain.SessionStore) executordomain.HarnessTurn {
				return with(turnOf(newTurnID(), sealed(t, o, store, d0, d2), ran, removed, added), store, d2)
			},
			want: map[string]string{store: digest(d2), a: executorkeep.FileDigest("a, by the run"),
				"of/c.md": executorkeep.FileDigest("c")}},
		"left alone by all": {
			turn: func(*testing.T, *executordomain.SessionStore) executordomain.HarnessTurn {
				return with(turnOf(newTurnID(), removed), store, d0)
			},
			want: map[string]string{store: digest(d0), a: executorkeep.FileDigest("a")}},
		"another turn's applied first": {
			meanwhile: func(t *testing.T, w *executordomain.Writer, o *executordomain.SessionStore) {
				applyTurn(t, w, with(turnOf(newTurnID(), sealed(t, o, store, d0, d1)), store, d1))
			},
			turn: func(t *testing.T, o *executordomain.SessionStore) executordomain.HarnessTurn {
				return with(turnOf(newTurnID(), sealed(t, o, store, d0, d2), ran, removed, added), store, d2)
			},
			want: moved, why: executorkeep.LeftChangedMeanwhile, named: 4},
		"another turn's applied first, beside a second store": {
			meanwhile: func(t *testing.T, w *executordomain.Writer, o *executordomain.SessionStore) {
				applyTurn(t, w, with(turnOf(newTurnID(), sealed(t, o, store, d0, d1)), store, d1))
			},
			turn: func(t *testing.T, o *executordomain.SessionStore) executordomain.HarnessTurn {
				turn := turnOf(newTurnID(), sealed(t, o, "second.sqlite", nil, d2), sealed(t, o, store, d0, d2), ran, added,
					memory("by/d.md", nil, some("d")), memory("none.md", nil, some("e")))
				turn.Together = []executorkeep.Together{{Path: "second.sqlite", Digest: digest(d2), With: []string{"by"}},
					{Path: store, Digest: digest(d2), With: []string{"of/a.md", "of/c.md"}}}
				return turn
			},
			want: map[string]string{store: digest(d1), a: first[a], b: first[b], "second.sqlite": digest(d2),
				"by/d.md": executorkeep.FileDigest("d"), "none.md": executorkeep.FileDigest("e")},
			why: executorkeep.LeftChangedMeanwhile, named: 3},
		"another turn's, this one left it alone": {
			meanwhile: func(t *testing.T, w *executordomain.Writer, o *executordomain.SessionStore) {
				applyTurn(t, w, with(turnOf(newTurnID(), sealed(t, o, store, d0, d1)), store, d1))
			},
			turn: func(*testing.T, *executordomain.SessionStore) executordomain.HarnessTurn {
				return with(turnOf(newTurnID(), ran, removed, added), store, d0)
			},
			want: moved, why: executorkeep.LeftChangedMeanwhile, named: 3},
		"a person deleted it and its files": {
			meanwhile: func(t *testing.T, w *executordomain.Writer, _ *executordomain.SessionStore) {
				if _, err := w.RemoveHarnessFile(t.Context(), personDelete(store, ""), "ana", "claude-code", store, []string{"of"}); err != nil {
					t.Fatal(err)
				}
			},
			turn: func(t *testing.T, o *executordomain.SessionStore) executordomain.HarnessTurn {
				return with(turnOf(newTurnID(), sealed(t, o, store, d0, d2), ran, added), store, d2)
			},
			want: map[string]string{}, why: executorkeep.LeftChangedMeanwhile, named: 3},
		"past what the set's stores may hold": {
			turn: func(t *testing.T, o *executordomain.SessionStore) executordomain.HarnessTurn {
				f := sealed(t, o, store, d0, d2)
				f.Digest, f.Size = strings.Repeat("a", 64), executorkeep.HarnessStoresMaxBytes
				beside := storeChange("other.sqlite", d1, sealStore(t, o, "other.sqlite", d1))
				turn := turnOf(newTurnID(), beside, f, ran, removed, added)
				turn.Together = []executorkeep.Together{{Path: store, Digest: f.Digest, With: []string{"of"}}}
				return turn
			},
			want: map[string]string{store: digest(d0), a: first[a], b: first[b], "other.sqlite": digest(d1)},
			why:  executorkeep.LeftOverSet, named: 4},
		"no room in the record": {
			turn: func(t *testing.T, o *executordomain.SessionStore) executordomain.HarnessTurn {
				at := wide + "<<.sqlite"
				files := []executorkeep.FileChange{sealed(t, o, at, nil, d2)}
				for i := range 110 {
					files = append(files, memory(fmt.Sprintf("of/%s%03d", wide, i), nil, some("n")))
				}
				return with(turnOf(newTurnID(), files...), at, d2)
			},
			want: first, why: executorkeep.LeftNoRoom, named: 111},
		"the turn removed it and its files": {
			turn: func(*testing.T, *executordomain.SessionStore) executordomain.HarnessTurn {
				gone := executorkeep.FileChange{Path: store, Kind: executorkeep.FileMemory,
					Format: executorkeep.WholeFile.Name(), Base: storeBase(d0), Binary: true}
				turn := turnOf(newTurnID(), gone, memory(a, some("a"), nil), removed)
				turn.Together = []executorkeep.Together{{Path: store, With: []string{"of"}}}
				return turn
			},
			want: map[string]string{}},
		"its take left it out, as the set holds it": {
			turn: func(*testing.T, *executordomain.SessionStore) executordomain.HarnessTurn {
				return with(leaving(turnOf(newTurnID(), ran, removed, added), store, executorkeep.LeftOverSet), store, d0)
			},
			want: first, why: executorkeep.LeftOverSet, named: 4},
		"its take left it out": {
			turn: func(*testing.T, *executordomain.SessionStore) executordomain.HarnessTurn {
				return with(leaving(turnOf(newTurnID(), ran, removed, added), store, executorkeep.LeftUnapplied), store, d2)
			},
			want: first, why: executorkeep.LeftUnapplied, named: 4},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			applyTurn(t, w, turnOf(newTurnID(), sealed(t, objects, store, nil, d0), memory(a, nil, some("a")),
				memory(b, nil, some("b"))))
			if c.meanwhile != nil {
				c.meanwhile(t, w, objects)
				n.drain()
			}
			res := applyTurn(t, w, c.turn(t, objects))
			got := map[string]string{}
			for _, f := range harnessSet(t, n).Files {
				got[f.Path] = f.Digest
			}
			if !maps.Equal(got, c.want) {
				t.Errorf("the set holds %v, want %v", got, c.want)
			}
			if said := len(res.LeftOut.Files) + res.LeftOut.More; said != c.named {
				t.Errorf("%d files are said left out, %+v, want %d", said, res.LeftOut, c.named)
			}
			if i := slices.IndexFunc(res.LeftOut.Files, func(f executorkeep.LeftOut) bool { return f.Why != c.why }); i >= 0 {
				t.Errorf("%+v is left out, want every one as %q", res.LeftOut.Files[i], c.why)
			}
		})
	}
}

// WHAT GOES WITH A FAILED STORE COSTS NO OTHER FILE ITS ROOM: in a set with room for
// one file more, the turn's own beside it is kept, whether another's store was
// applied first or the turn's is past the stores' bound. A store whose removal is
// held names its files so too.
//
// Mutations, each red: bound the set before the store is judged; go on past a store
// the bound left out; name a held store's files as changed meanwhile, or one its
// harness writes again as that.
func TestAFailedStoresFilesTakeNoOthersRoom(t *testing.T) {
	t.Parallel()
	const at = "state.sqlite"
	d0, d1, d2 := storeBytes(1<<10), storeBytes(2<<10), storeBytes(3<<10)
	for name, c := range map[string]struct {
		meanwhile, past bool
		why             executorkeep.LeftOutReason
	}{
		"changed meanwhile":     {meanwhile: true, why: executorkeep.LeftChangedMeanwhile},
		"past the stores bound": {past: true, why: executorkeep.LeftOverSet},
		"its removal held":      {why: executorkeep.LeftRemovalHeld},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			sealed := func(path string, base, content []byte) executorkeep.FileChange {
				f := storeChange(path, content, sealStore(t, objects, path, content))
				if base != nil {
					f.Base = storeBase(base)
				}
				return f
			}
			full := []executorkeep.FileChange{sealed(at, nil, d0), sealed("other.sqlite", nil, d0)}
			for i := range executorkeep.HarnessSetMaxFiles - 3 {
				full = append(full, memory(fmt.Sprintf("f/%04d.md", i), nil, some("n")))
			}
			applyTurn(t, w, turnOf(newTurnID(), full...))
			if c.meanwhile {
				applyTurn(t, w, turnOf(newTurnID(), sealed(at, d0, d1)))
			}
			n.drain()
			ran := sealed(at, d0, d2)
			switch {
			case c.past:
				ran.Size = executorkeep.HarnessStoresMaxBytes
			case !c.meanwhile:
				ran.Digest, ran.Size, ran.Object = "", 0, nil
			}
			again := memory("of/c.md", nil, some("c"))
			again.Rebuilt = true // named for its store's reason all the same: the store is not kept
			turn := turnOf(newTurnID(), ran, again, memory("of/d.md", nil, some("d")),
				memory("skills/new.md", nil, some("e")))
			turn.Together = []executorkeep.Together{{Path: at, Digest: ran.Digest, With: []string{"of"}}}
			if ran.Digest == "" {
				turn = leaving(turn, "notes.bin", executorkeep.LeftNotText)
			}
			res := applyTurn(t, w, turn)
			set := harnessSet(t, n)
			if _, kept := fileIn(set, "skills/new.md"); !kept || len(set.Files) != executorkeep.HarnessSetMaxFiles {
				t.Errorf("the turn's own file is kept: %v, in a set of %d files", kept, len(set.Files))
			}
			for _, path := range []string{at, "of/c.md", "of/d.md"} {
				if !slices.ContainsFunc(res.LeftOut.Files, func(f executorkeep.LeftOut) bool { return f.Path == path && f.Why == c.why }) {
					t.Errorf("%+v is left out, want %s among them as %s", res.LeftOut.Files, path, c.why)
				}
			}
		})
	}
}

// A FULL SET LETS WHAT ITS HARNESS WRITES AGAIN GO: where the store lands, a text of
// it left out for want of room, or as no text, holds none of the turn's removals, so
// the removed ones' room takes new ones, turn after turn; and it gives its room to
// what the harness does not write again. Any other file left out still holds them.
//
// Mutations, each red: hold removals for such a text; rank it with the others.
func TestAFullSetLetsWhatItsHarnessWritesAgainGo(t *testing.T) {
	t.Parallel()
	const at = "state.sqlite"
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	text := func(i int, base, captured *string) executorkeep.FileChange {
		f := memory(fmt.Sprintf("of/texts/%04d.md", i), base, captured)
		f.Rebuilt = true
		return f
	}
	was := storeBytes(1 << 10)
	held := executorkeep.HarnessSetMaxFiles - 1
	turn := func(base, content []byte, files ...executorkeep.FileChange) executordomain.HarnessResult {
		f := storeChange(at, content, sealStore(t, objects, at, content))
		if base != nil {
			f.Base = storeBase(base)
		}
		ran := turnOf(newTurnID(), append(files, f)...)
		ran.Together = []executorkeep.Together{{Path: at, Digest: f.Digest, With: []string{"of"}}}
		res := applyTurn(t, w, ran)
		n.drain()
		return res
	}
	var full []executorkeep.FileChange
	for i := range held {
		full = append(full, text(i, nil, some("n")))
	}
	if res := turn(nil, was, full...); !res.LeftOut.Empty() {
		t.Fatalf("the premise: the full set left out %+v", res.LeftOut)
	}
	for run := range 2 {
		now, last := storeBytes((run+2)<<10), held+10*run
		res := turn(was, now, text(2*run, some("n"), nil), text(2*run+1, some("n"), nil),
			text(last, nil, some("n")), text(last+1, nil, some("n")), text(last+2, nil, some("\xff")),
			memory(fmt.Sprintf("of/z-%d.md", run), nil, some("kept")))
		was = now
		set := harnessSet(t, n)
		_, stale := fileIn(set, fmt.Sprintf("of/texts/%04d.md", 2*run+1))
		_, first := fileIn(set, fmt.Sprintf("of/texts/%04d.md", last))
		_, note := fileIn(set, fmt.Sprintf("of/z-%d.md", run))
		if f, _ := fileIn(set, at); f.Digest != executorkeep.FileDigest(string(now)) || stale || !first || !note {
			t.Errorf("turn %d: the set holds the store %s, a text it removed: %v, its first new one: %v, its note: %v",
				run, f.Digest, stale, first, note)
		}
		if len(res.LeftOut.Files) != 2 || slices.ContainsFunc(res.LeftOut.Files,
			func(f executorkeep.LeftOut) bool { return f.Why != executorkeep.LeftRebuilt }) {
			t.Errorf("turn %d left out %+v, want its last two texts as %s", run, res.LeftOut.Files, executorkeep.LeftRebuilt)
		}
	}
	res := turn(was, storeBytes(9<<10), text(100, some("n"), nil), memory("of/a.md", nil, some("\xff")))
	if _, held := fileIn(harnessSet(t, n), "of/texts/0100.md"); !held ||
		!slices.Contains(res.LeftOut.Files, executorkeep.LeftOut{Path: "of/texts/0100.md", Why: executorkeep.LeftRemovalHeld}) {
		t.Errorf("beside a note not kept the turn's removal is held: %v, and %+v named", held, res.LeftOut.Files)
	}
}

// A TURN NAMES EACH STORE WITH FILES OF ITS OWN or is refused, before anything is
// written: a store kept with itself, or with nothing, would say of no file when
// it is kept.
//
// Mutation: take any of them.
func TestATurnKeptWithNoStoreOfItsFilesIsRefused(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	many := slices.Repeat([]executorkeep.Together{{Path: "s.sqlite", With: []string{"of"}}}, executorkeep.TogetherMax+1)
	for name, together := range map[string][]executorkeep.Together{
		"no path":            {{With: []string{"of"}}},
		"a path outside":     {{Path: "../s.sqlite", With: []string{"of"}}},
		"no digest":          {{Path: "s.sqlite", Digest: "x", With: []string{"of"}}},
		"nothing with it":    {{Path: "s.sqlite"}},
		"a file outside":     {{Path: "s.sqlite", With: []string{"/of"}}},
		"itself":             {{Path: "of/s.sqlite", With: []string{"of"}}},
		"the second of them": {many[0], {Path: "t.sqlite"}},
		"too many":           many,
	} {
		turn := turnOf(newTurnID(), memory("a.md", nil, some("a")))
		turn.Together = together
		if _, err := w.ApplyHarnessTurn(t.Context(), engineCall(), turn); err == nil {
			t.Errorf("%s: the turn was taken", name)
		}
	}
}
