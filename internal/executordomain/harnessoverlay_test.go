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
	"github.com/crewlet/crewlet/internal/statelog"
)

// overlayOf is an overlay of ana's Claude Code set as n holds it, by a clock that
// reads now.
func overlayOf(t *testing.T, n *writeNode, objects *executordomain.SessionStore, now time.Time) (
	*executordomain.HarnessOverlay, error) {
	t.Helper()
	instants, err := n.reader().HarnessInstants(t.Context(), "ana", "claude-code",
		statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		t.Fatalf("read when ana's files were changed: %v", err)
	}
	return executordomain.NewHarnessOverlay(harnessSet(t, n), instants, objects, objects.HarnessKeyID(), now)
}

// told is what a set says of each file, content and entries' turns with it: all a
// box and the next merge see.
func told(t *testing.T, objects *executordomain.SessionStore, set executordomain.HarnessSet) []string {
	t.Helper()
	var out []string
	for _, f := range set.Files {
		content := f.Content
		if f.Binary {
			content = f.Object.Key.String()
		} else if !f.Inline {
			var err error
			if content, err = objects.OpenHarnessFile(t.Context(), f); err != nil {
				t.Fatalf("open %q: %v", f.Path, err)
			}
		}
		var entries []string
		for _, e := range f.Entries {
			entries = append(entries, e.Key+"="+e.Turn)
		}
		out = append(out, fmt.Sprintf("%s %s %s %d %d exec=%v unloaded=%v binary=%v %v %s", f.Path, f.Kind, f.Format,
			f.Size, f.KeptBytes, f.Executable, f.Unloaded, f.Binary, entries, executorkeep.FileDigest(content)))
	}
	return out
}

// THE OVERLAY IS WHAT THE DRAIN THEN STORES, turn after turn: each capture that
// waited laid over the set in memory leaves every file, content, entry and
// left-out the log's own apply of it leaves, whatever a person and other turns did
// since it was filed, at the set's bounds, for a file past a record's inline room
// and a database with the files kept with it, and with any one of the captures passed.
//
// Mutations, each red: judge a laid capture as one in order; land each at the
// filing's instant; forget what a file the set lost was as of; keep the stored
// file's entries; count a kept file at its plain size; lay it without the bounds; land
// it by this node's clock alone; keep a refused database's files.
func TestTheOverlayIsWhatTheDrainStores(t *testing.T) {
	t.Parallel()
	line := func(name, said string) string { return "- [" + name + "](" + name + ".md) — " + said + "\n" }
	index := func(base, captured *string) executorkeep.FileChange {
		return change("MEMORY.md", executorkeep.ClaudeMemoryIndex, base, captured)
	}
	given := some(line("a", "given") + line("b", "given") + line("c", "given"))
	wide := some(strings.Repeat("wide ", executordomain.HarnessInlineMaxBytes/4))
	wider := some(*wide + "and wider")
	unloaded := func(name string, size int) executorkeep.FileChange {
		f := memory("notes/"+name+".md", nil, some(strings.Repeat(name[:1], size)))
		f.Unloaded = true
		return f
	}
	script := func(base, captured *string, executable bool) executorkeep.FileChange {
		f := memory("run.sh", base, captured)
		f.Executable = executable
		if f.Base != nil {
			f.Base.Executable = !executable
		}
		return f
	}
	const db = "memory/state.sqlite"
	of := func(size int) executorkeep.Together {
		return executorkeep.Together{Path: db, Digest: executorkeep.FileDigest(string(storeBytes(size))), With: []string{"of"}}
	}
	for name, c := range map[string]struct {
		stored  func(*testing.T, *executordomain.SessionStore) []executorkeep.FileChange
		since   func(*testing.T, *executordomain.Writer) // done after every capture was filed
		waiting func(*testing.T, *executordomain.SessionStore) [][]executorkeep.FileChange
		kept    []executorkeep.Together // the store files of each capture mean nothing without
		behind  time.Duration           // how far this node's clock is, and twice what the filings are
	}{
		"text": {
			stored: func(*testing.T, *executordomain.SessionStore) []executorkeep.FileChange {
				return []executorkeep.FileChange{index(nil, given), memory("a.md", nil, some("a")), memory("b.md", nil, some("b")),
					memory("c.md", nil, some("c")), script(nil, some("true"), false)}
			},
			since: func(t *testing.T, w *executordomain.Writer) {
				if _, err := w.RemoveHarnessFile(t.Context(), personDelete("c.md", ""), "ana", "claude-code", "c.md", nil); err != nil {
					t.Fatalf("the person's delete: %v", err)
				}
			},
			waiting: func(*testing.T, *executordomain.SessionStore) [][]executorkeep.FileChange {
				first := some(line("a", "first") + line("c", "given") + line("d", "first"))
				second := some(line("a", "second") + line("c", "second") + line("d", "first"))
				return [][]executorkeep.FileChange{
					{index(given, first), memory("b.md", some("b"), nil), memory("d.md", nil, some("d"))},
					{index(first, second), memory("wide.md", nil, wide), script(some("true"), some("true"), true)},
					{memory("a.md", some("a"), some("third")), memory("c.md", some("c"), some("third"))},
					{memory("a.md", some("a"), some("another")), memory("wide.md", wide, wider)},
					{memory("b.md", nil, some("again")), memory("d.md", some("d"), nil)},
					{index(given, some(line("a", "given")+line("b", "sixth"))), memory("d.md", nil, some("back"))},
				}
			},
		},
		"an index removed, then written by runs given it": {
			stored: func(*testing.T, *executordomain.SessionStore) []executorkeep.FileChange {
				return []executorkeep.FileChange{index(nil, given), memory("a.md", nil, some("a"))}
			},
			since: func(*testing.T, *executordomain.Writer) {},
			waiting: func(*testing.T, *executordomain.SessionStore) [][]executorkeep.FileChange {
				return [][]executorkeep.FileChange{
					{index(given, nil)},
					{index(given, some(line("a", "second")+line("b", "given")+line("c", "given")))},
					{index(given, some(line("a", "given")+line("b", "third")+line("c", "given")))},
				}
			},
		},
		"at the bounds": {
			stored: func(*testing.T, *executordomain.SessionStore) []executorkeep.FileChange {
				files := []executorkeep.FileChange{index(nil, given), memory("a.md", nil, some("a"))}
				for i := range 16 {
					files = append(files, unloaded(fmt.Sprintf("%c-old", 'a'+i), 120<<10))
				}
				return files
			},
			since: func(*testing.T, *executordomain.Writer) {},
			waiting: func(*testing.T, *executordomain.SessionStore) [][]executorkeep.FileChange {
				big := func(name string, kib int) executorkeep.FileChange {
					return memory(name, nil, some(strings.Repeat("x", kib<<10)))
				}
				return [][]executorkeep.FileChange{
					{big("one.md", 200), big("two.md", 200)},
					{big("three.md", 250), unloaded("z-new", 100<<10)},
					{big("four.md", 250), big("five.md", 250), index(given, some(line("a", "third")))},
					{big("six.md", 250), big("seven.md", 250), big("eight.md", 250), big("nine.md", 250)},
				}
			},
		},
		"at the bounds, by a clock behind the log's": {
			stored: func(*testing.T, *executordomain.SessionStore) []executorkeep.FileChange {
				return []executorkeep.FileChange{memory("a.md", nil, some("a"))}
			},
			since: func(t *testing.T, w *executordomain.Writer) {
				var files []executorkeep.FileChange
				for i := range 16 {
					files = append(files, unloaded(fmt.Sprintf("%c-old", 'a'+i), 120<<10))
				}
				applyTurn(t, w, turnOf(newTurnID(), files...))
			},
			waiting: func(*testing.T, *executordomain.SessionStore) [][]executorkeep.FileChange {
				return [][]executorkeep.FileChange{{unloaded("z-new", 60<<10)},
					{memory("big.md", nil, some(strings.Repeat("x", 250<<10)))}}
			},
			behind: time.Hour,
		},
		"a database": {
			stored: func(t *testing.T, objects *executordomain.SessionStore) []executorkeep.FileChange {
				return []executorkeep.FileChange{storeChange(db, storeBytes(1<<10), sealStore(t, objects, db, storeBytes(1<<10)))}
			},
			since: func(*testing.T, *executordomain.Writer) {},
			waiting: func(t *testing.T, objects *executordomain.SessionStore) [][]executorkeep.FileChange {
				after := func(base, size int) executorkeep.FileChange {
					f := storeChange(db, storeBytes(size), sealStore(t, objects, db, storeBytes(size)))
					f.Base = storeBase(storeBytes(base))
					return f
				}
				return [][]executorkeep.FileChange{
					{after(1<<10, 2<<10), memory("n.md", nil, some("n")), memory("of/n.md", nil, some("n"))},
					{after(2<<10, 3<<10), memory("of/o.md", nil, some("o"))},
					{after(1<<10, 4<<10), memory("m.md", nil, some("m")), memory("of/m.md", nil, some("m"))}}
			},
			kept: []executorkeep.Together{of(2 << 10), of(3 << 10), of(4 << 10)},
		},
	} {
		objects, _ := sessionStore(t, "k1")
		for passed := -1; passed < len(c.waiting(t, objects)); passed++ {
			t.Run(fmt.Sprintf("%s, passing %d", name, passed), func(t *testing.T) {
				t.Parallel()
				n := newWriteNode(t, openExecutorLog(t), "node-a")
				objects, _ := sessionStore(t, "k1")
				w := harnessWriter(t, n, objects)
				applyTurn(t, w, turnOf(newTurnID(), c.stored(t, objects)...))
				waiting := c.waiting(t, objects)
				filed := time.Now().Add(-c.behind / 2)
				c.since(t, w)
				overlay, err := overlayOf(t, n, objects, time.Now().Add(-c.behind))
				if err != nil {
					t.Fatal(err)
				}
				if got, want := told(t, objects, overlay.Set()), told(t, objects, harnessSet(t, n)); !slices.Equal(got, want) {
					t.Fatalf("with nothing laid the set is\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
				}
				for i, files := range waiting {
					if i == passed {
						continue
					}
					turn := filedAt(turnOf(newTurnID(), files...), filed.Add(time.Duration(i)*time.Microsecond))
					if c.kept != nil {
						turn.Together = c.kept[i : i+1]
					}
					left, err := overlay.Lay(t.Context(), engineCall(), turn)
					if err != nil {
						t.Fatalf("lay capture %d: %v", i, err)
					}
					applied := applyTurn(t, w, turn)
					if !slices.Equal(left.Files, applied.LeftOut.Files) || left.More != applied.LeftOut.More {
						t.Errorf("laying capture %d left out %+v, and applying it %+v", i, left, applied.LeftOut)
					}
					if got, want := told(t, objects, overlay.Set()), told(t, objects, harnessSet(t, n)); !slices.Equal(got, want) {
						t.Fatalf("with capture %d laid the set is\n%s\nand the log stores\n%s", i, strings.Join(got, "\n"),
							strings.Join(want, "\n"))
					}
				}
			})
		}
	}
}

// A CAPTURE APPLIED BETWEEN THE TWO READS IS IN BOTH, and laid over the set that
// holds it changes nothing while nobody changed what it left.
func TestACaptureTheSetHoldsAlreadyIsLaidOverItUnchanged(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	line := func(name, said string) string { return "- [" + name + "](" + name + ".md) — " + said + "\n" }
	given, left := line("a", "given")+line("b", "given"), line("a", "mine")+line("c", "mine")
	applyTurn(t, w, turnOf(newTurnID(), change("MEMORY.md", executorkeep.ClaudeMemoryIndex, nil, &given),
		memory("b.md", nil, some("b"))))
	turn := filedAt(turnOf(newTurnID(), change("MEMORY.md", executorkeep.ClaudeMemoryIndex, &given, &left),
		memory("b.md", some("b"), nil), memory("c.md", nil, some("c"))), time.Now())
	applyTurn(t, w, turn)
	overlay, err := overlayOf(t, n, objects, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = overlay.Lay(t.Context(), engineCall(), turn); err != nil {
		t.Fatal(err)
	}
	if got, want := told(t, objects, overlay.Set()), told(t, objects, harnessSet(t, n)); !slices.Equal(got, want) {
		t.Errorf("laid again it leaves\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A SET AND INSTANTS OF TWO STATES OF IT MAKE NO OVERLAY: a file written again,
// added or removed between the reads is told. Mutations, each red: compare no
// version; make it of the count alone; make it of the last position alone.
func TestAnOverlayRefusesASetWrittenBetweenItsReads(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]executorkeep.FileChange{
		"written again": memory("a.md", some("a"), some("another")),
		"added":         memory("b.md", nil, some("b")),
		"removed":       memory("a.md", some("a"), nil),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			applyTurn(t, w, turnOf(newTurnID(), memory("a.md", nil, some("a"))))
			applyTurn(t, w, turnOf(newTurnID(), memory("z.md", nil, some("written last"))))
			before := harnessSet(t, n)
			applyTurn(t, w, turnOf(newTurnID(), change))
			instants, err := n.reader().HarnessInstants(t.Context(), "ana", "claude-code",
				statelog.Freshness{Level: statelog.ReadStale})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = executordomain.NewHarnessOverlay(before, instants, objects, "k1", time.Now()); !errors.Is(err,
				executordomain.ErrHarnessMoved) {
				t.Errorf("the overlay answered %v, want that the set moved", err)
			}
		})
	}
}

// WHAT THE WRITER WOULD REFUSE IS NOT LAID, and nothing of it: a database the
// object store does not hold, a format of a newer build, and a job from before its
// seat was removed. Mutations, each red: ask the store nothing; judge no removal.
func TestWhatTheWriterWouldRefuseIsNotLaid(t *testing.T) {
	t.Parallel()
	const db = "memory/state.sqlite"
	for name, c := range map[string]struct {
		removed bool
		turn    func(*testing.T, *executordomain.SessionStore) executorkeep.FileChange
		want    error
	}{
		"its database is not held": {false, func(t *testing.T, objects *executordomain.SessionStore) executorkeep.FileChange {
			sealed := sealStore(t, objects, db, storeBytes(1<<10))
			sealed.Object.Key = objstore.KeyAt(writerClock)
			return storeChange(db, storeBytes(1<<10), sealed)
		}, executordomain.ErrObjectNotHeld},
		"a newer build's format": {false, func(*testing.T, *executordomain.SessionStore) executorkeep.FileChange {
			f := memory("x.md", nil, some("x"))
			f.Format = "of_a_newer_build"
			return f
		}, executordomain.ErrUnknownFormat},
		"its seat was removed": {true, func(*testing.T, *executordomain.SessionStore) executorkeep.FileChange {
			return memory("x.md", nil, some("x"))
		}, executordomain.ErrSeatRemoved},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			call := engineCall()
			call.OpID = statelog.NewOpID(time.Now().Add(-time.Minute), "executor")
			if c.removed {
				if _, err := n.writer.DeleteSeat(t.Context(), engineCall(), "ana"); err != nil {
					t.Fatalf("remove the seat: %v", err)
				}
			}
			applyTurn(t, harnessWriter(t, n, objects), turnOf(newTurnID(), memory("a.md", nil, some("a"))))
			overlay, err := overlayOf(t, n, objects, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			turn := filedAt(turnOf(newTurnID(), memory("beside.md", nil, some("b")), c.turn(t, objects)), time.Now())
			if _, err = overlay.Lay(t.Context(), call, turn); !errors.Is(err, c.want) {
				t.Errorf("laying it answered %v, want %v", err, c.want)
			}
			if got, want := told(t, objects, overlay.Set()), told(t, objects, harnessSet(t, n)); !slices.Equal(got, want) {
				t.Errorf("refused it left\n%s\nwant the set as it was\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}
