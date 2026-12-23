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
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// lines is a change of path, a file of entries, from base.
func lines(path string, base, captured *string) executorkeep.FileChange {
	return change(path, executorkeep.ClaudeMemoryIndex, base, captured)
}

// alter runs one statement on n's rows, outside its log.
func alter(t *testing.T, n *writeNode, statement string, args ...any) {
	t.Helper()
	if err := n.db.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), statement, args...)
		return err
	}); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// removedLater has n keep count more removed files, each gone after everything n
// holds, the newest first where backwards.
func removedLater(t *testing.T, n *writeNode, from time.Time, count int, backwards bool) {
	t.Helper()
	if err := n.db.Tx(t.Context(), func(tx *sql.Tx) error {
		for i := range count {
			if backwards {
				i = count - 1 - i
			}
			if _, err := tx.ExecContext(t.Context(), `INSERT INTO executor_harness_removals
				(agent_handle, harness, path, as_of) VALUES ('ana', 'claude-code', ?, ?)`,
				fmt.Sprintf("later/%03d.md", i), store.EncodeTime(from.Add(time.Duration(i)*time.Second))); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("keep %d removals: %v", count, err)
	}
}

// deletes is a person deleting the file at path.
func deletes(t *testing.T, w *executordomain.Writer, path string) {
	t.Helper()
	if _, err := w.RemoveHarnessFile(t.Context(), personDelete(path, ""), "ana", "claude-code", path, nil); err != nil {
		t.Fatalf("the person's delete of %s: %v", path, err)
	}
}

// names reports whether res left path out as changed meanwhile, and nothing else.
func names(res executordomain.HarnessResult, path string) bool {
	return len(res.LeftOut.Files) == 1 && res.LeftOut.Files[0].Path == path &&
		res.LeftOut.Files[0].Why == executorkeep.LeftChangedMeanwhile
}

// A FILE GONE STAYS GONE WHERE NOTHING SAYS WHEN IT WENT, and is named, whatever
// lost the instant: an older build that removed it, the horizon, the bound. What
// the capture adds lands all the same. With the instant kept, a file gone before
// the filing is written back, as in order.
//
// Mutations, each red: read no instant as never removed; drop none past the
// horizon; drop none past the bound.
func TestAFileGoneWithNoInstantStaysGone(t *testing.T) {
	t.Parallel()
	base := saidLines("given", "given")
	for name, lose := range map[string]func(*testing.T, *writeNode, *executordomain.Writer){
		"kept": nil,
		"an older build removed it": func(t *testing.T, n *writeNode, _ *executordomain.Writer) {
			alter(t, n, `DELETE FROM executor_harness_removals`)
		},
		"past the horizon": func(t *testing.T, n *writeNode, w *executordomain.Writer) {
			alter(t, n, `UPDATE executor_harness_removals SET as_of = ?`,
				store.EncodeTime(time.Now().Add(-statelog.MintHorizon-time.Hour)))
			deletes(t, w, "g.md")
		},
		"past the bound": func(t *testing.T, n *writeNode, w *executordomain.Writer) {
			removedLater(t, n, takenNow(t, n), executorkeep.HarnessSetMaxRemovals-1, false)
			deletes(t, w, "g.md")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			applyTurn(t, w, turnOf(newTurnID(), lines("f.md", nil, base), memory("g.md", nil, some("g"))))
			deletes(t, w, "f.md")
			if lose != nil {
				lose(t, n, w)
			}
			if _, kept := asOfRows(t, n)["removal f.md"]; kept != (lose == nil) {
				t.Fatalf("the premise: the set keeps when f.md went %v", kept)
			}
			res := applyTurn(t, w, filedAt(turnOf(newTurnID(), lines("f.md", base, saidLines("mine", "given")),
				lines("new.md", nil, saidLines("added", ""))), takenNow(t, n)))
			if got := contentOf(t, n, "new.md"); got != *saidLines("added", "") {
				t.Errorf("the file the capture made holds %q; want it landed", got)
			}
			got := contentOf(t, n, "f.md")
			if lose == nil {
				if !strings.Contains(got, "mine") || !res.LeftOut.Empty() {
					t.Errorf("f.md holds %q, %+v left out; want the run's line written back", got, res.LeftOut)
				}
				return
			}
			if got != "" || !names(res, "f.md") {
				t.Errorf("f.md holds %q, %+v left out; want it gone and named", got, res.LeftOut)
			}
		})
	}
}

// PAST THE BOUND EVERY NODE DROPS THE SAME, the oldest instant first and of one
// instant the first by path, whatever order its rows were written in: a turn that
// removes several files at once meets the bound at one instant. Mutations, each
// red: drop by path alone; drop the last by path; keep one more.
func TestEveryNodeDropsTheSameRemovals(t *testing.T) {
	t.Parallel()
	log := openExecutorLog(t)
	n, other := newWriteNode(t, log, "node-a"), newWriteNode(t, log, "node-b")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	paths := []string{"x1.md", "x2.md", "x3.md", "x4.md"}
	made, gone := turnOf(newTurnID()), turnOf(newTurnID())
	for _, path := range paths {
		made.Files = append(made.Files, memory(path, nil, some("x")))
		gone.Files = append(gone.Files, memory(path, some("x"), nil))
	}
	applyTurn(t, w, made)
	other.drain()
	later := time.Now().Add(time.Hour)
	removedLater(t, n, later, executorkeep.HarnessSetMaxRemovals-2, false)
	removedLater(t, other, later, executorkeep.HarnessSetMaxRemovals-2, true)
	applyTurn(t, w, gone)
	other.drain()
	rows := asOfRows(t, n)
	kept := slices.DeleteFunc(slices.Clone(paths), func(path string) bool {
		_, ok := rows["removal "+path]
		return !ok
	})
	removals := 0
	for key := range rows {
		if strings.HasPrefix(key, "removal ") {
			removals++
		}
	}
	if !slices.Equal(kept, paths[2:]) || removals != executorkeep.HarnessSetMaxRemovals {
		t.Errorf("it keeps %d instants, of the four %v; want %d and %v", removals, kept,
			executorkeep.HarnessSetMaxRemovals, paths[2:])
	}
	if got := asOfRows(t, other); !maps.Equal(got, rows) {
		t.Errorf("the other node keeps %d rows and not the same", len(got))
	}
}

// EACH FILE ANSWERS FOR ITSELF. A capture's removal of one file neither hides that
// another went at no known instant, nor makes late a rewrite of it that is not:
// f.md goes after both captures are filed, the first removes g.md, and the second
// rewrote one of the two. Mutation: keep one instant a set.
func TestEachRemovedFileAnswersForItself(t *testing.T) {
	t.Parallel()
	base := saidLines("given", "given")
	for name, c := range map[string]struct {
		unknown  bool // nothing says when f.md went
		rewrites string
		stands   bool // what went stays gone, and is named
	}{
		"the file that went since":              {rewrites: "f.md", stands: true},
		"the same, with no instant":             {unknown: true, rewrites: "f.md", stands: true},
		"the file only a capture ahead removed": {rewrites: "g.md"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			applyTurn(t, w, turnOf(newTurnID(), lines("f.md", nil, base), lines("g.md", nil, base)))
			filed := takenNow(t, n)
			deletes(t, w, "f.md")
			if c.unknown {
				alter(t, n, `DELETE FROM executor_harness_removals`)
			}
			applyTurn(t, w, filedAt(turnOf(newTurnID(), lines("g.md", base, nil)), filed))
			res := applyTurn(t, w, filedAt(turnOf(newTurnID(), lines(c.rewrites, base, saidLines("mine", "given"))),
				filed.Add(time.Microsecond)))
			got := contentOf(t, n, c.rewrites)
			if c.stands && (got != "" || !names(res, c.rewrites)) {
				t.Errorf("%s holds %q, %+v left out; want it gone and named", c.rewrites, got, res.LeftOut)
			}
			if !c.stands && (!strings.Contains(got, "mine") || !res.LeftOut.Empty()) {
				t.Errorf("%s holds %q, %+v left out; want the later capture's line and nothing named", c.rewrites, got,
					res.LeftOut)
			}
		})
	}
}

// A FILE MADE AGAIN HAS AN INSTANT OF ITS OWN, and the one it went at goes: a
// capture filed before both leaves what is there and is named, one filed after
// them is in order. Mutation: keep the removal's row beside the file's.
func TestAFileMadeAgainIsJudgedByItsOwnInstant(t *testing.T) {
	t.Parallel()
	base, again := saidLines("given", "given"), saidLines("", "again")
	for name, after := range map[string]bool{"filed before it went": false, "filed after it was made again": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			applyTurn(t, w, turnOf(newTurnID(), lines("f.md", nil, base)))
			filed := takenNow(t, n)
			deletes(t, w, "f.md")
			applyTurn(t, w, turnOf(newTurnID(), lines("f.md", nil, again)))
			if _, kept := asOfRows(t, n)["removal f.md"]; kept {
				t.Error("the set still keeps when f.md went, which it holds again")
			}
			if after {
				filed = takenNow(t, n)
			}
			res := applyTurn(t, w, filedAt(turnOf(newTurnID(), lines("f.md", base, saidLines("mine", "given"))), filed))
			got := contentOf(t, n, "f.md")
			if !after && (got != *again || !names(res, "f.md")) {
				t.Errorf("it holds %q, %+v left out; want %q and the file named", got, res.LeftOut, *again)
			}
			if after && (got != *saidLines("mine", "again") || !res.LeftOut.Empty()) {
				t.Errorf("it holds %q, %+v left out; want the run's line beside the newer one", got, res.LeftOut)
			}
		})
	}
}

// A CAPTURE THAT MAKES A FILE AGAIN SAYS NOTHING OF WHEN IT WENT where the set does
// not know: what the file lost stays lost to the capture behind it too. Mutation:
// date such a file by the capture's filing.
func TestAFileMadeAgainLateKeepsAnUnknownRemoval(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	base := saidLines("given", "given")
	const added = "- [c](c.md) — ahead\n"
	applyTurn(t, w, turnOf(newTurnID(), lines("f.md", nil, base)))
	filed := takenNow(t, n)
	deletes(t, w, "f.md")
	alter(t, n, `DELETE FROM executor_harness_removals`)
	applyTurn(t, w, filedAt(turnOf(newTurnID(), lines("f.md", base, some(*base+added))), filed))
	res := applyTurn(t, w, filedAt(turnOf(newTurnID(), lines("f.md", base, saidLines("mine", "given"))),
		filed.Add(time.Microsecond)))
	if got := contentOf(t, n, "f.md"); got != added || !names(res, "f.md") {
		t.Errorf("it holds %q, %+v left out; want %q and the file named", got, res.LeftOut, added)
	}
}

// startsFrom has node, which applied nothing, start from n's snapshot: the rows of
// every table a snapshot carries, and the position they are at.
func startsFrom(t *testing.T, node, n *writeNode) {
	t.Helper()
	for _, table := range append(slices.Clone(executordomain.ReproducibleTables), "executor_ops", "statelog_anchor",
		"statelog_cursor") {
		var columns []string
		var held [][]any
		if err := n.db.Read(t.Context(), func(tx *sql.Tx) error {
			rows, err := tx.QueryContext(t.Context(), "SELECT * FROM "+table)
			if err != nil {
				return err
			}
			defer func() { _ = rows.Close() }()
			if columns, err = rows.Columns(); err != nil {
				return err
			}
			for rows.Next() {
				row, into := make([]any, len(columns)), make([]any, len(columns))
				for i := range row {
					into[i] = &row[i]
				}
				if err = rows.Scan(into...); err != nil {
					return err
				}
				held = append(held, row)
			}
			return rows.Err()
		}); err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		insert := "INSERT INTO " + table + " (" + strings.Join(columns, ", ") + ") VALUES (?" +
			strings.Repeat(", ?", len(columns)-1) + ")"
		for _, row := range held {
			alter(t, node, insert, row...)
		}
	}
	node.consumed = n.consumed
	node.waiter.reach(statelog.Position{Stream: executordomain.Domain{}.Stream().Name, Seq: n.consumed})
}

// A NODE STARTED FROM A SNAPSHOT JUDGES LIKE THE ONE IT CAME FROM: it holds the
// instant of every removed file, so its writer leaves gone what went after the
// filing and writes back what went before. Mutation: leave the removals out of the
// tables a snapshot carries.
func TestANodeFromASnapshotJudgesALateCaptureAlike(t *testing.T) {
	t.Parallel()
	log := openExecutorLog(t)
	n := newWriteNode(t, log, "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	base := saidLines("given", "given")
	applyTurn(t, w, turnOf(newTurnID(), lines("f.md", nil, base), lines("g.md", nil, base)))
	deletes(t, w, "g.md")
	filed := takenNow(t, n)
	deletes(t, w, "f.md")
	joined := newWriteNode(t, log, "node-b")
	startsFrom(t, joined, n)
	if got, want := asOfRows(t, joined), asOfRows(t, n); len(want) == 0 || !maps.Equal(got, want) {
		t.Fatalf("it starts with %v, want %v", got, want)
	}
	mine := saidLines("mine", "given")
	res := applyTurn(t, harnessWriter(t, joined, objects), filedAt(turnOf(newTurnID(), lines("f.md", base, mine),
		lines("g.md", base, mine)), filed))
	if f, g := contentOf(t, joined, "f.md"), contentOf(t, joined, "g.md"); f != "" || !strings.Contains(g, "mine") ||
		!names(res, "f.md") {
		t.Errorf("f.md holds %q and g.md %q, %+v left out; want f.md gone and named, g.md written back", f, g, res.LeftOut)
	}
}
