package executordomain

import (
	"bytes"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/logging"
)

// A RECORD OF A TEXT NO READER COULD TRUST IS REFUSED, by the writer and by every
// node applying it: one that is not what its digest names, at no path, past its
// bound, named twice, kept and dropped at once, of no turn, or kept or lost again by
// a person's delete.
//
// Mutation: drop any of the checks, and its case is taken.
func TestAMalformedUnmergedTextIsRefused(t *testing.T) {
	t.Parallel()
	text := func(path, content string) HarnessUnmerged {
		return HarnessUnmerged{Path: path, Kind: executorkeep.FileMemory, Digest: executorkeep.FileDigest(content),
			Size: int64(len(content)), Content: content, Turn: "t1"}
	}
	good := text("memory/a.md", "one run's")
	other, unkind := good, good
	other.Content, unkind.Kind = "another's", "novel"
	record := func(change func(p *HarnessFiles)) HarnessFiles {
		turn := executorkeep.TurnProvenance{Turn: newTurn()}
		p := HarnessFiles{Handle: "ana", Harness: "claude-code", Turn: &turn, Unmerged: []HarnessUnmerged{good}}
		change(&p)
		return p
	}
	if err := harnessWellFormed(OpHarnessApply, record(func(*HarnessFiles) {})); err != nil {
		t.Fatalf("the premise: a well-formed text is refused: %v", err)
	}
	for name, tc := range map[string]struct {
		op     OpKind
		change func(p *HarnessFiles)
	}{
		"not its digest's": {OpHarnessApply, func(p *HarnessFiles) { p.Unmerged[0] = other }},
		"of no known kind": {OpHarnessApply, func(p *HarnessFiles) { p.Unmerged[0] = unkind }},
		"at no path":       {OpHarnessApply, func(p *HarnessFiles) { p.Unmerged[0] = text("../a.md", "x") }},
		"empty":            {OpHarnessApply, func(p *HarnessFiles) { p.Unmerged[0] = text("memory/a.md", "") }},
		"past a record":    {OpHarnessApply, func(p *HarnessFiles) { p.Unmerged[0] = text("a", strings.Repeat("a", HarnessInlineMaxBytes+1)) }},
		"named twice":      {OpHarnessApply, func(p *HarnessFiles) { p.Unmerged = append(p.Unmerged, good) }},
		"kept and dropped": {OpHarnessApply, func(p *HarnessFiles) { p.UnmergedGone = []HarnessUnmergedText{good.key()} }},
		"of no turn":       {OpHarnessApply, func(p *HarnessFiles) { p.Unmerged[0].Turn = "" }},
		"kept by a delete": {OpHarnessRemove, func(p *HarnessFiles) { p.Remove = []string{"memory/b.md"} }},
		"lost again too":   {OpHarnessApply, func(p *HarnessFiles) { p.UnmergedAgain = []HarnessUnmergedText{good.key()} }},
		"lost again by a delete": {OpHarnessRemove, func(p *HarnessFiles) {
			p.Turn, p.Unmerged, p.Remove = nil, nil, []string{"memory/b.md"}
			p.UnmergedAgain = []HarnessUnmergedText{good.key()}
		}},
		"yielded, not dropped": {OpHarnessApply, func(p *HarnessFiles) { p.UnmergedYielded = []HarnessUnmergedText{good.key()} }},
		"more than a set's":    {OpHarnessApply, func(p *HarnessFiles) { p.UnmergedGone = make([]HarnessUnmergedText, executorkeep.HarnessUnmergedMax+1) }},
	} {
		if err := harnessWellFormed(tc.op, record(tc.change)); !errors.Is(err, ErrInvalid) {
			t.Errorf("a text %s: %v; want it refused", name, err)
		}
	}
}

// A TEXT IS THE TURN'S IT NAMES, which need not be the record's: that turn's
// provenance stays for it once no entry names the turn, and a record whose text names
// a turn the set does not know writes nothing, and is named in the log.
//
// Mutations, each red: give every text the record's turn; forget a turn a text alone
// names; apply a text of a turn nobody can read; skip that record without a word.
func TestAnUnmergedTextIsTheTurnsItNames(t *testing.T) {
	var logs bytes.Buffer
	logging.Configure(slog.LevelInfo, logging.FormatText, &logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatText, os.Stderr) })
	e := newEstate(t)
	apply := func(turn executorkeep.TurnProvenance, says string, texts ...HarnessUnmerged) int {
		_, rows := e.apply(HarnessSubject("ana", "claude-code"), OpHarnessApply, harnessScope("ana"),
			HarnessFiles{Handle: "ana", Harness: "claude-code", Turn: &turn, Unmerged: texts,
				Put: []HarnessPut{{Path: "a.md", Kind: executorkeep.FileMemory, Format: executorkeep.WholeFile.Name(),
					Digest: executorkeep.FileDigest(says), Size: int64(len(says)), Content: says,
					Entries: []HarnessEntries{{Turn: turn.Turn, Keys: []string{""}}}}}})
		return rows
	}
	text := func(turn, says string) HarnessUnmerged {
		return HarnessUnmerged{Path: "a.md", Kind: executorkeep.FileMemory, Digest: executorkeep.FileDigest(says),
			Size: int64(len(says)), Content: says, Turn: turn}
	}
	first, second := executorkeep.TurnProvenance{Turn: "first", Outside: true}, executorkeep.TurnProvenance{Turn: "second"}
	apply(first, "the first's")
	apply(second, "the second's", text("first", "the first's"))
	if said := logs.String(); strings.Contains(said, "executor_harness_record_skipped") {
		t.Errorf("two records whose turns the set knows were logged as skipped: %q", said)
	}
	if rows, said := apply(second, "the third's", text("nobody", "of nobody")), logs.String(); rows != 0 ||
		!strings.Contains(said, "executor_harness_record_skipped") || !strings.Contains(said, "turn=nobody") {
		t.Errorf("a record whose text names a turn the set does not know wrote %d rows and logged %q; want none, "+
			"and the turn named", rows, said)
	}
	var kept []HarnessUnmerged
	if err := e.db.Read(t.Context(), func(tx *sql.Tx) (err error) {
		kept, err = listHarnessUnmerged(t.Context(), tx, "ana", "claude-code")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(kept) != 1 || kept[0].Turn != "first" || kept[0].Provenance == nil || !kept[0].Provenance.Outside {
		t.Errorf("the set keeps %+v; want the first's text alone, with what that turn read", kept)
	}
}

// A DROP LEAVES A NEWER ROW ALONE: the record that took a text, applied again after a later
// one kept the same words, takes nothing.
//
// Mutation, red: drop the row whatever record kept it.
func TestADropAppliedAgainLeavesALaterText(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	turn, lost := executorkeep.TurnProvenance{Turn: "t"}, HarnessUnmerged{Path: "a.md", Kind: executorkeep.FileMemory,
		Digest: executorkeep.FileDigest("lost"), Size: 4, Content: "lost", Turn: "t"}
	apply := func(gone []HarnessUnmergedText, texts ...HarnessUnmerged) {
		e.apply(HarnessSubject("ana", "claude-code"), OpHarnessApply, harnessScope("ana"),
			HarnessFiles{Handle: "ana", Harness: "claude-code", Turn: &turn, Unmerged: texts,
				UnmergedGone: gone, Put: []HarnessPut{{Path: "a.md", Kind: executorkeep.FileMemory,
					Format: executorkeep.WholeFile.Name(), Digest: executorkeep.FileDigest("s"), Size: 1, Content: "s",
					Entries: []HarnessEntries{{Turn: "t", Keys: []string{""}}}}}})
	}
	holds := func(what string, want int) {
		t.Helper()
		var kept []HarnessUnmerged
		if err := e.db.Read(t.Context(), func(tx *sql.Tx) (err error) {
			kept, err = listHarnessUnmerged(t.Context(), tx, "ana", "claude-code")
			return err
		}); err != nil || len(kept) != want {
			t.Fatalf("%s: the set keeps %+v (%v); want %d texts", what, kept, err, want)
		}
	}
	apply(nil, lost)
	before := e.seq
	apply([]HarnessUnmergedText{lost.key()})
	holds("the premise, dropped", 0)
	apply(nil, lost)
	last := e.seq
	e.seq = before
	apply([]HarnessUnmergedText{lost.key()})
	e.seq = last
	holds("the drop applied again", 1)
}
