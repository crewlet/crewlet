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
// meanwhile, by a turn applied first; or deleted, by a person whose delete took
// the files of it, so the set the next launch restores holds neither; or left
// alone by the turn and changed by another; or had no room, of the set or of the
// record; or its take left it out. Where the set holds it, all of the turn is;
// and another store's files, or a file of none, are never held back for it.
//
// Mutations, each red: keep the files whatever became of the store; hold back every
// file for any store; stop at the first store; judge only one the turn changed, or
// before the set's bound; name each as changed meanwhile; hold back a landed one's.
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
