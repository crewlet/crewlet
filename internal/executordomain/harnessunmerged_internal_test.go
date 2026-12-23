package executordomain

import (
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// A RECORD OF A TEXT NO READER COULD TRUST IS REFUSED, by the writer and by every
// node applying it: one that is not what its digest names, at no path, past its
// bound, named twice, kept and dropped at once, of no turn, or kept by a person's
// delete.
//
// Mutation: drop any of the checks, and its case is taken.
func TestAMalformedUnmergedTextIsRefused(t *testing.T) {
	t.Parallel()
	text := func(path, content string) HarnessUnmerged {
		return HarnessUnmerged{Path: path, Kind: executorkeep.FileMemory, Digest: executorkeep.FileDigest(content),
			Size: int64(len(content)), Content: content}
	}
	good := text("memory/a.md", "one run's")
	other, unkind := good, good
	other.Content, unkind.Kind = "another's", "novel"
	record := func(change func(p *HarnessFiles)) HarnessFiles {
		turn := executorkeep.TurnProvenance{Turn: newTurn()}
		p := HarnessFiles{V: 1, Handle: "ana", Harness: "claude-code", Turn: &turn, Unmerged: []HarnessUnmerged{good}}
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
		"not its digest's":  {OpHarnessApply, func(p *HarnessFiles) { p.Unmerged[0] = other }},
		"of no known kind":  {OpHarnessApply, func(p *HarnessFiles) { p.Unmerged[0] = unkind }},
		"at no path":        {OpHarnessApply, func(p *HarnessFiles) { p.Unmerged[0] = text("../a.md", "x") }},
		"empty":             {OpHarnessApply, func(p *HarnessFiles) { p.Unmerged[0] = text("memory/a.md", "") }},
		"past a record":     {OpHarnessApply, func(p *HarnessFiles) { p.Unmerged[0] = text("a", strings.Repeat("a", HarnessInlineMaxBytes+1)) }},
		"named twice":       {OpHarnessApply, func(p *HarnessFiles) { p.Unmerged = append(p.Unmerged, good) }},
		"kept and dropped":  {OpHarnessApply, func(p *HarnessFiles) { p.UnmergedGone = []HarnessUnmergedText{good.key()} }},
		"of no turn":        {OpHarnessApply, func(p *HarnessFiles) { p.Turn = nil }},
		"kept by a delete":  {OpHarnessRemove, func(p *HarnessFiles) { p.Remove = []string{"memory/b.md"} }},
		"more than a set's": {OpHarnessApply, func(p *HarnessFiles) { p.UnmergedGone = make([]HarnessUnmergedText, executorkeep.HarnessUnmergedMax+1) }},
	} {
		if err := harnessWellFormed(tc.op, record(tc.change)); !errors.Is(err, ErrInvalid) {
			t.Errorf("a text %s: %v; want it refused", name, err)
		}
	}
}
