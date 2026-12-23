package executordomain_test

import (
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/store"
)

// asOfRow is one row's instants: the column as written, and what it says.
type asOfRow struct{ column, says int64 }

// asOfRows is when n's rows of ana's Claude Code set say each was last changed
// as of, by table and key.
func asOfRows(t *testing.T, n *writeNode) map[string]asOfRow {
	t.Helper()
	out := map[string]asOfRow{}
	for table, statement := range map[string]string{
		"file":    `SELECT path, as_of, written_at FROM executor_harness_files WHERE agent_handle = 'ana'`,
		"turn":    `SELECT turn_id, as_of, at FROM executor_harness_turns WHERE agent_handle = 'ana'`,
		"removal": `SELECT path, as_of, 0 FROM executor_harness_removals WHERE agent_handle = 'ana'`,
	} {
		err := n.db.Read(t.Context(), func(tx *sql.Tx) error {
			rows, err := tx.QueryContext(t.Context(), statement)
			if err != nil {
				return err
			}
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				var key string
				var column, own int64
				if err = rows.Scan(&key, &column, &own); err != nil {
					return err
				}
				says := column
				if column == 0 {
					says = own
				}
				out[table+" "+key] = asOfRow{column, says}
			}
			return rows.Err()
		})
		if err != nil {
			t.Fatalf("read the set's %s instants: %v", table, err)
		}
	}
	return out
}

// takenNow is an instant after every change n's rows hold and before the next.
func takenNow(t *testing.T, n *writeNode) time.Time {
	t.Helper()
	var last int64
	for _, row := range asOfRows(t, n) {
		last = max(last, row.says)
	}
	return store.DecodeTime(last + 1)
}

// said is a memory index, or Hermes' memories, of the entries a and b saying
// what is given, less one given nothing, and nil for neither.
type said func(a, b string) *string

func saidIn(sep, end, entry string) said {
	return func(a, b string) *string {
		var out []string
		for _, e := range [][2]string{{"a", a}, {"b", b}} {
			if e[1] != "" {
				out = append(out, fmt.Sprintf(entry, e[0], e[1]))
			}
		}
		if out == nil {
			return nil
		}
		return some(strings.Join(out, sep) + end)
	}
}

var (
	saidLines    = saidIn("\n", "\n", "- [%[1]s](%[1]s.md) — %[2]s")
	saidMemories = saidIn("\n§\n", "", "%s is %s")
)

// contentOf is the file's content n holds, empty for none.
func contentOf(t *testing.T, n *writeNode, path string) string {
	t.Helper()
	f, _ := fileIn(harnessSet(t, n), path)
	return f.Content
}

// TWO RUNS FROM ONE BASE LAND ALIKE HOWEVER THEY WAITED: the second's word on an
// entry both rewrote, or the first removed, is the last whether either, both or
// neither waited, though the first removed the file's only entry, and nothing of
// the second is named.
//
// Mutations, each red: hold a late turn to the late rule whatever its take
// followed; date a late record's file, or its removal, by when it lands.
func TestTwoRunsFromOneBaseLandAlikeHoweverTheyWaited(t *testing.T) {
	t.Parallel()
	for _, f := range []struct {
		path   string
		format executorkeep.Format
		of     said
	}{
		{"MEMORY.md", executorkeep.ClaudeMemoryIndex, saidLines},
		{"memories/MEMORY.md", executorkeep.HermesMemoryEntries, saidMemories},
	} {
		for name, c := range map[string]struct{ base, first, second *string }{
			"both rewrote it":                 {f.of("given", "given"), f.of("first", "given"), f.of("second", "given")},
			"the first removed it":            {f.of("given", "given"), f.of("", "given"), f.of("second", "given")},
			"the first removed the only one":  {f.of("given", ""), nil, f.of("second", "")},
			"the first removed the whole set": {f.of("given", "given"), nil, f.of("second", "given")},
		} {
			t.Run(f.format.Name()+", "+name, func(t *testing.T) {
				t.Parallel()
				land := func(firstWaits, secondWaits bool) string {
					n := newWriteNode(t, openExecutorLog(t), "node-a")
					objects, _ := sessionStore(t, "k1")
					w := harnessWriter(t, n, objects)
					applyTurn(t, w, turnOf(newTurnID(), change(f.path, f.format, nil, c.base)))
					first := turnOf(newTurnID(), change(f.path, f.format, c.base, c.first))
					second := turnOf(newTurnID(), change(f.path, f.format, c.base, c.second))
					taken := takenNow(t, n)
					if firstWaits {
						first = filedAt(first, taken)
					}
					applyTurn(t, w, first)
					switch {
					case firstWaits && secondWaits:
						// TAKEN BEFORE THE FIRST LANDED, which its rows may not hide.
						second = filedAt(second, taken.Add(time.Microsecond))
					case secondWaits:
						second = filedAt(second, takenNow(t, n))
					}
					if res := applyTurn(t, w, second); !res.LeftOut.Empty() {
						t.Errorf("first waits %v, second waits %v: the second left out %+v; want nothing", firstWaits,
							secondWaits, res.LeftOut)
					}
					return contentOf(t, n, f.path)
				}
				want := land(false, false)
				if !strings.Contains(want, "second") {
					t.Fatalf("the premise: in order the file holds %q; want the second's word", want)
				}
				for _, waits := range [][2]bool{{true, false}, {false, true}, {true, true}} {
					if got := land(waits[0], waits[1]); got != want {
						t.Errorf("first waits %v, second waits %v: the file holds %q; want %q as in order", waits[0], waits[1],
							got, want)
					}
				}
			})
		}
	}
}

// SOMEBODY ELSE'S CHANGE COUNTS ONLY WHERE IT CAME AFTER THE FILING: of two
// captures from one base that both waited, one filed after a third writer's change
// has the last word on the entry all three rewrote, as in order, and one filed
// before it leaves that change standing, named. What the capture added lands
// either way.
//
// Mutations, each red: hold a late turn to every change since its base; hold it to
// none.
func TestAThirdWritersChangeCountsOnlyAfterTheFiling(t *testing.T) {
	t.Parallel()
	for _, f := range []struct {
		path   string
		format executorkeep.Format
		of     said
		added  string
	}{
		{"MEMORY.md", executorkeep.ClaudeMemoryIndex, saidLines, "- [c](c.md) — added\n"},
		{"memories/MEMORY.md", executorkeep.HermesMemoryEntries, saidMemories, "\n§\nc is added"},
	} {
		for name, between := range map[string]bool{"between the filings": true, "after both": false} {
			t.Run(f.format.Name()+", "+name, func(t *testing.T) {
				t.Parallel()
				n := newWriteNode(t, openExecutorLog(t), "node-a")
				objects, _ := sessionStore(t, "k1")
				w := harnessWriter(t, n, objects)
				base := f.of("given", "given")
				run := func(captured *string) executordomain.HarnessTurn {
					return turnOf(newTurnID(), change(f.path, f.format, base, captured))
				}
				applyTurn(t, w, turnOf(newTurnID(), change(f.path, f.format, nil, base)))
				first := filedAt(run(f.of("first", "given")), takenNow(t, n))
				second := run(some(*f.of("second", "given") + f.added))
				if !between {
					second = filedAt(second, first.FiledAt.Add(time.Microsecond))
				}
				applyTurn(t, w, run(f.of("third", "given")))
				if between {
					second = filedAt(second, takenNow(t, n))
				}
				if res := applyTurn(t, w, first); len(res.LeftOut.Files) != 1 {
					t.Errorf("the first, filed before the change, left out %+v; want its file", res.LeftOut)
				}
				res := applyTurn(t, w, second)
				got := contentOf(t, n, f.path)
				if strings.Contains(got, "second") != between || strings.Contains(got, "first") ||
					!strings.Contains(got, "added") || !between && !strings.Contains(got, "third") {
					t.Errorf("the file holds %q; want the second's word %t, never the first's, and what it added", got, between)
				}
				if res.LeftOut.Empty() != between {
					t.Errorf("the second left out %+v; want its file named %t", res.LeftOut, !between)
				}
			})
		}
	}
}

// WHAT A CAPTURE AHEAD REMOVED STAYS REMOVED WHERE SOMEBODY ELSE CHANGED THE FILE
// AFTER BOTH WERE FILED: a set keeps no instant an entry it lost went at, so the
// later capture's rewrite of it is left out and named, where in order it would
// have landed (ADR-0211). Mutation: write an entry the file no longer holds.
func TestAnEntryACaptureAheadRemovedStaysOutOfAFileChangedSince(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	base := saidLines("given", "given")
	run := func(captured *string) executordomain.HarnessTurn {
		return turnOf(newTurnID(), change("MEMORY.md", executorkeep.ClaudeMemoryIndex, base, captured))
	}
	applyTurn(t, w, turnOf(newTurnID(), change("MEMORY.md", executorkeep.ClaudeMemoryIndex, nil, base)))
	filed := takenNow(t, n)
	applyTurn(t, w, run(saidLines("given", "newer")))
	applyTurn(t, w, filedAt(run(saidLines("", "given")), filed))
	res := applyTurn(t, w, filedAt(run(saidLines("second", "given")), filed.Add(time.Microsecond)))
	if got, want := contentOf(t, n, "MEMORY.md"), *saidLines("", "newer"); got != want || len(res.LeftOut.Files) != 1 {
		t.Errorf("the index holds %q, %+v left out; want %q and the index named", got, res.LeftOut, want)
	}
}

// AN ENTRY IS AS OF THE TURN THAT WROTE IT, NOT OF ITS FILE: where a newer run
// changed another line after two captures were taken, the later capture still has
// the last word on the line both rewrote, and the newer run's line stands.
//
// Mutations, each red: ask the file's instant of every entry; date a late turn's
// provenance by when it lands.
func TestALineACaptureAheadWroteIsJudgedByItsOwnTurn(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	base := saidLines("given", "given")
	line := func(captured *string) executordomain.HarnessTurn {
		return turnOf(newTurnID(), change("MEMORY.md", executorkeep.ClaudeMemoryIndex, base, captured))
	}
	applyTurn(t, w, turnOf(newTurnID(), change("MEMORY.md", executorkeep.ClaudeMemoryIndex, nil, base)))
	taken := takenNow(t, n)
	applyTurn(t, w, line(saidLines("given", "newer")))
	applyTurn(t, w, filedAt(line(saidLines("first", "given")), taken))
	res := applyTurn(t, w, filedAt(line(saidLines("second", "given")), taken.Add(time.Microsecond)))
	if got, want := contentOf(t, n, "MEMORY.md"), *saidLines("second", "newer"); got != want || !res.LeftOut.Empty() {
		t.Errorf("the index holds %q, %+v left out; want %q and nothing", got, res.LeftOut, want)
	}
	res = applyTurn(t, w, filedAt(line(saidLines("given", "older")), taken))
	if got, want := contentOf(t, n, "MEMORY.md"), *saidLines("second", "newer"); got != want || len(res.LeftOut.Files) != 1 {
		t.Errorf("after a capture that rewrote the newer run's line the index holds %q, %+v left out; want %q and the "+
			"index named", got, res.LeftOut, want)
	}
}

// A PERSON'S DELETE STANDS WHERE IT CAME AFTER THE FILING, AND ONLY THERE: a late
// capture that rewrote the entry is named and writes none of it, also once a
// capture ahead of it landed on that file, emptied it or made it again. One
// deleted before the filing is written back, as in order.
//
// Mutations, each red: lower a file's instant to a late record's; date the
// removal of a file by the record alone; make a file again without the instant
// it was removed at.
func TestAPersonsDeleteStandsOnlyAfterTheFiling(t *testing.T) {
	t.Parallel()
	base := saidLines("given", "given")
	line := func(captured *string) executordomain.HarnessTurn {
		return turnOf(newTurnID(), change("MEMORY.md", executorkeep.ClaudeMemoryIndex, base, captured))
	}
	for name, c := range map[string]struct {
		whole bool    // the person deletes the file, not a's line
		ahead *string // what a capture taken earlier left, base for none ahead
		after string  // what the index holds where the delete came after the filing
	}{
		"none ahead":                      {false, base, *saidLines("", "given")},
		"one ahead rewrote another line":  {false, saidLines("given", "ahead"), *saidLines("", "ahead")},
		"one ahead removed the last line": {false, saidLines("given", ""), ""},
		"one ahead made the file again":   {true, some(*base + "- [c](c.md) — ahead\n"), "- [c](c.md) — ahead\n"},
	} {
		for _, before := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, before the filing %v", name, before), func(t *testing.T) {
				t.Parallel()
				n := newWriteNode(t, openExecutorLog(t), "node-a")
				objects, _ := sessionStore(t, "k1")
				w := harnessWriter(t, n, objects)
				applyTurn(t, w, turnOf(newTurnID(), change("MEMORY.md", executorkeep.ClaudeMemoryIndex, nil, base)))
				first := takenNow(t, n)
				var err error
				if c.whole {
					_, err = w.RemoveHarnessFile(t.Context(), personDelete("MEMORY.md", ""), "ana", "claude-code", "MEMORY.md", nil)
				} else {
					_, err = w.RemoveHarnessEntry(t.Context(), personDelete("MEMORY.md", "a.md"), "ana", "claude-code",
						"MEMORY.md", "a.md")
				}
				if err != nil {
					t.Fatalf("the person's delete: %v", err)
				}
				second := first.Add(time.Microsecond)
				if before {
					second = takenNow(t, n)
				}
				if c.ahead != base {
					applyTurn(t, w, filedAt(line(c.ahead), first))
				}
				res := applyTurn(t, w, filedAt(line(saidLines("mine", "given")), second))
				got := contentOf(t, n, "MEMORY.md")
				if before {
					if !strings.Contains(got, "mine") || !res.LeftOut.Empty() {
						t.Errorf("the index holds %q, %+v left out; want the run's line written back", got, res.LeftOut)
					}
					return
				}
				named := []executorkeep.LeftOut{{Path: "MEMORY.md", Why: executorkeep.LeftChangedMeanwhile,
					Size: int64(len(*saidLines("mine", "given")))}}
				if got != c.after || !slices.Equal(res.LeftOut.Files, named) {
					t.Errorf("the index holds %q, %+v left out; want %q and %+v", got, res.LeftOut.Files, c.after, named)
				}
			})
		}
	}
}

// A FILE A LATE RUN REMOVED STANDS WHERE A NEWER RUN WROTE ITS INDEX LINE, and
// the line with it, whether the run removed the line too or its launch's index
// had none; the file is named. It goes where the line was written before the
// filing, was not touched since, or says what the run was given.
//
// Mutations, each red: remove the file whatever names it; let any line of a
// changed index hold its file; hold it for a line the run was given.
func TestAFileALateRunRemovedStandsWithANewerLine(t *testing.T) {
	t.Parallel()
	const path = "a.md"
	both, only := saidLines("given", "given"), saidLines("", "given")
	for name, c := range map[string]struct {
		base   *string
		since  []*string // what each newer run left of the index, in turn
		before int       // how many of them landed before the filing
		mine   *string   // what the late run left of the index, base for no change
		want   string
		stands bool
	}{
		"the line rewritten since": {base: both, since: []*string{saidLines("newer", "given")}, mine: only,
			want: *saidLines("newer", "given"), stands: true},
		"the line added since": {base: only, since: []*string{saidLines("newer", "given")}, mine: only,
			want: *saidLines("newer", "given"), stands: true},
		"the line rewritten before the filing": {base: both, since: []*string{saidLines("newer", "given")}, before: 1,
			mine: only, want: *only},
		"the line rewritten before the filing, another since": {base: both, since: []*string{saidLines("newer", "given"),
			saidLines("newer", "newer")}, before: 1, mine: only, want: *saidLines("", "newer")},
		"another line rewritten since": {base: both, since: []*string{saidLines("given", "newer")}, mine: only,
			want: *saidLines("", "newer")},
		"the line removed and written back": {base: both, since: []*string{only, both}, mine: only, want: *only},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			index := func(base, captured *string) executorkeep.FileChange {
				return change("MEMORY.md", executorkeep.ClaudeMemoryIndex, base, captured)
			}
			applyTurn(t, w, turnOf(newTurnID(), index(nil, c.base), memory(path, nil, some("a note"))))
			taken, was := takenNow(t, n), c.base
			for i, left := range c.since {
				applyTurn(t, w, turnOf(newTurnID(), index(was, left)))
				was = left
				if i+1 == c.before {
					taken = takenNow(t, n)
				}
			}
			mine := turnOf(newTurnID(), memory(path, some("a note"), nil))
			if c.mine != c.base {
				mine.Files = append(mine.Files, index(c.base, c.mine))
			}
			res := applyTurn(t, w, filedAt(mine, taken))
			_, kept := fileIn(harnessSet(t, n), path)
			named := slices.Contains(res.LeftOut.Files, executorkeep.LeftOut{Path: path,
				Why: executorkeep.LeftChangedMeanwhile, Size: int64(len("a note"))})
			if got := contentOf(t, n, "MEMORY.md"); got != c.want || kept != c.stands || named != c.stands {
				t.Errorf("the index holds %q, the file is kept %v, named %v, %+v left out; want %q, kept and named %v", got,
					kept, named, res.LeftOut.Files, c.want, c.stands)
			}
		})
	}
}

// A LATE TURN THAT REMOVED NO FILE READS NO INDEX: one a newer run grew past a
// record's room, in an object this node cannot read, holds up nothing the turn did
// not touch. Mutation: ask every index of every late turn.
func TestALateTurnThatRemovedNothingReadsNoIndex(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	taken := time.Unix(1, 0).UTC()
	big := "- [a](a.md) — " + strings.Repeat("a", executordomain.HarnessInlineMaxBytes) + "\n"
	applyTurn(t, w, turnOf(newTurnID(), change("MEMORY.md", executorkeep.ClaudeMemoryIndex, nil, &big)))
	if f, _ := fileIn(harnessSet(t, n), "MEMORY.md"); f.Object.Key.IsZero() {
		t.Fatal("the premise: the index is no object")
	}
	elsewhere, _ := sessionStore(t, "k1")
	applyTurn(t, harnessWriter(t, n, elsewhere), filedAt(turnOf(newTurnID(), memory("b.md", nil, some("b"))), taken))
	if got := contentOf(t, n, "b.md"); got != "b" {
		t.Errorf("the turn's file holds %q; want it applied", got)
	}
}

// A ROW'S INSTANT IS NEVER LOWERED, AND EVERY NODE HOLDS THE SAME: a turn whose
// second job landed in order stays as of that once its first lands late, its
// file and the one it removed too, a late record's own rows say its filing, and a
// row of an in-order record keeps 0, which reads as when it was written.
//
// Mutations, each red: write a late record's filing over a turn's, a file's or a
// removal's later instant; say an in-order record's own instant in the column;
// date a late record's rows by when it lands.
func TestARowsInstantIsNeverLoweredOnAnyNode(t *testing.T) {
	t.Parallel()
	log := openExecutorLog(t)
	n, other := newWriteNode(t, log, "node-a"), newWriteNode(t, log, "node-b")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	base := saidLines("given", "given")
	index := func(captured *string) executorkeep.FileChange {
		return change("MEMORY.md", executorkeep.ClaudeMemoryIndex, base, captured)
	}
	applyTurn(t, w, turnOf(newTurnID(), change("MEMORY.md", executorkeep.ClaudeMemoryIndex, nil, base),
		memory("x.md", nil, some("x")), memory("y.md", nil, some("y"))))
	taken := takenNow(t, n)
	twice := newTurnID()
	applyTurn(t, w, turnOf(twice, index(saidLines("second", "given")), memory("x.md", some("x"), nil)))
	inOrder := asOfRows(t, n)
	for _, row := range []string{"file MEMORY.md", "turn " + twice} {
		if got := inOrder[row]; got.column != 0 || got.says <= store.EncodeTime(taken) {
			t.Errorf("in order the %s row says %+v; want 0 for its own instant, after %d", row, got, store.EncodeTime(taken))
		}
	}
	alone := newTurnID()
	applyTurn(t, w, filedAt(turnOf(twice, index(saidLines("given", "first")), memory("y.md", some("y"), nil)), taken))
	applyTurn(t, w, filedAt(turnOf(alone, memory("z.md", nil, some("z"))), taken))
	after := asOfRows(t, n)
	for _, row := range []string{"file MEMORY.md", "turn " + twice, "removal x.md"} {
		if got, was := after[row], inOrder[row]; got.says != was.says {
			t.Errorf("a late record moved the %s row from %+v to %+v; want when it was last changed kept", row, was, got)
		}
	}
	if got := after["turn "+alone]; got.says != store.EncodeTime(taken) {
		t.Errorf("a turn that only waited says %+v; want its filing, %d", got, store.EncodeTime(taken))
	}
	other.drain()
	if got := asOfRows(t, other); !maps.Equal(got, after) {
		t.Errorf("the other node's rows say %v; want the first's, %v", got, after)
	}
}
