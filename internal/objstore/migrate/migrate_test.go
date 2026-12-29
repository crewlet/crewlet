package migrate_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/collect"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/objstore/migrate"
	"github.com/crewlet/crewlet/internal/statelog"
)

// source is one domain naming objects, held in memory.
type source struct {
	mu         sync.Mutex
	named      map[objstore.Key]objstore.Reference
	incomplete bool
	barriers   int
}

func (s *source) Name() string { return "tracker" }

func (s *source) Barrier(context.Context) (statelog.Position, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.barriers++
	return statelog.Position{}, nil
}

func (s *source) Referenced(context.Context, []objstore.Key, statelog.Position) (map[objstore.Key]struct{}, bool, error) {
	return nil, false, errors.New("the migration never asks which keys are named")
}

func (s *source) Named(context.Context, []objstore.Key, statelog.Position) (map[objstore.Key]objstore.Reference, bool, error) {
	return nil, false, errors.New("the migration never asks what the rows say of a key")
}

func (s *source) Expendable(context.Context, []objstore.Key) (map[objstore.Key]struct{}, error) {
	return nil, errors.New("the migration never asks what a reader goes on without")
}

// Required is the audit's walk: every object a Required row of the source
// names, which a move that walked it in place of [source.Moved] would copy
// alone.
func (s *source) Required(statelog.Position) []objstore.Walk {
	return []objstore.Walk{&walk{s: s, pass: objstore.PassAudit}}
}

// Moved is the move's walk: every object the source names, the derived ones
// among them.
func (s *source) Moved(statelog.Position) []objstore.Walk {
	return []objstore.Walk{&walk{s: s, pass: objstore.PassMove}}
}

// Stored counts nothing: no case here is about the storage limit.
func (s *source) Stored(context.Context, ...objstore.Standing) (objstore.Amount, bool, error) {
	return objstore.Amount{}, true, nil
}

// walk is one of a [source]'s walks: every reference its pass reads on its
// first page, in key order — read when the walk is asked, as an estate's is —
// and none after.
type walk struct {
	s    *source
	pass objstore.Pass
	done bool
}

func (w *walk) Next(context.Context) ([]objstore.Reference, bool, error) {
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	if w.done {
		return nil, !w.s.incomplete, nil
	}
	w.done = true
	var refs []objstore.Reference
	for _, ref := range slices.SortedFunc(maps.Values(w.s.named), func(a, b objstore.Reference) int {
		return a.Object.Key.Compare(b.Object.Key)
	}) {
		if w.pass.Reads(ref.Standing) {
			refs = append(refs, ref)
		}
	}
	return refs, !w.s.incomplete, nil
}

// target is the twin, counting puts and able to fail them.
type target struct {
	*memobj.Backend
	puts    atomic.Int64
	failing atomic.Bool
}

func (t *target) Put(ctx context.Context, name string, r io.Reader, m objstore.PutMeta) error {
	t.puts.Add(1)
	if t.failing.Load() {
		return errors.New("the bucket stopped answering")
	}
	return t.Backend.Put(ctx, name, r, m)
}

type fixture struct {
	t      *testing.T
	src    *source
	from   *memobj.Backend
	store  *objstore.Store
	target *target

	// waits is what each listing of the waiting harness memory answers, the
	// last one again once they run out: no list is a listing that fails.
	waits [][]objstore.Key
	lists int
}

// waiting is the pass's listing of what waits ([migrate.Options.Waiting]).
func (f *fixture) waiting(context.Context) ([]objstore.Key, error) {
	f.lists++
	if len(f.waits) == 0 {
		return nil, nil
	}
	at := f.waits[min(f.lists, len(f.waits))-1]
	if at == nil {
		return nil, errors.New("the coordination store does not answer")
	}
	return at, nil
}

// put stores body in the source, named by no row.
func (f *fixture) put(body string) objstore.Object {
	f.t.Helper()
	o, err := f.store.Put(f.t.Context(), strings.NewReader(body), 1<<20, objstore.PutMeta{})
	if err != nil {
		f.t.Fatal(err)
	}
	return o
}

func newFixture(t *testing.T, files int) *fixture {
	t.Helper()
	from := memobj.New()
	store, err := objstore.NewStore(from)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, src: &source{named: map[objstore.Key]objstore.Reference{}}, from: from,
		store: store, target: &target{Backend: memobj.New()}}
	for i := range files {
		f.name(objstore.Required, fmt.Sprintf("ENG/f%02d.md", i), fmt.Sprintf("file %d", i))
	}
	return f
}

// name stores body in the source and records a row of standing s naming it,
// owned by namedBy.
func (f *fixture) name(s objstore.Standing, namedBy, body string) objstore.Object {
	f.t.Helper()
	o := f.put(body)
	f.src.named[o.Key] = objstore.Reference{Object: o, NamedBy: namedBy, Standing: s}
	return o
}

func (f *fixture) run(pin bool) (migrate.Report, error) {
	return migrate.Run(f.t.Context(), migrate.Options{Source: f.store, Target: f.target,
		References: collect.References{f.src}, Waiting: f.waiting, Pin: pin})
}

// final is a final pass: one with a fence.
func (f *fixture) final(fence func(context.Context) error) (migrate.Report, error) {
	return migrate.Run(f.t.Context(), migrate.Options{Source: f.store, Target: f.target,
		References: collect.References{f.src}, Waiting: f.waiting, Fence: fence})
}

// EVERY REFERENCED OBJECT IS COPIED, VERIFIED, AND A SECOND PASS COPIES
// NOTHING: the target is the record of what was copied, so a pass that
// stopped part of the way through resumes by running again.
func TestMigrateCopiesEveryReferencedObjectAndIsResumable(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 12)
	f.target.failing.Store(true)
	if _, err := f.run(true); err == nil {
		t.Fatal("a pass whose target refused every put succeeded")
	}
	f.target.failing.Store(false)
	r, err := f.run(true)
	if err != nil || r.Copied != 12 || r.Present != 0 || !r.Done() {
		t.Fatalf("the first whole pass = %+v, %v; want twelve copied", r, err)
	}
	for k, ref := range f.src.named {
		info, err := f.target.Stat(t.Context(), k.Name())
		if err != nil || info.Size != ref.Object.Size {
			t.Fatalf("the target holds %s as %+v, %v", k, info, err)
		}
	}
	puts := f.target.puts.Load()
	again, err := f.run(true)
	if err != nil || again.Present != 12 || again.Copied != 0 || !again.Done() {
		t.Fatalf("a second pass = %+v, %v; want every object present", again, err)
	}
	if f.target.puts.Load() != puts {
		t.Fatalf("a pass over a target holding everything put %d objects", f.target.puts.Load()-puts)
	}
	if f.src.barriers != 3 {
		t.Fatalf("three pinned passes took %d barriers", f.src.barriers)
	}
	if _, err := f.run(false); err != nil || f.src.barriers != 3 {
		t.Fatalf("an unpinned pass took a barrier (%d) or failed: %v", f.src.barriers, err)
	}
}

// AN OBJECT THE TARGET HOLDS WRONG IS COPIED AGAIN, never counted present.
func TestAnObjectTheTargetHoldsWrongIsCopiedAgain(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 3)
	if _, err := f.run(true); err != nil {
		t.Fatal(err)
	}
	var bent objstore.Key
	for k := range f.src.named {
		bent = k
		break
	}
	f.target.Corrupt(bent.Name(), []byte("short"))
	r, err := f.run(true)
	if err != nil || r.Copied != 1 || r.Present != 2 {
		t.Fatalf("a pass over one bent object = %+v, %v; want it copied again", r, err)
	}
}

// WHAT THE SOURCE CANNOT GIVE BACK IS NAMED AND NEVER STORED: a missing
// object and a damaged one reach the report by file, the damaged one's
// failed read leaves nothing in the target, and the pass still finishes.
func TestWhatTheSourceCannotGiveBackIsNamedAndNotStored(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 4)
	keys := slices.SortedFunc(maps.Keys(f.src.named), objstore.Key.Compare)
	if err := f.store.Delete(t.Context(), keys[0]); err != nil {
		t.Fatal(err)
	}
	f.from.Corrupt(keys[1].Name(), []byte("file X"))
	r, err := f.run(true)
	if err != nil || r.Unreadable != 2 || r.Copied != 2 || !r.Done() {
		t.Fatalf("the pass = %+v, %v; want two copied and two unreadable", r, err)
	}
	if _, err := f.target.Stat(t.Context(), keys[1].Name()); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("a damaged source object reached the target: %v", err)
	}
	damaged := 0
	for _, file := range r.Files {
		if file.Damaged {
			damaged++
		}
	}
	if len(r.Files) != 2 || damaged != 1 {
		t.Fatalf("the report names %+v, want one missing and one damaged file", r.Files)
	}
}

// unreadFrom is a source that cannot read one object, by its name or part of the
// way through its bytes.
type unreadFrom struct {
	*memobj.Backend
	name   string
	midway bool
}

var errUnread = errors.New("the broker cannot read a message it holds")

func (b unreadFrom) Get(ctx context.Context, name string, off, length int64) (io.ReadCloser, error) {
	if name != b.name {
		return b.Backend.Get(ctx, name, off, length)
	}
	if !b.midway {
		return nil, errUnread
	}
	return io.NopCloser(io.MultiReader(strings.NewReader("fi"), iotest.ErrReader(errUnread))), nil
}

// A FILE THE SOURCE CANNOT READ NOW IS NOT ONE IT CANNOT GIVE BACK: the pass
// fails and names no file, so no fleet is moved without it, and the next pass
// copies it.
//
// Mutation: count every failed read as unreadable, and the pass is done.
func TestAFileTheSourceCannotReadNowFailsThePass(t *testing.T) {
	t.Parallel()
	for name, midway := range map[string]bool{"at its first byte": false, "part of the way": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, 1)
			whole := f.store
			for k := range f.src.named {
				unread, err := objstore.NewStore(unreadFrom{Backend: f.from, name: k.Name(), midway: midway})
				if err != nil {
					t.Fatal(err)
				}
				f.store = unread
			}
			fence := func(context.Context) error { return nil }
			if r, err := f.final(fence); !errors.Is(err, errUnread) || r.Unreadable != 0 || len(r.Files) != 0 {
				t.Fatalf("a final pass over a file the source cannot read = %+v, %v; want it failed", r, err)
			}
			f.store = whole
			if r, err := f.final(fence); err != nil || r.Copied != 1 || !r.Done() {
				t.Fatalf("the pass after it = %+v, %v; want the file copied", r, err)
			}
		})
	}
}

// AN INCOMPLETE ESTATE IS NEVER DONE, whatever was copied: a record this node
// could not apply may name an object the walk never saw.
func TestAnIncompleteEstateIsNeverDone(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 2)
	f.src.incomplete = true
	r, err := f.run(true)
	if err != nil || r.Copied != 2 || r.Done() {
		t.Fatalf("a pass over an incomplete estate = %+v, %v; want copies and not done", r, err)
	}
}

// A STORE MOVE COPIES WHAT A DERIVED ROW NAMES, VERIFIED, as it copies a
// file (ADR-0081): an object the engine can build again is one every node of
// the moved fleet would otherwise build again, at a cost that grows with what
// it was built from, where the copy costs its bytes once. It is counted apart
// from the files, and a second pass finds it present and copies nothing.
func TestAStoreMoveCopiesADerivedObjectVerified(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 3)
	var derived []objstore.Object
	for i := range 2 {
		derived = append(derived, f.name(objstore.Derived, fmt.Sprintf("repo/layer/%d", i),
			fmt.Sprintf("an index the engine builds again, %d", i)))
	}
	r, err := f.run(true)
	want := migrate.Counts{Referenced: 2, Copied: 2, CopiedBytes: derived[0].Size + derived[1].Size}
	if err != nil || r.Referenced != 3 || r.Copied != 3 || r.Derived != want || !r.Done() {
		t.Fatalf("the pass = %+v, %v; want the three files and the two derived objects "+
			"copied, each counted as what names it", r, err)
	}
	for _, o := range derived {
		info, err := f.target.Stat(t.Context(), o.Key.Name())
		if err != nil || info.Size != o.Size {
			t.Fatalf("the target holds derived object %s as %+v, %v", o.Key, info, err)
		}
	}
	puts := f.target.puts.Load()
	again, err := f.run(true)
	if err != nil || again.Derived != (migrate.Counts{Referenced: 2, Present: 2}) || !again.Done() {
		t.Fatalf("a second pass = %+v, %v; want both derived objects present", again, err)
	}
	if f.target.puts.Load() != puts {
		t.Fatalf("a pass over a target holding everything put %d objects", f.target.puts.Load()-puts)
	}
}

// A DERIVED OBJECT THE SOURCE CANNOT GIVE BACK HOLDS NOTHING UP: one lost
// from the source and one it holds damaged are counted apart and left behind
// — the engine builds each again, so nothing is lost — never named as a file
// no copy can bring back, and the pass is done; the damaged one's failed read
// leaves nothing in the target, as a file's does.
func TestADerivedObjectTheSourceCannotGiveBackHoldsNothingUp(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 2)
	lost := f.name(objstore.Derived, "repo/layer/lost", "an index the store lost")
	bent := f.name(objstore.Derived, "repo/layer/bent", "an index the store holds damaged")
	f.name(objstore.Derived, "repo/layer/kept", "an index the store holds whole")
	if err := f.store.Delete(t.Context(), lost.Key); err != nil {
		t.Fatal(err)
	}
	f.from.Corrupt(bent.Key.Name(), []byte("an index the store holds DAMAGED"))
	r, err := f.run(true)
	if err != nil || r.Unreadable != 0 || len(r.Files) != 0 || r.Copied != 2 ||
		r.Derived.Unreadable != 2 || r.Derived.Copied != 1 || !r.Done() {
		t.Fatalf("the pass = %+v, %v; want both files and the whole derived object copied, the "+
			"other two counted apart, no file named, and the pass done", r, err)
	}
	if _, err := f.target.Stat(t.Context(), bent.Key.Name()); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("a damaged derived object reached the target: %v", err)
	}
}

// A PASS IS DONE ONLY ONCE EVERY OBJECT IT COUNTED HAS SETTLED — a file's or
// a derived one's — present, copied or unreadable, from an estate read whole.
func TestAReportIsDoneOnlyOnceEveryObjectSettled(t *testing.T) {
	t.Parallel()
	settled := migrate.Counts{Referenced: 3, Present: 1, Copied: 1, Unreadable: 1}
	for name, c := range map[string]struct {
		r    migrate.Report
		done bool
	}{
		"everything settled": {migrate.Report{Counts: settled, Derived: settled, Complete: true}, true},
		"a file unsettled":   {migrate.Report{Counts: migrate.Counts{Referenced: 1}, Derived: settled, Complete: true}, false},
		"a waiting one unsettled": {migrate.Report{Counts: settled, Derived: settled,
			Waiting: migrate.Counts{Referenced: 1}, Complete: true}, false},
		"a derived one unsettled": {migrate.Report{Counts: settled, Derived: migrate.Counts{Referenced: 1}, Complete: true}, false},
		"an estate read in part":  {migrate.Report{Counts: settled, Derived: settled}, false},
	} {
		if got := c.r.Done(); got != c.done {
			t.Errorf("%s: Done() = %v, want %v", name, got, c.done)
		}
	}
}

// digestless is a store that keeps no digest of what it holds, as a bucket
// does of an object uploaded in parts.
type digestless struct{ *memobj.Backend }

func (d digestless) Stat(ctx context.Context, name string) (objstore.Info, error) {
	info, err := d.Backend.Stat(ctx, name)
	info.Digest = ""
	return info, err
}

// WHAT A WAITING HARNESS MEMORY NAMES IS COPIED, BY ITS KEY ALONE, whether or
// not the source keeps a digest to check the copy by, and is counted apart.
// One the source has lost, or cannot read, holds nothing up and is no file.
//
// Mutations, each red: leave the listing out of the pass; copy one with no
// digest unchecked, at the empty one its source states.
func TestAStoreMoveCopiesWhatWaitsByItsKey(t *testing.T) {
	t.Parallel()
	for _, keeps := range []bool{true, false} {
		f := newFixture(t, 2)
		first, second, lost := f.put("a sealed database"), f.put("another one"), f.put("one the store lost")
		if err := f.store.Delete(t.Context(), lost.Key); err != nil {
			t.Fatal(err)
		}
		if !keeps {
			store, err := objstore.NewStore(digestless{f.from})
			if err != nil {
				t.Fatal(err)
			}
			f.store = store
		}
		f.waits = [][]objstore.Key{{first.Key, second.Key, lost.Key}}
		r, err := f.run(true)
		want := migrate.Counts{Referenced: 3, Copied: 2, CopiedBytes: first.Size + second.Size, Unreadable: 1}
		if err != nil || r.Copied != 2 || r.Unreadable != 0 || len(r.Files) != 0 || r.Waiting != want || !r.Done() {
			t.Fatalf("a source keeping digests (%v): the pass = %+v, %v; want both files and %+v waiting, done",
				keeps, r, err, want)
		}
		for _, o := range []objstore.Object{first, second} {
			if info, err := f.target.Stat(t.Context(), o.Key.Name()); err != nil || info.Digest != o.Hash {
				t.Errorf("a source keeping digests (%v): the target holds %s as %+v, %v; want its bytes",
					keeps, o.Key, info, err)
			}
		}
	}
}

// WHAT IS FILED BEFORE THE FENCE CLOSES IS COPIED BEHIND IT, and what was
// copied before it is neither copied nor counted again.
//
// Mutations, each red: do not list what waits again behind the fence; list it
// again before the fence; hand on one listed before.
func TestAFinalPassCopiesWhatWasFiledBeforeItsFenceClosed(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 2)
	before, after := f.put("a sealed database"), f.put("one filed while the pass copied")
	f.waits = [][]objstore.Key{{before.Key}}
	r, err := f.final(func(ctx context.Context) error {
		if _, err := f.target.Stat(ctx, before.Key.Name()); err != nil {
			t.Errorf("the fence closed before the pass copied what waited: %v", err)
		}
		f.waits = [][]objstore.Key{{before.Key, after.Key}}
		return nil
	})
	want := migrate.Counts{Referenced: 2, Copied: 2, CopiedBytes: before.Size + after.Size}
	if err != nil || r.Waiting != want || !r.Done() || f.lists != 2 {
		t.Fatalf("the final pass = %+v, %v over %d listings; want %+v waiting over two", r, err, f.lists, want)
	}
	if _, err := f.target.Stat(t.Context(), after.Key.Name()); err != nil {
		t.Errorf("the target lacks what was filed before the fence closed: %v", err)
	}
}

// AN UNREAD LIST FAILS THE PASS, before its fence and behind it: what it does
// not name may be the only copy, in a store the operator then deletes. A fence
// that does not close fails it too, and an estate read in part never reaches it.
//
// Mutations, each red: take a failed listing as an empty one, at either read;
// drop the fence's error; close the fence whatever the pass found.
func TestAnUnreadListOfWhatWaitsFailsThePass(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 1)
	f.waits = [][]objstore.Key{nil}
	fences := 0
	fence := func(context.Context) error { fences++; return nil }
	if r, err := f.final(fence); err == nil || fences != 0 {
		t.Errorf("a pass over an unread list = %+v, %v after %d fences; want it failed before any", r, err, fences)
	}
	f.waits, f.lists = [][]objstore.Key{{}, nil}, 0
	if r, err := f.final(fence); err == nil || fences != 1 {
		t.Errorf("a list unread behind the fence = %+v, %v after %d fences; want it failed after one", r, err, fences)
	}
	f.waits, f.lists = nil, 0
	open := errors.New("a node still takes")
	if _, err := f.final(func(context.Context) error { return open }); !errors.Is(err, open) || f.lists != 1 {
		t.Errorf("a fence that did not close answered %v over %d listings, want its own error and one", err, f.lists)
	}
	f.src.incomplete = true
	if r, err := f.final(fence); err != nil || r.Done() || fences != 1 {
		t.Errorf("an estate read in part = %+v, %v after %d fences; want it not done and no fence closed", r, err, fences)
	}
}
