package seataccess_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// A SEAT'S RECORD READS PAST ANOTHER SEAT'S UNREADABLE ONE. Every seat's
// record of one integration shares one listing, and one record this build
// cannot decode is the whole listing's refusal for a sync; a read of one seat
// decodes that seat's alone, so another seat's record never takes it away.
//
// Mutation: answer SeatRecord through Records and the unreadable neighbour
// refuses the read.
func TestASeatsRecordReadsPastAnotherSeatsUnreadableOne(t *testing.T) {
	t.Parallel()
	fleet := memory.NewFleet()
	ledger, err := seataccess.NewCoordLedger(fleet)
	if err != nil {
		t.Fatal(err)
	}
	mine, err := json.Marshal(seataccess.Record{Kind: integration.KindAtlassian, Handle: "ceo"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := fleet.PutSeatAccessRecord(ctx, string(integration.KindAtlassian), "ceo", mine); err != nil {
		t.Fatal(err)
	}
	if err := fleet.PutSeatAccessRecord(ctx, string(integration.KindAtlassian), "sre", []byte("{")); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Records(ctx, integration.KindAtlassian); err == nil {
		t.Fatal("the premise: the listing reads past an unreadable record")
	}
	rec, found, err := ledger.SeatRecord(ctx, integration.KindAtlassian, "ceo")
	if err != nil || !found || rec.Handle != "ceo" || rec.Kind != integration.KindAtlassian {
		t.Fatalf("the seat's own record reads %+v, %v, %v", rec, found, err)
	}
	if _, found, err := ledger.SeatRecord(ctx, integration.KindAtlassian, "nobody"); err != nil || found {
		t.Errorf("a seat with no record reads %v, %v", found, err)
	}
	if _, _, err := ledger.SeatRecord(ctx, integration.KindAtlassian, "sre"); err == nil {
		t.Error("the unreadable record reads as a record")
	}
}

// listingsCounted is the seat access ledger counting its listings: of one
// integration (listed), and of the whole ledger (listedWhole).
type listingsCounted struct {
	coord.SeatAccess
	listed, listedWhole atomic.Int32
}

func (l *listingsCounted) AllSeatAccessRecords(ctx context.Context) (map[string]map[string][]byte, error) {
	l.listedWhole.Add(1)
	return l.SeatAccess.AllSeatAccessRecords(ctx)
}

func (l *listingsCounted) SeatAccessRecords(ctx context.Context, kind string) (map[string][]byte, error) {
	l.listed.Add(1)
	return l.SeatAccess.SeatAccessRecords(ctx, kind)
}

// A SEAT'S RECORD IS READ ALONE: a turn reads its seat's record on the seat's
// node, and a listing of the integration's ledger would carry every other
// seat's record across that node's link, each up to MaxSeatAccessBytes, in a
// time given to one.
//
// Mutation: answer SeatRecord through the listing again, and it is counted.
func TestASeatsRecordIsReadAlone(t *testing.T) {
	t.Parallel()
	fleet := memory.NewFleet()
	store := &listingsCounted{SeatAccess: fleet}
	ledger, err := seataccess.NewCoordLedger(store)
	if err != nil {
		t.Fatal(err)
	}
	for _, handle := range []string{"ceo", "sre"} {
		value, err := json.Marshal(seataccess.Record{Kind: integration.KindAtlassian, Handle: handle})
		if err != nil {
			t.Fatal(err)
		}
		if err := fleet.PutSeatAccessRecord(t.Context(), string(integration.KindAtlassian), handle, value); err != nil {
			t.Fatal(err)
		}
	}
	rec, found, err := ledger.SeatRecord(t.Context(), integration.KindAtlassian, "sre")
	if err != nil || !found || rec.Handle != "sre" {
		t.Fatalf("the seat's record reads %+v, %v, %v", rec, found, err)
	}
	if n := store.listed.Load(); n != 0 {
		t.Errorf("reading one seat's record listed its integration's ledger %d times", n)
	}
}

// THE WHOLE LEDGER IS ONE LISTING, however many integrations hold records:
// the atlas reads it on every turn, and a listing per integration was a pass
// over the bucket each, one after another (crewlet/crewlet#2037). An
// integration holding a record this build cannot decode is raised and left
// out, and every other one is still answered, as its own listing would be.
//
// Mutation: read AllRecords through Records for each integration, and the
// listings are counted.
func TestTheWholeLedgerIsReadInOneListing(t *testing.T) {
	t.Parallel()
	fleet := memory.NewFleet()
	store := &listingsCounted{SeatAccess: fleet}
	ledger, err := seataccess.NewCoordLedger(store)
	if err != nil {
		t.Fatal(err)
	}
	kinds := integration.Kinds[:4]
	for _, kind := range kinds {
		value, err := json.Marshal(seataccess.Record{Kind: kind, Handle: "sre"})
		if err != nil {
			t.Fatal(err)
		}
		if err := fleet.PutSeatAccessRecord(t.Context(), string(kind), "sre", value); err != nil {
			t.Fatal(err)
		}
	}
	unreadable := kinds[0]
	if err := fleet.PutSeatAccessRecord(t.Context(), string(unreadable), "cto", []byte("{")); err != nil {
		t.Fatal(err)
	}
	all, err := ledger.AllRecords(t.Context())
	if err == nil || !strings.Contains(err.Error(), "cto's "+string(unreadable)) {
		t.Errorf("reading past cto's unreadable %s record answered %v, want an error naming it", unreadable, err)
	}
	for _, kind := range kinds[1:] {
		if rec, held := all[kind]["sre"]; !held || rec.Kind != kind || rec.Handle != "sre" {
			t.Errorf("%s's record reads %+v (held %v), want sre's", kind, rec, held)
		}
	}
	if _, held := all[unreadable]; held {
		t.Errorf("%s, holding an unreadable record, was answered as read", unreadable)
	}
	if whole, one := store.listedWhole.Load(), store.listed.Load(); whole != 1 || one != 0 {
		t.Errorf("reading the whole ledger of %d integrations listed it whole %d times and one "+
			"integration at a time %d times, want once and never", len(kinds), whole, one)
	}
}
