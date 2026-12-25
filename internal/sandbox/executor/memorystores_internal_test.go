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
	take, err := r.takeRow(t.Context(), box, []string{storeValue}, room, true, databaseRow, nil, "")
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
// alone hands nothing back, rebuilds nothing and holds no room for having set
// it aside; and one that removed it hands back the removal.
//
// Mutations, each red: declare no store, leave its log out, take its -shm as a
// file, digest what the box held, leave an older log beside the restored copy,
// rebuild an untouched store, keep what was set aside, or drop the removal's
// Binary.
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
	spool, _ := room.held()
	if again := takeStored(t, r, box, room.memoryRoom(t.TempDir())); !again.Empty() || len(room.asked) != rebuilds {
		t.Errorf("a store left alone came back as %+v after %d rebuilds, want nothing and none", again,
			len(room.asked)-rebuilds)
	}
	if after, _ := room.held(); after != spool {
		t.Errorf("a store left alone holds %d more bytes of the spool room", after-spool)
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
// the store without its log, or fail the whole take.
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
			"-journal": hotJournalFile}, size: len(storeFixture(t, "wal-only.store"))},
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

// A STORE AT A STATED PLACE IS TAKEN ONLY WHERE ITS ROW DECLARES IT CARRIED
// THERE ([memoryStore.alsoCarries]), and named never_carried where not: the
// harness said it kept a keyed scope beside where the launch placed it.
//
// Mutations, each red: carry markdown alone there; carry every store there.
func TestAStoreAtAStatedPlaceIsTakenOnlyWhereItsRowCarriesIt(t *testing.T) {
	t.Parallel()
	const stored = "projects/" + memoryKeyToken
	row := memoryStore{State: memoryOn, Root: func(p Paths) string { return p.Home },
		Scopes: []memoryScope{{Dir: "projects", Kind: executorkeep.FileMemory,
			Key: func(memoryFacts) (string, bool) { return "here", true }}},
		Stores:   []string{"projects/*/state.sqlite", "projects/*/other.sqlite"},
		Unloaded: []string{"projects/*/state.sqlite"}, StatedScope: "projects",
		Stated: func(_ context.Context, _ sandbox.Sandbox, paths Paths, _ memoryStore,
			_ func() (memoryFacts, error)) (string, statedRead, error) {
			return paths.Home + "/projects/there", statedSaid, nil
		}}
	r, box, _ := memoryBox(t)
	home := PathsFor(box).Home
	if _, err := r.restoreRow(t.Context(), box, PathsFor(box), sandbox.RunRequest{Memory: &sandbox.HarnessMemory{}},
		noSetup, row); err != nil {
		t.Fatalf("restoring the seat's memory: %v", err)
	}
	for _, name := range []string{"state.sqlite", "other.sqlite"} {
		put(t, home, "projects/there/"+name, storeFixture(t, "wal-only.store"))
		put(t, home, "projects/there/"+name+"-wal", storeFixture(t, "wal-only.wal"))
	}
	take, err := r.takeRow(t.Context(), box, nil, (&storeRoom{}).memoryRoom(t.TempDir()), true, row, nil, "")
	if err != nil {
		t.Fatalf("taking the seat's memory: %v", err)
	}
	if got := keysOf(changesByPath(take)); !slices.Equal(got, []string{stored + "/state.sqlite"}) || len(take.Stores) != 1 {
		t.Errorf("the take carries %v with stores %v, want the declared store alone", got, take.Stores)
	}
	want := []executorkeep.LeftOut{{Path: stored + "/other.sqlite", Why: executorkeep.LeftNeverCarried}}
	if !slices.Equal(take.LeftOut.Files, want) {
		t.Errorf("the take left out %+v, want %+v", take.LeftOut.Files, want)
	}
}

// A STORE WHOSE JOURNAL'S WRITE ENDED IS TAKEN: journal_mode=PERSIST leaves the
// file beside the store between writes. Mutation: refuse every journal.
func TestAStoreBesideAnEndedJournalIsTaken(t *testing.T) {
	t.Parallel()
	r, box, _ := memoryBox(t)
	home := PathsFor(box).Home
	restoreStored(t, r, box)
	put(t, home, declaredAt, storeFixture(t, "agy-1.5.30.store"))
	put(t, home, declaredAt+"-journal", endedJournalFile)
	take := takeStored(t, r, box, (&storeRoom{}).memoryRoom(t.TempDir()))
	if len(take.Changes) != 1 || take.Changes[0].Path != declaredAt || !take.LeftOut.Empty() {
		t.Errorf("the take hands on %+v and left out %+v, want the store and nothing", take.Changes, take.LeftOut)
	}
}

// A TAKE OF A JOB THAT STILL RUNS MEASURES A STORE AND REBUILDS NONE: handed no
// room, it names one the run made or changed still_running with its bytes and
// its log's, and says nothing of one still as the launch restored it.
//
// Mutations, each red: name every store; refuse the store instead; size it
// without its log; hand the store on.
func TestATakeOfARunningJobMeasuresItsStores(t *testing.T) {
	t.Parallel()
	body := storeFixture(t, "wal-only.store")
	stored := sandbox.HarnessMemoryFile{Path: declaredAt, Store: &sandbox.HarnessStore{Size: int64(len(body)),
		Digest: executorkeep.FileDigest(body), Open: func(context.Context) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader(body)), nil
		}}}
	for name, c := range map[string]struct {
		restored []sandbox.HarnessMemoryFile
		files    map[string]string
		size     int
	}{
		"left as restored":    {restored: []sandbox.HarnessMemoryFile{stored}},
		"a write in its log":  {restored: []sandbox.HarnessMemoryFile{stored}, files: map[string]string{"-wal": "log"}, size: len(body) + 3},
		"changed in place":    {restored: []sandbox.HarnessMemoryFile{stored}, files: map[string]string{"": body + "more"}, size: len(body) + 4},
		"made by the run":     {files: map[string]string{"": body}, size: len(body)},
		"a write still going": {files: map[string]string{"": body, "-journal": hotJournalFile}, size: len(body)},
	} {
		r, box, _ := memoryBox(t)
		restoreStored(t, r, box, c.restored...)
		for side, content := range c.files {
			put(t, PathsFor(box).Home, declaredAt+side, content)
		}
		take := takeStored(t, r, box, nil)
		var want []executorkeep.LeftOut
		if c.size > 0 {
			want = []executorkeep.LeftOut{{Path: declaredAt, Why: executorkeep.LeftStillRunning, Size: int64(c.size)}}
		}
		if len(take.Changes) != 0 || len(take.Stores) != 0 || !slices.Equal(take.LeftOut.Files, want) {
			t.Errorf("%s: the take hands on %+v and left out %+v, want nothing and %+v", name, take.Changes,
				take.LeftOut.Files, want)
		}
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

// A STORE BEHIND A LINK IS KEPT WHERE THE LINK IS ITS MEMORY DIRECTORY, AND
// STANDS AS STORED EVERYWHERE ELSE: a directory the run made a link, relative or
// not and wherever it leads, has its store taken whole, its log with it, and no
// copy of it stays in the box; behind a link below that directory, or become a
// link itself, the store is no removal and is named; and one the run made where
// its launch had found a link is the launch's.
//
// Mutations, each red: open the store through the link; judge one behind a link
// below as gone; take one that lies where a link stood.
func TestAStoreBehindALinkIsKeptOrStandsAsStored(t *testing.T) {
	t.Parallel()
	const below = "db/sub/state.sqlite"
	row := databaseRow
	row.Stores = append(slices.Clone(row.Stores), "db/sub/*.sqlite")
	for name, tc := range map[string]struct {
		at       string // the store
		linked   string // the directory, or the store, the run puts behind a link
		to       string // where it leads, under the home unless absolute
		found    bool   // the link stood when the run launched, and the run put its own directory there
		why      executorkeep.LeftOutReason
		namedFor string
	}{
		"its directory, relative":           {at: declaredAt, linked: "db", to: "theirs/db"},
		"its directory, absolute":           {at: declaredAt, linked: "db", to: "/theirs/db"},
		"its directory, beyond the home":    {at: declaredAt, linked: "db"},
		"below its directory":               {at: below, linked: "db/sub", to: "theirs/sub", why: executorkeep.LeftUntaken, namedFor: "db/sub"},
		"the store itself":                  {at: declaredAt, linked: declaredAt, to: "theirs.sqlite", why: executorkeep.LeftBadPath, namedFor: declaredAt},
		"where the launch had found a link": {at: below, linked: "db/sub", to: "theirs/sub", found: true, why: executorkeep.LeftDelivered, namedFor: below},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, _ := memoryBox(t)
			paths := PathsFor(box)
			target := filepath.Join(paths.Home, strings.TrimPrefix(tc.to, "/"))
			if tc.to == "" {
				target = filepath.Join(t.TempDir(), "db")
			}
			moved := func() {
				moveBehindLink(t, filepath.Join(paths.Home, tc.linked), target)
				if strings.HasPrefix(tc.to, "/") || tc.to == "" {
					return
				}
				if err := os.Remove(filepath.Join(paths.Home, tc.linked)); err != nil {
					t.Fatal(err)
				}
				link(t, strings.Repeat("../", strings.Count(tc.linked, "/"))+tc.to, filepath.Join(paths.Home, tc.linked))
			}
			if tc.found {
				put(t, paths.Home, "db/sub/theirs.md", "theirs\n")
				moved()
			}
			// WITH NO CLEAR, so what the launch finds stands as in a directory none empties.
			if _, err := r.restoreRow(t.Context(), box, paths, sandbox.RunRequest{Memory: &sandbox.HarnessMemory{
				Files: []sandbox.HarnessMemoryFile{{Path: tc.at, Store: heldStore([]byte(storeFixture(t, "wal-only.store")))}}}},
				noSetup, row); err != nil {
				t.Fatal(err)
			}
			if tc.found {
				if err := os.Remove(filepath.Join(paths.Home, tc.linked)); err != nil {
					t.Fatal(err)
				}
			}
			put(t, paths.Home, tc.at, storeFixture(t, "wal-only.store"))
			put(t, paths.Home, tc.at+"-wal", storeFixture(t, "wal-only.wal"))
			if !tc.found {
				moved()
			}
			take, err := r.takeRow(t.Context(), box, []string{storeValue}, (&storeRoom{}).memoryRoom(t.TempDir()), true, row, nil, "")
			if err != nil {
				t.Fatal(err)
			}
			if tc.why != "" {
				if left := leftByPath(take); len(take.Changes) != 0 || left[tc.namedFor] != tc.why {
					t.Errorf("the take changes %v and leaves out %v, want nothing and %s %s", keysOf(changesByPath(take)), left,
						tc.namedFor, tc.why)
				}
				return
			}
			kept := take.Stores[tc.at]
			if len(take.Changes) != 1 || !take.LeftOut.Empty() || kept == nil {
				t.Fatalf("the take came to %+v with stores %v, want the store alone", take, take.Stores)
			}
			copied := storeContent(t, kept)
			if rows := rowsOf(t, openStore(t, copied), "t"); len(rows) != 300 {
				t.Errorf("the copy holds %d rows, want the log's 300", len(rows))
			}
			noValueIn(t, "the copy", copied, storeValue)
			if _, err := os.Lstat(paths.memoryStoreRead()); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the box still holds the copy the take read (%v)", err)
			}
		})
	}
}

// heldStore is a seat's stored store of body.
func heldStore(body []byte) *sandbox.HarnessStore {
	return &sandbox.HarnessStore{Size: int64(len(body)), Digest: executorkeep.FileDigest(string(body)),
		Open: func(context.Context) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }}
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
