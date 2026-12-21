package executor

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// databaseRow is a harness that keeps a note and a declared store in ~/db.
var databaseRow = memoryStore{State: memoryOn, Root: func(p Paths) string { return p.Home },
	Scopes: []memoryScope{{Dir: "db", Kind: executorkeep.FileMemory}}, Stores: []string{"db/*.sqlite"}}

const declaredAt = "db/state.sqlite"

// memoryRoom is r as a take is handed it.
func (r *storeRoom) memoryRoom(dir string) sandbox.MemoryRoom {
	at := r.place(dir)
	return func(context.Context) (sandbox.SessionSpool, error) {
		return sandbox.SessionSpool{Dir: at.dir, Take: at.take, Give: at.give, Rebuild: at.rebuild}, nil
	}
}

// restoreStored launches databaseRow's harness in box with files.
func restoreStored(t *testing.T, r *Runner, box sandbox.Sandbox, files ...sandbox.HarnessMemoryFile) {
	t.Helper()
	if _, err := r.restoreRow(t.Context(), box, PathsFor(box), sandbox.RunRequest{
		Memory: &sandbox.HarnessMemory{Files: files}}, noSetup, databaseRow); err != nil {
		t.Fatalf("restoring the seat's memory: %v", err)
	}
}

func takeStored(t *testing.T, r *Runner, box sandbox.Sandbox, room sandbox.MemoryRoom) sandbox.MemoryTake {
	t.Helper()
	take, err := r.takeRow(t.Context(), box, []string{storeValue}, room, databaseRow)
	if err != nil {
		t.Fatalf("taking the seat's memory: %v", err)
	}
	return take
}

func storeContent(t *testing.T, s *sandbox.HarnessStore) []byte {
	t.Helper()
	body, err := s.Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = body.Close() }()
	raw, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A DECLARED STORE TRAVELS WITH ITS SEAT'S MEMORY: a take hands it on rebuilt,
// its log replayed and no value of the job's in it, under the size and digest
// of the copy, and names nothing SQLite keeps beside it; the next launch puts
// that copy in the box, no older log left beside it; a box whose run left it
// alone hands nothing back and rebuilds nothing; and one that removed it hands
// back the removal.
//
// Mutations, each red: declare no store, leave its log out, take its -shm as a
// file, digest what the box held, leave an older log beside the restored copy,
// rebuild an untouched store, or drop the removal's Binary.
func TestADeclaredStoreTravelsWithItsSeatsMemory(t *testing.T) {
	t.Parallel()
	r, box, _ := memoryBox(t)
	home := PathsFor(box).Home
	restoreStored(t, r, box)
	put(t, home, declaredAt, storeFixture(t, "wal-only.store"))
	put(t, home, declaredAt+"-wal", storeFixture(t, "wal-only.wal"))
	put(t, home, declaredAt+"-shm", "shared memory")
	room := &storeRoom{}
	take := takeStored(t, r, box, room.memoryRoom(t.TempDir()))
	change, kept := changesByPath(take)[declaredAt], take.Stores[declaredAt]
	if len(take.Changes) != 1 || !take.LeftOut.Empty() || kept == nil {
		t.Fatalf("the take came to %+v with stores %v, want the store alone", take, take.Stores)
	}
	copied := storeContent(t, kept)
	if !change.Binary || change.Format != executorkeep.WholeFile.Name() || change.Captured != nil ||
		change.Digest != executorkeep.FileDigest(string(copied)) || change.Size != int64(len(copied)) {
		t.Errorf("the store came back as %+v, want a binary file of the copy's %d bytes and digest", change, len(copied))
	}
	if rows := rowsOf(t, openStore(t, copied), "t"); len(rows) != 300 {
		t.Errorf("the copy holds %d rows, want the log's 300", len(rows))
	}
	noValueIn(t, "the copy", copied, storeValue)

	if err := os.Remove(filepath.Join(home, declaredAt)); err != nil {
		t.Fatal(err)
	}
	restoreStored(t, r, box, sandbox.HarnessMemoryFile{Path: declaredAt, Store: kept})
	if raw, _ := os.ReadFile(filepath.Join(home, declaredAt)); !bytes.Equal(raw, copied) {
		t.Errorf("the box was given %d bytes, want the copy's %d", len(raw), len(copied))
	}
	if left, _ := filepath.Glob(filepath.Join(home, declaredAt+"?*")); len(left) != 0 {
		t.Errorf("beside the restored store the box holds %v", left)
	}
	rebuilds := len(room.asked)
	if again := takeStored(t, r, box, room.memoryRoom(t.TempDir())); !again.Empty() || len(room.asked) != rebuilds {
		t.Errorf("a store left alone came back as %+v after %d rebuilds, want nothing and none", again,
			len(room.asked)-rebuilds)
	}
	if err := os.Remove(filepath.Join(home, declaredAt)); err != nil {
		t.Fatal(err)
	}
	gone := changesByPath(takeStored(t, r, box, room.memoryRoom(t.TempDir())))[declaredAt]
	if !gone.Removed() || !gone.Binary || gone.Base == nil || gone.Base.Digest != kept.Digest {
		t.Errorf("the removed store came back as %+v, want a store's removal against the copy", gone)
	}
}

// A STORE A TAKE CANNOT KEEP IS NAMED WITH ITS SIZE, ITS LOG'S INCLUDED, and
// costs the seat nothing else: the note beside it is taken, no change of the
// store is handed on, so its stored copy stands, and the room it was set aside
// in is given back.
//
// Mutations, each red: drop the name or the size from what is left out, count
// the store without its log, fail the whole take, or keep what was set aside.
func TestAStoreATakeCannotKeepIsNamedWithItsSize(t *testing.T) {
	t.Parallel()
	noise := strings.Repeat("no database\n", 20)
	for name, c := range map[string]struct {
		files map[string]string
		full  bool
		size  int
	}{
		"no SQLite file": {files: map[string]string{"": noise, "-wal": "log"}, size: len(noise) + 3},
		"a write that did not end": {files: map[string]string{"": storeFixture(t, "wal-only.store"),
			"-journal": "journal"}, size: len(storeFixture(t, "wal-only.store"))},
		"no room on the node": {files: map[string]string{"": storeFixture(t, "wal-only.store")}, full: true,
			size: len(storeFixture(t, "wal-only.store"))},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, _ := memoryBox(t)
			home := PathsFor(box).Home
			restoreStored(t, r, box)
			put(t, home, "db/notes.md", "a note\n")
			for side, content := range c.files {
				put(t, home, declaredAt+side, content)
			}
			room := &storeRoom{}
			at := room.memoryRoom(t.TempDir())
			if c.full {
				at = func(context.Context) (sandbox.SessionSpool, error) { return sandbox.SessionSpool{}, errRoomFull }
			}
			take := takeStored(t, r, box, at)
			want := []executorkeep.LeftOut{{Path: declaredAt, Why: executorkeep.LeftStoreRefused, Size: int64(c.size)}}
			if !slices.Equal(take.LeftOut.Files, want) {
				t.Errorf("the take left out %+v, want %+v", take.LeftOut.Files, want)
			}
			if len(take.Changes) != 1 || take.Changes[0].Path != "db/notes.md" || len(take.Stores) != 0 {
				t.Errorf("the take hands on %+v and stores %v, want the note alone", take.Changes, take.Stores)
			}
			if spool, rebuilt := room.held(); spool != 0 || rebuilt != 0 {
				t.Errorf("the refused store left %d bytes of the spool room and %d of the rebuild room taken", spool, rebuilt)
			}
		})
	}
}

// A STORE THE LAUNCH COULD NOT PUT IN THE BOX WHOLE IS NOT THERE AT ALL, the
// run starting without it, and its take names it so with its stored size and
// takes nothing there: neither what the harness began in its place nor its
// absence, so the seat's stored copy stands.
//
// Mutations, each red: move a short copy into place, leave the half beside it,
// fail the launch, take the store the harness began, or take its absence as a
// removal.
func TestAStoreNotRestoredWholeLeavesTheSeatsCopyStanding(t *testing.T) {
	t.Parallel()
	errGone := errors.New("the object is gone")
	reads := func(r io.Reader, err error) *sandbox.HarnessStore {
		return &sandbox.HarnessStore{Size: 64, Digest: executorkeep.FileDigest(strings.Repeat("s", 64)),
			Open: func(context.Context) (io.ReadCloser, error) { return io.NopCloser(r), err }}
	}
	for name, store := range map[string]*sandbox.HarnessStore{
		"an object gone":       reads(nil, errGone),
		"fewer bytes":          reads(strings.NewReader("half"), nil),
		"a read failing after": reads(io.MultiReader(strings.NewReader(strings.Repeat("s", 64)), failingReader{errGone}), nil),
	} {
		for _, began := range []bool{true, false} {
			r, box, _ := memoryBox(t)
			home := PathsFor(box).Home
			restoreStored(t, r, box, sandbox.HarnessMemoryFile{Path: declaredAt, Store: store})
			if there, _ := filepath.Glob(filepath.Join(home, declaredAt+"*")); len(there) != 0 {
				t.Errorf("%s: the box holds %v, want nothing of the store", name, there)
			}
			if began {
				put(t, home, declaredAt, storeFixture(t, "wal-only.store"))
			}
			take := takeStored(t, r, box, (&storeRoom{}).memoryRoom(t.TempDir()))
			want := []executorkeep.LeftOut{{Path: declaredAt, Why: executorkeep.LeftNotRestored, Size: 64}}
			if len(take.Changes) != 0 || !slices.Equal(take.LeftOut.Files, want) {
				t.Errorf("%s (the harness began one: %v): the take hands on %+v and left out %+v, want nothing and %+v",
					name, began, take.Changes, take.LeftOut.Files, want)
			}
		}
	}
}

// failingReader fails every read with err.
type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

// EVERY DECLARED STORE ENDS IN AN EXTENSION THE REBUILD KNOWS ([storeExt]),
// so none is declared that every take would refuse. Mutation: declare
// "db/*.sqlite3" on a row.
func TestEveryDeclaredStoreIsOneTheRebuildKnows(t *testing.T) {
	t.Parallel()
	for harness, row := range harnessMemory {
		for _, glob := range slices.Concat(row.Stores, databaseRow.Stores) {
			if !storeExt(glob) {
				t.Errorf("%s declares the store %q, whose extension no rebuild knows", harness, glob)
			}
		}
	}
}
