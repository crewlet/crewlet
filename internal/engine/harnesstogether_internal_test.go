package engine

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// WHAT MEANS NOTHING WITHOUT ITS STORE IS NOT KEPT WITHOUT IT: where the store
// the take names cannot be sealed, neither its files nor its removals go on the
// log, each named; sealed, all do.
//
// Mutation: keep the files of a store that was not.
func TestATakeOfOneStoreIsKeptWithItOrNotAtAll(t *testing.T) {
	t.Parallel()
	const at, content, note = "db/state.sqlite", "a store's bytes", "words"
	text := note
	changes := []executorkeep.FileChange{
		{Path: at, Kind: executorkeep.FileMemory, Format: executorkeep.WholeFile.Name(),
			Digest: executorkeep.FileDigest(content), Size: int64(len(content)), Binary: true},
		{Path: "notes/a.md", Kind: executorkeep.FileMemory, Format: executorkeep.WholeFile.Name(),
			Digest: executorkeep.FileDigest(note), Size: int64(len(note)), Captured: &text},
		{Path: "notes/b.md", Kind: executorkeep.FileMemory, Format: executorkeep.WholeFile.Name(),
			Base: &executorkeep.FileBase{Digest: executorkeep.FileDigest("gone")}}}
	c := sandbox.MemoryCapture{Handle: "swe", Harness: "codex", State: executorkeep.TakeFinal, Changes: changes,
		Together: at, Stores: map[string]*sandbox.HarnessStore{at: {Size: int64(len(content)),
			Digest: changes[0].Digest, Open: func(context.Context) (io.ReadCloser, error) {
				return io.NopCloser(strings.NewReader(content)), nil
			}}}}
	for name, refuse := range map[string]error{"sealed": nil, "refused": errors.New("the object store is full")} {
		log := &harnessLog{}
		left, _ := writesOver(log, &harnessSeals{refuse: refuse}, true).ApplyMemory(t.Context(), c)
		kept := 0
		for _, turn := range log.turns {
			kept += len(turn.Files)
		}
		if want := len(changes); refuse == nil && (kept != want || !left.Empty()) ||
			refuse != nil && (kept != 0 || len(left.Files) != want) {
			t.Errorf("%s: %d of %d changes went on the log, %+v left out", name, kept, want, left)
		}
	}
}
