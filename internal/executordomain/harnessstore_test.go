package executordomain_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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

// wholeKind is one kind of file a turn's change is kept whole or not at all:
// a take's change of the file at a path from base to captured, nil for none.
type wholeKind struct {
	ext    string
	writer *executordomain.Writer
	change func(path string, base, captured *string) executorkeep.FileChange
}

// unsplit is a format this build cannot split a copy in, so it merges whole.
type unsplit struct{ executorkeep.Format }

func (unsplit) Split(string) ([]executorkeep.Entry, error) {
	return nil, errors.New("a layout this build no longer reads")
}

// A CHANGE TO A FILE KEPT WHOLE IS HELD TO THE COPY ITS LAUNCH RESTORED: a turn
// changes, makes or removes it where what is stored is still that copy, another
// turn's own later change included. WHERE IT WAS CHANGED, MADE OR DELETED
// MEANWHILE, by a turn or a person, what is stored stands, a delete too, and
// the turn is told so (changed_meanwhile) with the size of its change, or of
// the copy that stands for a removal. A turn that leaves what is stored
// already, or changed the executable bit alone, loses nothing and names
// nothing. The same of a store, a text file and an entry file no format splits.
//
// Mutations, each red: write, remove or restore over what moved; drop the name
// or its size; compare what is stored with the change, not its base; call a gone
// copy unmoved; name a change that is what is stored; judge one kind alone.
func TestAFileKeptWholeIsHeldToTheCopyItsLaunchRestored(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	kinds := map[string]wholeKind{
		"a store": {ext: ".sqlite", writer: w, change: func(path string, base, captured *string) executorkeep.FileChange {
			c := executorkeep.FileChange{Path: path, Kind: executorkeep.FileMemory,
				Format: executorkeep.WholeFile.Name(), Binary: true}
			if captured != nil {
				c = storeChange(path, []byte(*captured), sealStore(t, objects, path, []byte(*captured)))
			}
			if base != nil {
				c.Base = storeBase([]byte(*base))
			}
			return c
		}},
		"a text file": {ext: ".md", writer: w, change: memory},
		"an entry file no format splits": {ext: ".idx", writer: harnessWriterWith(t, n, objects,
			executorkeep.Formats{memoryIndex{}.Name(): unsplit{memoryIndex{}}}),
			change: func(path string, base, captured *string) executorkeep.FileChange {
				return change(path, memoryIndex{}, base, captured)
			}},
	}
	one, two, three := some("- one.md 1\n"), some("- two.md 22\n"), some("- three.md 333\n")
	type step struct {
		base, captured *string
		executable     bool
		person         bool // a person's delete instead of a turn
	}
	made := step{captured: one}
	for i, c := range []struct {
		name       string
		steps      []step // the last is the one judged
		want       *string
		named      *string // whose size the last is named with
		executable bool
	}{
		{name: "changed after another's change it was given", steps: []step{made, {base: one, captured: two},
			{base: two, captured: three}}, want: three},
		{name: "removed after another's change it was given", steps: []step{made, {base: one, captured: two},
			{base: two}}},
		{name: "changed beside another's change", steps: []step{made, {base: one, captured: two},
			{base: one, captured: three}}, want: two, named: three},
		{name: "removed beside another's change", steps: []step{made, {base: one, captured: two}, {base: one}},
			want: two, named: two},
		{name: "made beside another's", steps: []step{made, {captured: two}}, want: one, named: two},
		{name: "changed beside another's removal", steps: []step{made, {base: one}, {base: one, captured: two}},
			named: two},
		{name: "changed beside a person's delete", steps: []step{made, {person: true}, {base: one, captured: two}},
			named: two},
		{name: "taken twice", steps: []step{made, {base: one, captured: two}, {base: one, captured: two}}, want: two},
		{name: "made alike by both", steps: []step{made, made}, want: one},
		{name: "removed by both", steps: []step{made, {base: one}, {base: one}}},
		{name: "its bit alone changed beside another's change", steps: []step{made, {base: one, captured: two},
			{base: one, captured: one, executable: true}}, want: two, executable: true},
		{name: "its bit alone changed beside another's removal", steps: []step{made, {base: one},
			{base: one, captured: one, executable: true}}},
	} {
		for kind, k := range kinds {
			path := fmt.Sprintf("memory/case%02d%s", i, k.ext)
			var res executordomain.HarnessResult
			for _, s := range c.steps {
				if s.person {
					if _, err := k.writer.RemoveHarnessFile(t.Context(), personDelete(path, ""), "ana",
						"claude-code", path, nil); err != nil {
						t.Fatalf("%s, %s: %v", kind, c.name, err)
					}
					n.drain()
					continue
				}
				f := k.change(path, s.base, s.captured)
				f.Executable = s.executable
				res = applyTurn(t, k.writer, turnOf(newTurnID(), f))
			}
			var left []executorkeep.LeftOut
			if c.named != nil {
				left = []executorkeep.LeftOut{{Path: path, Why: executorkeep.LeftChangedMeanwhile,
					Size: int64(len(*c.named))}}
			}
			if !slices.Equal(res.LeftOut.Files, left) {
				t.Errorf("%s, %s: the turn was told %+v was left out, want %+v", kind, c.name, res.LeftOut.Files, left)
			}
			want := ""
			if c.want != nil {
				want = executorkeep.FileDigest(*c.want)
			}
			if f, _ := fileIn(harnessSet(t, n), path); f.Digest != want || f.Executable != c.executable {
				t.Errorf("%s, %s: the set holds digest %q, executable %v; want %q, %v", kind, c.name, f.Digest,
					f.Executable, want, c.executable)
			}
		}
	}
}

// A STORE A TURN DID NOT CHANGE IS NEVER WRITTEN OR REMOVED: one it left as its
// base keeps the newer stored copy, and one its box was never given is not
// missing from it. Mutations, each red: write a store its turn left as its
// base; remove one its box was never given.
func TestAStoreItsTurnDidNotChangeIsLeftAsStored(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	const path = "memory/state.sqlite"
	one, two := storeBytes(1<<10), storeBytes(2<<10)
	applyTurn(t, w, turnOf(newTurnID(), storeChange(path, two, sealStore(t, objects, path, two))))
	left := storeChange(path, one, sealStore(t, objects, path, one))
	left.Base = storeBase(one)
	for name, f := range map[string]executorkeep.FileChange{"left as its base": left,
		"never given": {Path: path, Kind: executorkeep.FileMemory, Format: executorkeep.WholeFile.Name(), Binary: true}} {
		res := applyTurn(t, w, turnOf(newTurnID(), f))
		if got, _ := fileIn(harnessSet(t, n), path); got.Digest != executorkeep.FileDigest(string(two)) ||
			!res.LeftOut.Empty() {
			t.Errorf("a store %s is %q, %+v left out; want the stored copy and nothing", name, got.Digest,
				res.LeftOut.Files)
		}
	}
}

// errSilent is an object store that did not say what it holds.
var errSilent = errors.New("the object store did not answer")

// silent is an object store that does not say what it holds.
type silent struct{ executordomain.HarnessObjects }

func (silent) HoldsHarnessObject(context.Context, objstore.Key) (bool, error) {
	return false, errSilent
}

// A ROW NEVER NAMES A STORE THIS NODE'S OBJECT STORE LACKS: a change sealed into
// another object store is refused ErrObjectNotHeld, and one the store does not
// say of is that failure and not "missing"; either way the copy stored before
// stands. Copied over, the same operation lands; asked once more after its object
// went, it is answered as landed.
//
// Mutations, each red: ask nothing; read a silent store as missing, or as
// holding it; name the change and drop the row; refuse without the ledger.
func TestARowNamesNoStoreItsObjectStoreLacks(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	here, backend := sessionStore(t, "k1")
	elsewhere, _ := sessionStore(t, "k1")
	const path = "memory/state.sqlite"
	one, two := storeBytes(1<<10), storeBytes(2<<10)
	applyTurn(t, harnessWriter(t, n, here), turnOf(newTurnID(), storeChange(path, one, sealStore(t, here, path, one))))
	rewrite := storeChange(path, two, sealStore(t, elsewhere, path, two))
	rewrite.Base = storeBase(one)
	call, ht := engineCall(), late(turnOf(newTurnID(), rewrite))
	for name, c := range map[string]struct {
		objects executordomain.HarnessObjects
		want    error
	}{"missing": {here, executordomain.ErrObjectNotHeld}, "silent": {silent{here}, errSilent}} {
		_, err := harnessWriter(t, n, c.objects).ApplyHarnessTurn(t.Context(), call, ht)
		if !errors.Is(err, c.want) || (name == "silent" && errors.Is(err, executordomain.ErrObjectNotHeld)) {
			t.Errorf("a store the object store is %s of answered %v; want %v", name, err, c.want)
		}
		if f, ok := fileIn(harnessSet(t, n), path); !ok || f.Digest != executorkeep.FileDigest(string(one)) {
			t.Errorf("%s: the set holds %+v; want the copy stored before", name, f)
		}
	}
	res, err := harnessWriter(t, n, elsewhere).ApplyHarnessTurn(t.Context(), call, ht)
	if f, _ := fileIn(harnessSet(t, n), path); err != nil || f.Digest != executorkeep.FileDigest(string(two)) {
		t.Fatalf("once held it answered (%+v, %v) and the set holds %+v; want it applied", res, err, f)
	}
	if listed(t, backend) != 1 {
		t.Fatal("the first store holds the second's object; the test proves nothing")
	}
	if res, err = harnessWriter(t, n, here).ApplyHarnessTurn(t.Context(), call, ht); err != nil || !res.Collapsed {
		t.Errorf("the landed operation asked where its object is missing answered (%+v, %v); want it as landed", res, err)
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

// setWithinBounds fails t unless handle's set, counted anew from what is stored, is
// within every bound.
func setWithinBounds(t *testing.T, n *writeNode, handle string) {
	t.Helper()
	read, err := n.reader().HarnessSet(t.Context(), handle, "claude-code", statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		t.Fatalf("read %s's harness files: %v", handle, err)
	}
	text, stores, keyed := int64(0), int64(0), 0
	for _, f := range read.Set.Files {
		if f.Binary {
			stores += f.Size
			continue
		}
		text += f.KeptBytes
		for _, e := range f.Entries {
			if e.Key != "" {
				keyed++
			}
		}
	}
	if files := len(read.Set.Files); text > executorkeep.HarnessSetMaxBytes || stores > executorkeep.HarnessStoresMaxBytes ||
		files > executorkeep.HarnessSetMaxFiles || keyed > executorkeep.HarnessSetMaxEntries {
		t.Errorf("%s's set holds %d bytes of text, %d of databases, %d files and %d entries, past a bound", handle, text, stores,
			files, keyed)
	}
}

// WHAT A TURN FREES IS THERE FOR ALL IT WRITES, whichever comes first: a new file that
// fits beside the smaller copy of another it changed is kept, at each bound, and one
// written again beside it is not pushed out. A larger copy has no room before its
// place: it is the one named where the two do not fit. A changed file pushed out by one
// ranked before it gives its room back once.
//
// Mutations, each red: count a stored copy whole until its change's place; count the
// change from the start whatever its size.
func TestWhatATurnFreesIsThereForAllItWrites(t *testing.T) {
	t.Parallel()
	const half = executorkeep.HarnessStoresMaxBytes/2 + 1
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	content := storeBytes(1 << 10)
	sealed := sealStore(t, objects, "memory/a.sqlite", content)
	store := func(path, digit string, size int64, base string) executorkeep.FileChange {
		c := storeChange(path, content, sealed)
		c.Digest, c.Size = strings.Repeat(digit, 64), size
		if base != "" {
			c.Base = &executorkeep.FileBase{Digest: strings.Repeat(base, 64)}
		}
		return c
	}
	text := func(kib int) *string { return some(strings.Repeat("n", kib<<10)) }
	lines := func(from, to int) *string {
		var b strings.Builder
		for i := range to - from {
			fmt.Fprintf(&b, "- [l%03d](l%03d.md) — said\n", from+i, from+i)
		}
		return some(b.String())
	}
	index := func(path string, base, left *string) executorkeep.FileChange {
		return change(path, executorkeep.ClaudeMemoryIndex, base, left)
	}
	most := executorkeep.HarnessSetMaxEntries
	for name, c := range map[string]struct {
		holds, turn []executorkeep.FileChange
		again       []string
		lost        []string // each by path and reason, in path order
	}{
		"text": {holds: []executorkeep.FileChange{memory("memory/y.md", nil, text(900)), memory("memory/z.md", nil, text(900))},
			turn: []executorkeep.FileChange{memory("memory/a.md", nil, text(500)), memory("memory/z.md", text(900), text(10))}},
		"entries": {holds: []executorkeep.FileChange{index("memory/z.md", nil, lines(0, most))},
			turn: []executorkeep.FileChange{index("memory/a.md", nil, lines(0, most/2)), index("memory/z.md", lines(0, most), lines(0, 10))}},
		"databases": {holds: []executorkeep.FileChange{store("memory/z.sqlite", "b", half, "")},
			turn: []executorkeep.FileChange{store("memory/a.sqlite", "a", half, ""), store("memory/z.sqlite", "c", 1<<10, "b")}},
		"one written again": {holds: []executorkeep.FileChange{store("memory/s.sqlite", "b", 1<<10, ""),
			memory("memory/y.md", nil, text(900)), memory("of/z.md", nil, text(900))}, again: []string{"of"},
			turn: []executorkeep.FileChange{memory("memory/a.md", nil, text(500)), memory("of/z.md", text(900), text(10))}},
		"a larger copy": {holds: []executorkeep.FileChange{memory("memory/y.md", nil, text(900)), memory("memory/z.md", nil, text(500))},
			turn: []executorkeep.FileChange{memory("memory/a.md", nil, text(500)), memory("memory/z.md", text(500), text(900))},
			lost: []string{"memory/z.md over_set"}},
		"a changed one pushed out": {holds: []executorkeep.FileChange{store("memory/s.sqlite", "b", 1<<10, ""),
			memory("memory/y.md", nil, text(900)), memory("of/z.md", nil, text(900))}, again: []string{"of"},
			turn: []executorkeep.FileChange{memory("memory/a.md", nil, text(500)), memory("of/z.md", text(900), text(901)),
				memory("of/zz.md", nil, text(700))},
			lost: []string{"of/z.md evicted", "of/zz.md rebuilt"}},
	} {
		handle := "seat-" + strings.ReplaceAll(name, " ", "-")
		of := func(files []executorkeep.FileChange) executordomain.HarnessTurn {
			turn := turnOf(newTurnID(), files...)
			turn.Handle = handle
			if c.again != nil {
				turn.Together = []executorkeep.Together{{Path: "memory/s.sqlite", Digest: strings.Repeat("b", 64), With: c.again, Again: c.again}}
			}
			return turn
		}
		if res := applyTurn(t, w, of(c.holds)); !res.LeftOut.Empty() {
			t.Fatalf("%s: the premise: the set left out %+v", name, res.LeftOut)
		}
		res := applyTurn(t, w, of(c.turn))
		var named []string
		for _, f := range res.LeftOut.Files {
			named = append(named, f.Path+" "+string(f.Why))
		}
		if slices.Sort(named); !slices.Equal(named, c.lost) {
			t.Errorf("%s: the turn names %v left out, want %v", name, named, c.lost)
		}
		setWithinBounds(t, n, handle)
	}
}

// A FULL SET KEEPS ITS STORE'S CHANGE BEFORE ANY OTHER FILE'S, since the store
// names what those are of: a new note that sorts before it is the one left out.
//
// Mutation, red: fill the set in path order alone.
func TestAFullSetKeepsItsStoresChangeFirst(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	const path = "memory/z.sqlite"
	one, two := storeBytes(1<<10), storeBytes(2<<10)
	full := []executorkeep.FileChange{storeChange(path, one, sealStore(t, objects, path, one))}
	for i := range executorkeep.HarnessSetMaxFiles - 1 {
		full = append(full, memory(fmt.Sprintf("memory/b%04d.md", i), nil, some("note")))
	}
	if res := applyTurn(t, w, turnOf(newTurnID(), full...)); !res.LeftOut.Empty() {
		t.Fatalf("a set of the most files left out %+v", res.LeftOut)
	}
	changed := storeChange(path, two, sealStore(t, objects, path, two))
	changed.Base = storeBase(one)
	res := applyTurn(t, w, turnOf(newTurnID(), memory("memory/a.md", nil, some("new")), changed))
	if f, _ := fileIn(harnessSet(t, n), path); f.Digest != executorkeep.FileDigest(string(two)) ||
		!slices.Equal(res.LeftOut.Files, []executorkeep.LeftOut{{Path: "memory/a.md", Why: executorkeep.LeftOverSet}}) {
		t.Errorf("the full set holds the store %s and left out %+v; want its change kept and the note named", f.Digest,
			res.LeftOut.Files)
	}
}

// A FILE'S DELETE TAKES EVERY FILE AT OR UNDER WHAT IS NAMED WITH IT, in the one
// record, and none beside.
//
// Mutations, each red: delete the file alone; take the first named alone; or go
// by a name's prefix.
func TestAFilesDeleteTakesWhatIsNamedWithIt(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	kept := []string{"memory/marks.md", "memory/of.md", "memory/often/d.md"}
	var files []executorkeep.FileChange
	for _, p := range append([]string{"memory/names.md", "memory/of/a.md", "memory/of/deep/c.md", "memory/marks"}, kept...) {
		files = append(files, memory(p, nil, some(p)))
	}
	applyTurn(t, w, turnOf(newTurnID(), files...))
	if _, err := w.RemoveHarnessFile(t.Context(), personDelete("memory/names.md", ""), "ana", "claude-code",
		"memory/names.md", []string{"memory/of", "memory/marks"}); err != nil {
		t.Fatal(err)
	}
	n.drain()
	var left []string
	for _, f := range harnessSet(t, n).Files {
		left = append(left, f.Path)
	}
	if slices.Sort(left); !slices.Equal(left, kept) {
		t.Errorf("the set holds %q after the delete, want %q", left, kept)
	}
}
