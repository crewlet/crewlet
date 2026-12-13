package collect

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
)

// recordStore is coordination records naming objects, as a job keeps them.
type recordStore struct {
	mu    sync.Mutex
	named []objstore.Key
	err   error
}

func (r *recordStore) list(context.Context) ([]objstore.Key, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.named), r.err
}

func (r *recordStore) set(keys []objstore.Key, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.named, r.err = keys, err
}

// withRecords is h's collector over its tables and records as well.
func (h *harness) withRecords(records *recordStore) {
	h.t.Helper()
	c, err := New(Options{Store: h.store, References: References{h.source,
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
	n, complete, err := Records("company_export", records.list).StoredBytes(t.Context())
	if err != nil || !complete || n != 0 {
		t.Errorf("the records' stored bytes = %d (complete %v, %v); want none", n, complete, err)
	}
}
