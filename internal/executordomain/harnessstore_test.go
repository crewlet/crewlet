package executordomain_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/collect"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/objstore/references"
	"github.com/crewlet/crewlet/internal/statelog"
)

// storeBytes is a store's content as no text file is: SQLite's magic and
// bytes that are not UTF-8, n of them.
func storeBytes(n int) []byte {
	b := bytes.Repeat([]byte{0xff, 0xfe, 0x00, 0x80}, n/4+1)[:n]
	copy(b, "SQLite format 3\x00")
	return b
}

// sealStore seals content as ana's claude-code store at path.
func sealStore(t *testing.T, objects *executordomain.SessionStore, path string,
	content []byte) executorkeep.SealedObject {
	t.Helper()
	sealed, err := objects.PutHarnessStore(t.Context(), "ana", "claude-code", path, bytes.NewReader(content),
		int64(len(content)), executorkeep.FileDigest(string(content)))
	if err != nil {
		t.Fatalf("seal the store %s: %v", path, err)
	}
	return sealed
}

// storeChange is a turn's change writing content as a store at path, sealed.
func storeChange(path string, content []byte, sealed executorkeep.SealedObject) executorkeep.FileChange {
	return executorkeep.FileChange{Path: path, Kind: executorkeep.FileMemory, Format: executorkeep.WholeFile.Name(),
		Digest: executorkeep.FileDigest(string(content)), Size: int64(len(content)), Binary: true, Object: &sealed}
}

// A STORE IS KEPT WHOLE IN ITS OBJECT, BYTE FOR BYTE, AND ITS RECORD KEEPS THE
// OBJECT FROM THE COLLECTOR: the row says it is a store and names the object
// the capture sealed, the object opens to the bytes written, not one of them
// read as text, and a collection past the grace deletes an unrecorded store's
// object while keeping the recorded one. Mutations, each red: write no binary
// bit; hold a store to a text file's bound; declare no reference for the
// table; read a store as text.
func TestAStoreIsKeptWholeInItsObjectAndOutlivesACollection(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	start := time.Date(2031, 4, 7, 9, 0, 0, 0, time.UTC)
	var clock atomic.Pointer[time.Time]
	clock.Store(&start)
	at := func() time.Time { return *clock.Load() }
	backend := memobj.NewAt(at)
	store, err := objstore.NewStoreAt(backend, at)
	if err != nil {
		t.Fatal(err)
	}
	objects := over(t, store, "k1")
	content := storeBytes(2 << 20)
	sealed := sealStore(t, objects, "memory/state.sqlite", content)
	orphan := sealStore(t, objects, "memory/never.sqlite", storeBytes(4<<10))
	applyTurn(t, harnessWriter(t, n, objects), turnOf(newTurnID(),
		storeChange("memory/state.sqlite", content, sealed)))

	row, ok := fileIn(harnessSet(t, n), "memory/state.sqlite")
	if !ok || !row.Binary || row.Inline || row.Object.Key != sealed.Object.Key || row.Size != int64(len(content)) {
		t.Fatalf("the store's row is %+v; want a store naming the capture's object %s", row, sealed.Object.Key)
	}
	body, err := objects.OpenHarnessStore(t.Context(), row)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	got, err := io.ReadAll(body)
	_ = body.Close()
	if err != nil || !bytes.Equal(got, content) {
		t.Errorf("the store opened as %d bytes (%v); want the %d written, byte for byte", len(got), err,
			len(content))
	}
	if _, err := objects.OpenHarnessFile(t.Context(), row); !errors.Is(err, executordomain.ErrInvalid) {
		t.Errorf("a store opened as text answered %v; want it refused as no text", err)
	}

	later := start.Add(collect.PendingGrace + time.Hour)
	clock.Store(&later)
	if r, err := harnessCollector(t, n, store, later).Collect(t.Context()); err != nil || r.Deleted != 1 {
		t.Fatalf("a collection past the grace = %+v, %v; want the unrecorded store's object deleted", r, err)
	}
	if !held(t, backend, sealed.Object.Key) || held(t, backend, orphan.Object.Key) {
		t.Errorf("after the collection the store holds the recorded store %v and the unrecorded one %v; "+
			"want only the recorded", held(t, backend, sealed.Object.Key), held(t, backend, orphan.Object.Key))
	}
}

// A STORE THAT IS NOT THE BYTES IT NAMES IS NEVER KEPT, sealing or opening: an
// upload of fewer bytes, or of others, than its size and digest say stores
// nothing, and a row whose digest its object does not hold fails its read at
// the end, unreadable, so a restore keeps nothing it wrote from it. Mutations,
// each red: drop the seal's size or digest check; drop the open's.
func TestAStoreThatIsNotItsBytesIsNeverKept(t *testing.T) {
	t.Parallel()
	objects, backend := sessionStore(t, "k1")
	content := storeBytes(64 << 10)
	digest := executorkeep.FileDigest(string(content))
	for name, put := range map[string]func() error{
		"short": func() error {
			_, err := objects.PutHarnessStore(t.Context(), "ana", "claude-code", "memory/a.sqlite",
				bytes.NewReader(content[:len(content)-1]), int64(len(content)), digest)
			return err
		},
		"other bytes": func() error {
			other := bytes.Clone(content)
			other[len(other)/2] ^= 1
			_, err := objects.PutHarnessStore(t.Context(), "ana", "claude-code", "memory/a.sqlite",
				bytes.NewReader(other), int64(len(content)), digest)
			return err
		},
	} {
		if err := put(); err == nil {
			t.Errorf("a %s store sealed; want it refused", name)
		}
	}
	if n := listed(t, backend); n != 0 {
		t.Errorf("the refused uploads left %d objects; want none", n)
	}

	sealed := sealStore(t, objects, "memory/a.sqlite", content)
	row := executordomain.HarnessFile{Handle: "ana", Harness: "claude-code", Path: "memory/a.sqlite",
		Binary: true, Size: int64(len(content)), Digest: strings.Repeat("0", 64), Object: sealed.Object,
		ContentKey: sealed.ContentKey}
	body, err := objects.OpenHarnessStore(t.Context(), row)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	_, err = io.ReadAll(body)
	_ = body.Close()
	if !errors.Is(err, executordomain.ErrUnreadable) {
		t.Errorf("a store read against another digest ended %v; want it unreadable", err)
	}
}

// harnessCollector is a collector over the executor domain's declared tables,
// read through n's estate, judging objects at now.
func harnessCollector(t *testing.T, n *writeNode, store *objstore.Store, now time.Time) *collect.Collector {
	t.Helper()
	var tables []objstore.ReferenceTable
	for _, table := range references.All {
		if table.Domain == (executordomain.Domain{}).Name() {
			tables = append(tables, table)
		}
	}
	sources, err := collect.Sources(tables, pinnedEstate{executordomain.ObjectEstate{Reader: n.reader()}})
	if err != nil {
		t.Fatal(err)
	}
	c, err := collect.New(collect.Options{Store: store, References: sources, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// pinnedEstate is the domain's estate pinned at whatever the node holds: every
// record here applied before its write answered, and the harness has no read
// index for a linearizable barrier.
type pinnedEstate struct{ executordomain.ObjectEstate }

func (pinnedEstate) Barrier(context.Context) (statelog.Position, error) {
	return statelog.Position{}, nil
}

// held reports whether backend holds the object key names.
func held(t *testing.T, backend *memobj.Backend, key objstore.Key) bool {
	t.Helper()
	var found bool
	if err := backend.List(t.Context(), func(info objstore.Info) error {
		found = found || strings.HasSuffix(info.Name, key.String())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return found
}

// listed is how many objects backend holds.
func listed(t *testing.T, backend *memobj.Backend) int {
	t.Helper()
	n := 0
	if err := backend.List(t.Context(), func(objstore.Info) error { n++; return nil }); err != nil {
		t.Fatal(err)
	}
	return n
}

// storeBase is the base a box restored a store from: its digest alone.
func storeBase(content []byte) *executorkeep.FileBase {
	return &executorkeep.FileBase{Digest: executorkeep.FileDigest(string(content))}
}

// A STORE IS MERGED WHOLE, BY ITS DIGEST, AND NEVER READ: a turn that changed
// it from its base writes its copy, a turn that left it as its base keeps the
// stored one, a turn that removed what its box was given removes it, and a
// turn that took none removes nothing. A CHANGE ANOTHER TURN MADE MEANWHILE IS
// NEVER LOST UNNAMED: a turn that changed or removed it from an older base, or
// made one where another turn had, leaves the stored copy standing and is told
// so, with the store's size, while one whose launch restored that change
// changes or removes it as any. Mutations, each red: write a store its turn
// left as its base; remove one its box was never given; write, or remove, over
// a change made meanwhile; drop its name; hold the stored copy to the turn's
// own digest rather than its base's.
func TestAStoreIsMergedWholeByItsDigest(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	const path = "memory/state.sqlite"
	one, two, three := storeBytes(1<<10), storeBytes(2<<10), storeBytes(3<<10)
	digestAt := func() string {
		f, ok := fileIn(harnessSet(t, n), path)
		if !ok {
			return ""
		}
		return f.Digest
	}
	applyTurn(t, w, turnOf(newTurnID(), storeChange(path, one, sealStore(t, objects, path, one))))
	changed := storeChange(path, two, sealStore(t, objects, path, two))
	changed.Base = storeBase(one)
	applyTurn(t, w, turnOf(newTurnID(), changed))
	if got := digestAt(); got != executorkeep.FileDigest(string(two)) {
		t.Fatalf("a turn that changed the store from its base left %q; want its copy", got)
	}

	left := storeChange(path, one, sealStore(t, objects, path, one))
	left.Base = storeBase(one)
	applyTurn(t, w, turnOf(newTurnID(), left))
	if got := digestAt(); got != executorkeep.FileDigest(string(two)) {
		t.Errorf("a turn that left the store as its base wrote %q over the newer stored copy", got)
	}

	newer := storeChange(path, three, sealStore(t, objects, path, three))
	unmade, removed := newer, executorkeep.FileChange{Path: path, Kind: executorkeep.FileMemory,
		Format: executorkeep.WholeFile.Name(), Binary: true, Base: storeBase(one)}
	newer.Base = storeBase(one)
	for name, c := range map[string]struct {
		change executorkeep.FileChange
		size   int
	}{"changed it from an older base": {newer, len(three)}, "made one of its own": {unmade, len(three)},
		"removed the older copy": {removed, len(two)}} {
		res := applyTurn(t, w, turnOf(newTurnID(), c.change))
		want := []executorkeep.LeftOut{{Path: path, Why: executorkeep.LeftChangedMeanwhile, Size: int64(c.size)}}
		if got := digestAt(); got != executorkeep.FileDigest(string(two)) || !slices.Equal(res.LeftOut.Files, want) {
			t.Errorf("a turn that %s left %q and named %+v; want the other turn's copy standing and %+v",
				name, got, res.LeftOut.Files, want)
		}
	}

	later := newer
	later.Base = storeBase(two)
	res := applyTurn(t, w, turnOf(newTurnID(), later))
	if got := digestAt(); got != executorkeep.FileDigest(string(three)) || !res.LeftOut.Empty() {
		t.Errorf("a turn whose launch restored the other's change left %q and named %+v; want its copy and nothing",
			got, res.LeftOut.Files)
	}

	untaken := executorkeep.FileChange{Path: path, Kind: executorkeep.FileMemory,
		Format: executorkeep.WholeFile.Name(), Binary: true}
	applyTurn(t, w, turnOf(newTurnID(), untaken))
	if digestAt() == "" {
		t.Error("a turn whose box was never given the store removed it")
	}
	untaken.Base = storeBase(three)
	res = applyTurn(t, w, turnOf(newTurnID(), untaken))
	if got := digestAt(); got != "" || !res.LeftOut.Empty() {
		t.Errorf("a turn that removed the store its box was given left %q and named %+v", got, res.LeftOut.Files)
	}
}

// A SET'S STORES ARE BOUNDED TOGETHER, APART FROM ITS TEXT: a store past what
// the set's stores have left is named over_set and the rest kept, and the text
// bound never counts a store. Mutations, each red: count a store against the
// text bound; bound no store.
func TestASetsStoresAreBoundedTogetherApartFromItsText(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	content := storeBytes(1 << 10)
	sealed := sealStore(t, objects, "memory/a.sqlite", content)
	big := func(path, digest string) executorkeep.FileChange {
		c := storeChange(path, content, sealed)
		c.Digest, c.Size = digest, executorkeep.HarnessStoresMaxBytes/2+1
		return c
	}
	res := applyTurn(t, harnessWriter(t, n, objects), turnOf(newTurnID(),
		big("memory/a.sqlite", strings.Repeat("a", 64)), big("memory/b.sqlite", strings.Repeat("b", 64)),
		memory("memory/notes.md", nil, some("notes"))))
	set := harnessSet(t, n)
	_, a := fileIn(set, "memory/a.sqlite")
	_, b := fileIn(set, "memory/b.sqlite")
	_, notes := fileIn(set, "memory/notes.md")
	want := []executorkeep.LeftOut{{Path: "memory/b.sqlite", Why: executorkeep.LeftOverSet,
		Size: executorkeep.HarnessStoresMaxBytes/2 + 1}}
	if !a || b || !notes || !slices.Equal(res.LeftOut.Files, want) {
		t.Errorf("the set holds a %v, b %v, the notes %v and left out %+v; want a and the notes, b named %+v",
			a, b, notes, res.LeftOut.Files, want)
	}
	if set.StoreBytes() != executorkeep.HarnessStoresMaxBytes/2+1 || set.Bytes() > int64(len("notes"))*2 {
		t.Errorf("the set counts %d bytes of stores and %d of text", set.StoreBytes(), set.Bytes())
	}
}
