package executordomain_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// counted is an object store that keeps the path of each harness file it is given,
// and has first run before the first it is given of a plan ([counted.plan]).
type counted struct {
	*executordomain.SessionStore
	puts  []string
	plan  int // how many files each plan uploads, 0 for no first
	first func()
}

func (c *counted) PutHarnessFile(ctx context.Context, handle, harness, path, content string) (
	executorkeep.SealedObject, error) {
	if c.plan > 0 && len(c.puts)%c.plan == 0 {
		c.first()
	}
	c.puts = append(c.puts, path)
	return c.SessionStore.PutHarnessFile(ctx, handle, harness, path, content)
}

// A WRITE OTHERS KEEP LANDING BEFORE ENDS WITHIN ITS UPLOADS' TIME: at three sets of
// text, its capture's among them, or after its plans where they come to less, each
// said as itself and nothing written; and the same turn lands whole once nothing is
// in its way.
//
// Mutations, each red: count no upload; leave the capture's out of the count.
func TestAWriteOvertakenStopsWithinWhatItMayUpload(t *testing.T) {
	t.Parallel()
	paths := []string{"one/MEMORY.md", "two/MEMORY.md"}
	for name, c := range map[string]struct {
		size, puts int
		says       string
	}{
		"its uploads spent": {size: 900_000, puts: 4, says: "one write uploads at most"},
		"its plans spent":   {size: 100_000, puts: 8, says: "over 4 plans"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			plain := harnessWriter(t, n, objects)
			given := "- [given](given.md) — g\n"
			both := func(base *string, captured string) (files []executorkeep.FileChange) {
				for _, path := range paths {
					files = append(files, lines(path, base, &captured))
				}
				return files
			}
			applyTurn(t, plain, turnOf(newTurnID(), both(nil, given)...))
			landed := 0
			overtake := func() {
				landed++
				applyTurn(t, plain, turnOf(newTurnID(), both(&given, given+fmt.Sprintf("- [o%d](o%d.md) — o\n", landed, landed))...))
			}
			overtake()
			mine := "- [mine](mine.md) — " + strings.Repeat("m", c.size) + "\n"
			turn := turnOf(newTurnID(), both(&given, given+mine)...)
			for i := range turn.Files {
				f := &turn.Files[i]
				sealed, err := objects.PutHarnessFile(t.Context(), "ana", "claude-code", f.Path, *f.Captured)
				if err != nil {
					t.Fatal(err)
				}
				f.Captured, f.Object = nil, &sealed
			}
			store := &counted{SessionStore: objects, plan: len(paths), first: overtake}
			_, err := harnessWriter(t, n, store).ApplyHarnessTurn(t.Context(), engineCall(), turn)
			if !errors.Is(err, executordomain.ErrConflict) || !strings.Contains(err.Error(), c.says) || len(store.puts) != c.puts {
				t.Fatalf("the write ended as %v after %d uploads, want a conflict saying %q after %d", err,
					len(store.puts), c.says, c.puts)
			}
			for _, path := range paths {
				if f, _ := fileIn(harnessSet(t, n), path); f.Size > 10_000 {
					t.Errorf("%s holds %d bytes after a write that ended", path, f.Size)
				}
			}
			applyTurn(t, plain, turn)
			for _, path := range paths {
				f, _ := fileIn(harnessSet(t, n), path)
				content, err := objects.OpenHarnessFile(t.Context(), f)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(content, mine) || strings.Count(content, "\n") != 2+landed {
					t.Errorf("%s holds %d lines, the turn's own: %v; want its line beside the %d of the others and the first",
						path, strings.Count(content, "\n"), strings.Contains(content, mine), landed)
				}
			}
		})
	}
}

// A PLAN UPLOADS WHAT ITS RECORD NAMES AND NO MORE: a turn of more files than one
// record names is planned again for each left out, the index another text each time,
// and only the last is uploaded, as is every other file, once.
//
// Mutation, red: upload each file as the record is packed.
func TestAPlanUploadsWhatItsRecordNamesAlone(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	store := &counted{SessionStore: objects}
	var index strings.Builder
	var files []executorkeep.FileChange
	for i := range executorkeep.HarnessSetMaxFiles - 1 {
		name := fmt.Sprintf("%s-%03d.md", strings.Repeat("n", 200), i)
		files = append(files, memory("memory/"+name, nil, some(strings.Repeat("c", 1<<10))))
		fmt.Fprintf(&index, "- [n](%s) — n\n", name)
	}
	files = append(files, lines("memory/MEMORY.md", nil, some(index.String())))
	res := applyTurn(t, harnessWriter(t, n, store), turnOf(newTurnID(), files...))
	if !slices.ContainsFunc(res.LeftOut.Files, func(f executorkeep.LeftOut) bool { return f.Why == executorkeep.LeftNoRoom }) {
		t.Fatalf("the premise: one record names every file, %+v left out", res.LeftOut)
	}
	var kept []string
	for _, f := range harnessSet(t, n).Files {
		if !f.Inline {
			kept = append(kept, f.Path)
		}
	}
	slices.Sort(kept)
	slices.Sort(store.puts)
	if !slices.Equal(store.puts, kept) {
		t.Errorf("%d uploads for %d files kept in an object, want each once", len(store.puts), len(kept))
	}
}
