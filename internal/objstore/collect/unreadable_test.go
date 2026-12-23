package collect

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/objstore"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// recordsPrefix is the bucket prefix [recordsIn]'s store keeps its records under.
const recordsPrefix = "collect"

// recordsIn is the coordination store on a broker that keeps it under dir, until stop:
// one started there again has none of its records in memory.
func recordsIn(t *testing.T, dir string) (fleet *kv.FleetStore, stop func()) {
	t.Helper()
	srv, err := js.StartServer(t.Context(), js.Config{ServerName: "member", StoreDir: dir,
		StoreMaxBytes: brokertest.StoreMaxBytes})
	if err != nil {
		t.Fatalf("start the broker: %v", err)
	}
	t.Cleanup(srv.Shutdown)
	nc, err := srv.Conn()
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	client, err := jsapi.Embedded().Client(nc)
	if err != nil {
		t.Fatalf("a client: %v", err)
	}
	fleet, err = kv.OpenFleet(t.Context(), client, kv.FleetConfig{BucketPrefix: recordsPrefix, Reach: kv.InProcess,
		MaxRateWindow: time.Minute, MaxClaimTTL: 10 * time.Minute, LedgerRetention: time.Hour, FireRetention: time.Hour,
		FollowRetention: time.Hour, RebaseRetention: time.Hour, BudgetRetention: 24 * time.Hour,
		StatusFreshness: 10 * time.Minute, CustodyRetention: time.Hour})
	if err != nil {
		t.Fatalf("open the coordination store: %v", err)
	}
	if err := fleet.KeepHarnessPending(t.Context(), func(context.Context) error { return nil }); err != nil {
		t.Fatalf("keep the harness pending bucket: %v", err)
	}
	return fleet, func() {
		nc.Close()
		srv.Shutdown()
	}
}

// A COLLECTION WHOSE RECORDS THEIR SERVER CANNOT READ DELETES NOTHING, and the next one
// after it can is whole. The server lists no name for a record it cannot read, so a
// listing that takes its word names none of these objects, or only some, and every other
// one goes a day after it was stored: finished exports, and memory that waits.
//
// Mutation: take a read's "no message" for a record that is gone
// ([jsapi.Leader.Confirm]), and the objects are deleted.
func TestACollectionWhoseRecordsCannotBeReadDeletesNothing(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		// file puts a record of the store that names o, the i'th.
		file func(t *testing.T, fleet *kv.FleetStore, now time.Time, i int, o objstore.Object)
		// named is the collection's source over those records.
		named func(fleet *kv.FleetStore) Source
		// fault makes the records, or some, unreadable in the store under dir.
		fault   func(t *testing.T, dir string) (mend func())
		records int
	}{
		"finished exports": {
			records: 6,
			file: func(t *testing.T, fleet *kv.FleetStore, now time.Time, i int, o objstore.Object) {
				e := coord.CompanyExport{Seq: uint64(i + 1), ID: uuid.New(), State: coord.CompanyExportReady,
					By: coord.CompanyExportByOperate, Sealed: "sealed", Verifier: strings.Repeat("a", 64),
					Parts: []objstore.Object{o}, RequestedAt: now, EndedAt: now, ExpiresAt: now.Add(7 * 24 * time.Hour)}
				if _, made, err := fleet.StartCompanyExport(t.Context(), e); err != nil || !made {
					t.Fatalf("record an export: %v, %v", made, err)
				}
			},
			named: func(fleet *kv.FleetStore) Source {
				return Records(coord.CompanyExportClass, func(ctx context.Context) ([]objstore.Key, error) {
					return coord.CompanyExportParts(ctx, fleet)
				})
			},
			fault: func(t *testing.T, dir string) func() {
				return brokertest.Unopenable(t, dir, "KV_"+recordsPrefix+"_statelog_positions")
			},
		},
		// ONE FILE OF SEVERAL, so a listing that goes on past it hears of the rest.
		"waiting memory, one file of several": {
			records: 12,
			file: func(t *testing.T, fleet *kv.FleetStore, now time.Time, i int, o objstore.Object) {
				p := coord.HarnessPending{HarnessPendingHead: coord.HarnessPendingHead{
					ID: coord.HarnessPendingID{Handle: "ada", Harness: "codex", TakenAt: now, OpID: fmt.Sprint("op-", i)},
					V:  coord.HarnessPendingVersion, Turn: "turn-1", Launch: "launch-1", Changes: 1,
					Databases: []coord.HarnessPendingDatabase{{Path: "memories.sqlite",
						Digest: strings.Repeat("a", 64), Size: o.Size, Object: o.Key}}},
					Body: bytes.Repeat([]byte("s"), 900_000)}
				if made, err := fleet.CreateHarnessPending(t.Context(), p); err != nil || !made {
					t.Fatalf("file a capture: %v, %v", made, err)
				}
			},
			named: func(fleet *kv.FleetStore) Source {
				return Records(coord.HarnessPendingClass, func(ctx context.Context) ([]objstore.Key, error) {
					return coord.HarnessPendingObjects(ctx, fleet)
				})
			},
			fault: func(t *testing.T, dir string) func() {
				return brokertest.UnopenableBlock(t, dir, "KV_"+recordsPrefix+"_harness_pending", 1)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, dir := newHarness(t), brokertest.TempDir(t)
			fleet, stop := recordsIn(t, dir)
			var kept []objstore.Key
			for i := range c.records {
				o := h.putObject(fmt.Sprintf("the object record %d names", i))
				c.file(t, fleet, h.clock.Now(), i, o)
				kept = append(kept, o.Key)
			}
			stray := h.put("named by nothing")
			stop()
			fleet, _ = recordsIn(t, dir)
			collector, err := New(Options{Store: h.store, References: References{h.source, c.named(fleet)}, Now: h.clock.Now})
			if err != nil {
				t.Fatal(err)
			}
			h.clock.advance(PendingGrace + time.Hour)
			lost := func() (n int) {
				for _, k := range kept {
					if !h.held(k) {
						n++
					}
				}
				return n
			}
			mend := c.fault(t, dir)
			if r, err := collector.Collect(t.Context()); err == nil || r.Deleted != 0 || lost() > 0 || !h.held(stray) {
				t.Fatalf("a collection over records their server cannot read = %+v, %v, %d of %d named objects lost; "+
					"want it failed, deleting nothing", r, err, lost(), c.records)
			}
			mend()
			if r, err := collector.Collect(t.Context()); err != nil || !r.Completed || r.Deleted != 1 || lost() > 0 || h.held(stray) {
				t.Fatalf("the collection once they are read = %+v, %v, %d of %d named objects lost; "+
					"want the one object nothing names deleted", r, err, lost(), c.records)
			}
		})
	}
}
