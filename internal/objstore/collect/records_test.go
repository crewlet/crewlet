package collect

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
)

// recordStore is coordination records naming objects, as a job keeps them.
type recordStore struct {
	mu    sync.Mutex
	named []objstore.Key
	err   error
	// lists is how many times it was read, and onList, when set, runs as a
	// read begins.
	lists  int
	onList func()
}

func (r *recordStore) list(context.Context) ([]objstore.Key, error) {
	r.mu.Lock()
	r.lists++
	begins := r.onList
	r.mu.Unlock()
	if begins != nil {
		begins()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.named), r.err
}

// asPinned is a source whose every read is what its rows were at its barrier,
// the oldest an estate may answer, with onBarrier run once that is taken.
type asPinned struct {
	*fakeSource
	at        map[objstore.Key]objstore.Reference
	onBarrier func()
}

func (s *asPinned) Barrier(ctx context.Context) (statelog.Position, error) {
	at, err := s.fakeSource.Barrier(ctx)
	s.mu.Lock()
	s.at = maps.Clone(s.named)
	s.mu.Unlock()
	if s.onBarrier != nil {
		s.onBarrier()
	}
	return at, err
}

func (s *asPinned) Referenced(_ context.Context, among []objstore.Key,
	_ statelog.Position) (map[objstore.Key]struct{}, bool, error) {
	out := map[objstore.Key]struct{}{}
	for _, k := range among {
		if _, ok := s.at[k]; ok {
			out[k] = struct{}{}
		}
	}
	return out, true, nil
}

func (r *recordStore) set(keys []objstore.Key, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.named, r.err = keys, err
}

// withRecords is h's collector over its tables and records as well.
func (h *harness) withRecords(records *recordStore) { h.over(h.source, records) }

// over is h's collector over tables and records.
func (h *harness) over(tables Source, records *recordStore) {
	h.t.Helper()
	c, err := New(Options{Store: h.store, References: References{tables,
		Records("company_export", records.list)}, Now: h.clock.Now})
	if err != nil {
		h.t.Fatal(err)
	}
	h.c = c
}

// AN OBJECT A RECORD NAMES IS KEPT WHILE THE RECORD NAMES IT, past the
// upload's grace, and goes at the first pass after the record lets it go: an
// export's parts live as long as its record, however long that is.
//
// Mutation: drop the records source from the pass, and the part goes a day
// after it was stored.
func TestAnObjectARecordNamesIsKeptUntilTheRecordLetsItGo(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	records := &recordStore{}
	h.withRecords(records)
	part := h.put("an export's part")
	file := h.file("a.md", "a file's bytes").Key
	records.set([]objstore.Key{part}, nil)

	h.clock.advance(7 * 24 * time.Hour)
	if r, err := h.c.Collect(t.Context()); err != nil || r.Deleted != 0 || !r.Completed {
		t.Fatalf("a pass while the record names the part = %+v, %v", r, err)
	}
	if !h.held(part) || !h.held(file) {
		t.Fatal("an object a record or a row names was deleted")
	}
	records.set(nil, nil)
	r, err := h.c.Collect(t.Context())
	if err != nil || r.Deleted != 1 || !r.Completed {
		t.Fatalf("the pass after the record let the part go = %+v, %v; want it deleted", r, err)
	}
	if h.held(part) || !h.held(file) {
		t.Fatal("the pass kept the part no record names, or took the file a row names")
	}
}

// RECORDS THAT CANNOT BE READ DELETE NOTHING: an unread record may name any
// object, so the pass fails rather than judge every part unnamed.
func TestRecordsThatCannotBeReadDeleteNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	records := &recordStore{}
	h.withRecords(records)
	part := h.put("an export's part")
	records.set([]objstore.Key{part}, errors.New("coord: the store is unavailable"))

	h.clock.advance(PendingGrace + time.Hour)
	if r, err := h.c.Collect(t.Context()); err == nil || r.Deleted != 0 {
		t.Fatalf("a pass over unreadable records = %+v, %v; want it failed, deleting nothing", r, err)
	}
	if !h.held(part) {
		t.Fatal("a part an unread record names was deleted")
	}
}

// THE RECORDS ARE READ ONCE A PASS, however many batches it judges, so every
// object is judged by one answer and a pass over a large store asks the
// coordination store once. A pass with nothing past the grace asks nothing.
//
// Mutation: judge by the options' own references rather than the ones read at
// the pin, and the records are read again with every batch.
func TestTheRecordsAreReadOnceAPass(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	records := &recordStore{}
	h.withRecords(records)
	part := h.put("an export's part")
	for i := range 2 * JudgeBatch {
		h.put(fmt.Sprintf("upload %d", i))
	}
	records.set([]objstore.Key{part}, nil)
	if r, err := h.c.Collect(t.Context()); err != nil || r.Deleted != 0 || records.lists != 0 {
		t.Fatalf("a pass within the grace = %+v, %v after %d reads of the records; want none", r, err, records.lists)
	}

	h.clock.advance(PendingGrace + time.Hour)
	r, err := h.c.Collect(t.Context())
	if err != nil || r.Deleted != 2*JudgeBatch || !h.held(part) {
		t.Fatalf("the pass = %+v, %v (the part held %v); want every upload gone and the part kept", r, err,
			h.held(part))
	}
	if records.lists != 1 {
		t.Errorf("the pass read the records %d times, want once", records.lists)
	}
}

// A RECORD THAT BECOMES A ROW WHILE A PASS READS KEEPS ITS OBJECT. A waiting
// harness memory's row is committed before its record goes, so whichever of
// the pass's two reads it lands beside, one of them saw the object named, and
// this holds with the rows as old as their barrier allows.
//
// Mutation: pin the tables before the records are read, and the first case
// deletes the object; judge by the options' own references, and the second
// does.
func TestARecordThatBecomesARowMidPassKeepsItsObject(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		at   func(tables *asPinned, records *recordStore, lands func())
	}{
		{"as the records are read", func(_ *asPinned, records *recordStore, lands func()) { records.onList = lands }},
		{"as the tables are pinned", func(tables *asPinned, _ *recordStore, lands func()) { tables.onBarrier = lands }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			tables, records := &asPinned{fakeSource: h.source}, &recordStore{}
			h.over(tables, records)
			database := h.putObject("a waiting database")
			records.set([]objstore.Key{database.Key}, nil)
			tc.at(tables, records, func() {
				h.source.name(database, "memories.sqlite")
				records.set(nil, nil)
			})

			h.clock.advance(PendingGrace + time.Hour)
			if r, err := h.c.Collect(t.Context()); err != nil || r.Deleted != 0 || !r.Completed {
				t.Fatalf("the pass the row landed in = %+v, %v; want nothing deleted", r, err)
			}
			if !h.held(database.Key) {
				t.Fatal("an object first its record and then its row named was deleted")
			}
		})
	}
}

// A RECORD'S OBJECT IS THE JOB'S, NOT THE COMPANY'S: the audit never asks
// after it, so a part the store lost raises nothing, and it counts against no
// storage limit.
func TestARecordsObjectIsNeitherAuditedNorCounted(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	records := &recordStore{}
	h.withRecords(records)
	h.file("a.md", "a file's bytes")
	records.set([]objstore.Key{objstore.KeyAt(h.clock.Now())}, nil)

	r, err := h.c.Audit(t.Context())
	if err != nil || r.Referenced != 1 || r.Missing != 0 {
		t.Errorf("the audit = %+v, %v; want the file alone asked after and nothing missing", r, err)
	}
	n, complete, err := Records("company_export", records.list).Stored(t.Context())
	if err != nil || !complete || n != (objstore.Amount{}) {
		t.Errorf("the records are counted as %+v (complete %v, %v); want none", n, complete, err)
	}
}
