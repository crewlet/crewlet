package companyexport

import (
	"bytes"
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/collect"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
)

// reserved is a store backend holding a byte reservation of max, as the
// default `nats` bucket does: its use is used beside what it stores.
type reserved struct {
	objstore.Backend
	used *atomic.Int64
	max  int64
}

func (r reserved) Usage(ctx context.Context) (objstore.Usage, error) {
	n := r.used.Load()
	err := r.List(ctx, func(i objstore.Info) error {
		n += i.Size
		return nil
	})
	return objstore.Usage{Bytes: n, MaxBytes: r.max}, err
}

// reservedStore is a store of the rig's clock holding a reservation, used
// beside what it stores; the second answer moves what else uses it.
func (r *rig) reservedStore(t *testing.T, used, reservation int64) (*objstore.Store, *atomic.Int64) {
	t.Helper()
	other := &atomic.Int64{}
	other.Store(used)
	store, err := objstore.NewStoreAt(reserved{Backend: memobj.NewAt(r.clock.now), used: other, max: reservation},
		r.clock.now)
	if err != nil {
		t.Fatal(err)
	}
	return store, other
}

// archiveSize is how many bytes the rig's archive takes, built once on a
// store of its own.
func archiveSize(t *testing.T) int64 {
	t.Helper()
	r := newRig(t)
	x := r.node("node-a", "Acme")
	e := r.start(t, x)
	x.Pass(t.Context())
	built, _ := x.Find(t.Context(), e.ID)
	if built.State != coord.CompanyExportReady {
		t.Fatalf("premise: the measuring export is %+v", built)
	}
	return built.Size()
}

func (r *rig) start(t *testing.T, x *Exporter) coord.CompanyExport {
	t.Helper()
	e, err := x.Start(t.Context(), coord.CompanyExportByOperate, ada)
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

// lateNaming is the company's records failing the first write that names a
// second part, the rig's clock moving past objstore.RecordWithin as it fails:
// a store that holds a part's naming back until its key is stale.
type lateNaming struct {
	*memory.Fleet
	clock  *clock
	failed atomic.Bool
}

func (f *lateNaming) UpdateCompanyExport(ctx context.Context, e coord.CompanyExport) (coord.CompanyExport, bool,
	error) {
	if len(e.Parts) == 2 && f.failed.CompareAndSwap(false, true) {
		f.clock.advance(objstore.RecordWithin + time.Minute)
		return coord.CompanyExport{}, false, errors.New("the coordination store is electing a leader")
	}
	return f.Fleet.UpdateCompanyExport(ctx, e)
}

// A PART HELD BACK PAST objstore.RecordWithin NEVER LEAVES THE ARCHIVE SHORT:
// a write that lands once the key is stale names nothing, and the export
// fails instead of serving the parts either side of it as the archive.
//
// Mutation: take the landed write for the part's naming, and the export ends
// ready without its second part.
func TestAPartHeldBackPastItsBoundFailsTheExport(t *testing.T) {
	t.Parallel()
	size := archiveSize(t)
	r := newRig(t)
	x := r.node("node-a", "Acme")
	x.o.Exports, x.renewEvery = &lateNaming{Fleet: r.fleet, clock: r.clock}, time.Millisecond
	x.partBytes = size/3 + 1 // three parts
	e := r.start(t, x)
	x.Pass(t.Context())
	got, _ := x.Find(t.Context(), e.ID)
	if got.State != coord.CompanyExportFailed || got.Failure != FailureTimedOut || len(got.Parts) != 0 {
		t.Errorf("an export whose second part was named too late is %s %q with %d parts; want failed %s, "+
			"naming no part", got.State, got.Failure, len(got.Parts), FailureTimedOut)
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

// AN EXPORT TAKES A RESERVED STORE TO FOUR FIFTHS AND NO FURTHER: an
// archive that leaves the bucket at the RoomShare line is built, and one a
// byte past it fails as no_room, counted by the bytes it streams.
//
// Mutation: charge each part its whole PartBytes, and the archive that fits
// fails too.
func TestAnExportTakesAReservedStoreToFourFifthsAndNoFurther(t *testing.T) {
	t.Parallel()
	size := archiveSize(t)
	var reservation int64 = 1 << 20
	line := int64(RoomShare * float64(reservation))
	for _, c := range []struct {
		name    string
		used    int64
		failure string
	}{
		{"an archive that reaches the line", line - size, ""},
		{"an archive a byte past it", line - size + 1, FailureNoRoom},
	} {
		r := newRig(t)
		r.store, _ = r.reservedStore(t, c.used, reservation)
		x := r.node("node-a", "Acme")
		e := r.start(t, x)
		x.Pass(t.Context())
		got, _ := x.Find(t.Context(), e.ID)
		if got.Failure != c.failure || (c.failure == "") != (got.State == coord.CompanyExportReady) {
			t.Errorf("%s (%d bytes, %d used of %d) is %s %q; want failure %q", c.name, size, c.used, reservation,
				got.State, got.Failure, c.failure)
		}
	}
}

// A FAILED EXPORT FREES ITS ROOM AT THE NEXT COLLECTION: it names no part, so
// what it stored before it failed is the collector's at once, and the next
// export has the room it took.
//
// Mutation: keep a failed export's parts on its record, and the collection
// frees nothing and the next export fails no_room too.
func TestAFailedExportFreesItsRoomAtTheNextCollection(t *testing.T) {
	t.Parallel()
	size := archiveSize(t)
	r := newRig(t)
	var reservation int64 = 1 << 20
	line := int64(RoomShare * float64(reservation))
	store, other := r.reservedStore(t, line-size+1, reservation)
	r.store = store
	x := r.node("node-a", "Acme")
	x.partBytes = size/2 + 1 // its first part fits, its second crosses the line
	failed := r.start(t, x)
	x.Pass(t.Context())
	if got, _ := x.Find(t.Context(), failed.ID); got.Failure != FailureNoRoom || len(got.Parts) != 0 {
		t.Fatalf("an export a byte past the line is %+v; want failed no_room, naming no part", got)
	}
	collector, err := collect.New(collect.Options{Store: store, Now: r.clock.now,
		References: collect.References{collect.Records(coord.CompanyExportClass, func(ctx context.Context) (
			[]objstore.Key, error) {
			return coord.CompanyExportParts(ctx, r.fleet)
		})}})
	if err != nil {
		t.Fatal(err)
	}
	r.clock.advance(collect.PendingGrace + time.Second)
	if report, err := collector.Collect(t.Context()); err != nil || report.Deleted != 1 {
		t.Fatalf("the collection after the failure = %+v, %v; want the stored part collected", report, err)
	}
	other.Store(line - size) // room for exactly one archive, once the failed one's part is gone
	next := r.start(t, x)
	x.Pass(t.Context())
	if got, _ := x.Find(t.Context(), next.ID); got.State != coord.CompanyExportReady {
		t.Errorf("the export after the collection is %s %q; want ready", got.State, got.Failure)
	}
}

// A PART IS CHARGED THE ROOM ITS EXPORT'S EARLIER PARTS LEFT: the store's use
// as each part begins holds those before it, so an archive of three parts
// fits only where all three do.
func TestEachPartIsChargedTheRoomTheOnesBeforeItLeft(t *testing.T) {
	t.Parallel()
	content := bytes.Repeat([]byte("0123456789"), 25) // 250 bytes: parts of 100, 100, 50
	for _, c := range []struct {
		used  int64
		parts int
		err   error
	}{{550, 3, nil}, {551, 2, ErrNoRoom}} {
		r := newRig(t)
		store, _ := r.reservedStore(t, c.used, 1000)
		var parts []objstore.Object
		err := putParts(t.Context(), store, bytes.NewReader(content), 100, 3, func(o objstore.Object) error {
			parts = append(parts, o)
			return nil
		})
		if !errors.Is(err, c.err) || len(parts) != c.parts {
			t.Errorf("250 bytes into 1000 reserved, %d used: %d parts, %v; want %d, %v", c.used, len(parts), err,
				c.parts, c.err)
		}
	}
}

// AN ARCHIVE THE STORE LOST FAILS VISIBLY: a store move leaves an export's
// parts behind, and its link's read and fetch then say the export is not
// ready, the export failed as lost, rather than serving part of an archive.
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
	if _, err := x.Admit(t.Context(), e.ID, r.secretOf(e.ID)); !errors.Is(err, ErrNotReady) {
		t.Fatalf("the link's read of an archive the store lost = %v; want it not ready", err)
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
	if _, err := x.Start(t.Context(), coord.CompanyExportByOperate, ada); !errors.Is(err, ErrNotYet) {
		t.Fatalf("a start while the fleet cannot keep parts = %v; want ErrNotYet", err)
	}
	if all, _ := r.fleet.ListCompanyExports(t.Context()); len(all) != 0 {
		t.Errorf("a refused start left %+v", all)
	}
}
