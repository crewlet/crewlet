package companyexport

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
)

// reserved is a store backend holding a byte reservation, as the default
// `nats` bucket does, used up to used.
type reserved struct {
	objstore.Backend
	used, max int64
}

func (r reserved) Usage(context.Context) (objstore.Usage, error) {
	return objstore.Usage{Bytes: r.used, MaxBytes: r.max}, nil
}

func (r *rig) start(t *testing.T, x *Exporter) coord.CompanyExport {
	t.Helper()
	e, err := x.Start(t.Context(), coord.CompanyExportByOperate, "ada@example.com")
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// A PART IS NAMED ONLY WITHIN objstore.RecordWithin OF ITS KEY'S MINTING
// (ADR-0206): a key the collector may already have judged is never written
// on a record, and the export fails visibly instead.
//
// Mutation: drop the check before a part is recorded, and the stale part is
// named.
func TestAPartMintedTooLongAgoIsNeverNamed(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	behind := func() time.Time { return r.clock.now().Add(-objstore.RecordWithin - time.Minute) }
	store, err := objstore.NewStoreAt(memobj.NewAt(behind), behind)
	if err != nil {
		t.Fatal(err)
	}
	r.store = store
	x := r.node("node-a", "Acme")
	e := r.start(t, x)
	x.Pass(t.Context())
	got, _ := x.Find(t.Context(), e.ID)
	if got.State != coord.CompanyExportFailed || got.Failure != FailureTimedOut || len(got.Parts) != 0 {
		t.Errorf("an export whose part was minted too long ago is %+v; want failed, naming no part", got)
	}
}

// AN EXPORT NOBODY BUILDS FAILS AND IS FORGOTTEN: with no node able to build
// it, it fails once BuildWithin has passed and goes once it expires, so a
// record never holds parts for ever.
func TestAnAbandonedExportFailsAndIsForgotten(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	x := r.node("node-a", "Acme")
	x.o.Sections = func() []Section { return nil }
	e := r.start(t, x)
	x.Pass(t.Context())
	if got, _ := x.Find(t.Context(), e.ID); got.State != coord.CompanyExportBuilding {
		t.Fatalf("an export inside its bound is %+v", got)
	}
	r.clock.advance(BuildWithin + time.Second)
	x.Pass(t.Context())
	if got, _ := x.Find(t.Context(), e.ID); got.State != coord.CompanyExportFailed || got.Failure != FailureTimedOut {
		t.Fatalf("an export nobody built is %+v; want failed, timed_out", got)
	}
	r.clock.advance(Lifetime + objstore.ReadBudget(PartBytes) + time.Second)
	x.Pass(t.Context())
	if _, err := x.Find(t.Context(), e.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("an expired failed export is still kept: %v", err)
	}
}

// AN EXPORT NEVER FILLS A RESERVED STORE: a part that would take the bucket
// past RoomShare fails the export as no_room before it is stored.
func TestAnExportNeverFillsAReservedStore(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	store, err := objstore.NewStoreAt(reserved{Backend: memobj.NewAt(r.clock.now), used: 790, max: 1000}, r.clock.now)
	if err != nil {
		t.Fatal(err)
	}
	r.store = store
	x := r.node("node-a", "Acme")
	e := r.start(t, x)
	x.Pass(t.Context())
	if got, _ := x.Find(t.Context(), e.ID); got.State != coord.CompanyExportFailed || got.Failure != FailureNoRoom {
		t.Errorf("an export into a nearly full bucket is %+v; want failed, no_room", got)
	}
}

// AN ARCHIVE THE STORE LOST FAILS VISIBLY: a store move leaves an export's
// parts behind, and its link then says the export is not ready, the export
// failed as lost, rather than serving part of an archive.
func TestAnArchiveTheStoreLostFailsVisibly(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	x := r.node("node-a", "Acme")
	e := r.start(t, x)
	x.Pass(t.Context())
	ready, _ := x.Find(t.Context(), e.ID)
	if err := r.store.Delete(t.Context(), ready.Parts[0].Key); err != nil {
		t.Fatal(err)
	}
	if _, err := x.Open(t.Context(), e.ID, r.secretOf(e.ID)); !errors.Is(err, ErrNotReady) {
		t.Fatalf("an archive the store lost opened: %v", err)
	}
	if got, _ := x.Find(t.Context(), e.ID); got.State != coord.CompanyExportFailed || got.Failure != FailureLost {
		t.Errorf("an export whose parts are gone is %+v; want failed, lost", got)
	}
}

// NO EXPORT STARTS WHILE THE FLEET CANNOT KEEP ITS PARTS, saying why.
func TestNoExportStartsWhileTheFleetCannotKeepItsParts(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	x := r.node("node-a", "Acme")
	x.o.Ready = func(context.Context) (string, error) { return "a rolling upgrade is under way", nil }
	if _, err := x.Start(t.Context(), coord.CompanyExportByOperate, "ada@example.com"); !errors.Is(err, ErrNotYet) {
		t.Fatalf("a start while the fleet cannot keep parts = %v; want ErrNotYet", err)
	}
	if all, _ := r.fleet.ListCompanyExports(t.Context()); len(all) != 0 {
		t.Errorf("a refused start left %+v", all)
	}
}
