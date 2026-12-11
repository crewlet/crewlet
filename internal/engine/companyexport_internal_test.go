package engine

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/collect"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
)

// THE DUTY'S COLLECTOR KEEPS A PART A COMPANY EXPORT'S RECORD NAMES and drops
// it once the record is gone (ADR-0206): the collector the duty runs
// ([Engine.dutyCollector]) reads the records beside the tables, which name no
// part.
//
// Mutation: build the duty's collector without the export records, and the
// part goes while its record stands.
func TestTheDutysCollectorKeepsAPartAnExportRecordNames(t *testing.T) {
	t.Parallel()
	then := time.Now().Add(-2 * collect.PendingGrace)
	var aged atomic.Bool
	aged.Store(true)
	backend := memobj.NewAt(func() time.Time {
		if aged.Load() {
			return then
		}
		return time.Now()
	})
	part := objstore.Object{Key: objstore.KeyAt(then), Hash: objstore.HashOf([]byte("a part")), Size: 6}
	if err := backend.Put(t.Context(), part.Key.Name(), strings.NewReader("a part"), objstore.PutMeta{}); err != nil {
		t.Fatal(err)
	}
	aged.Store(false)
	objects, err := objstore.NewStore(backend)
	if err != nil {
		t.Fatal(err)
	}
	e := unseenNode(t, nil)
	record := coord.CompanyExport{Seq: 1, ID: uuid.New(), State: coord.CompanyExportReady,
		By: coord.CompanyExportByOperate, Sealed: "enc:v1:k1:sealed", Verifier: strings.Repeat("ab", 32),
		Parts: []objstore.Object{part}, RequestedAt: then, EndedAt: then, ExpiresAt: time.Now().Add(time.Hour)}
	stored, _, err := e.backends.Fleet.StartCompanyExport(t.Context(), record)
	if err != nil {
		t.Fatal(err)
	}
	c, err := e.dutyCollector(objects, collect.References{&namedNothing{}})
	if err != nil {
		t.Fatal(err)
	}
	if r, err := c.Collect(t.Context()); err != nil || r.Deleted != 0 {
		t.Fatalf("a pass while the record names the part = %+v, %v", r, err)
	}
	if _, err := objects.Stat(t.Context(), part.Key); err != nil {
		t.Fatalf("the part a record names was collected: %v", err)
	}
	if gone, err := e.backends.Fleet.DeleteCompanyExport(t.Context(), stored); err != nil || !gone {
		t.Fatalf("forget the record: %v %v", gone, err)
	}
	if r, err := c.Collect(t.Context()); err != nil || r.Deleted != 1 {
		t.Fatalf("the pass after the record went = %+v, %v; want the part collected", r, err)
	}
}
