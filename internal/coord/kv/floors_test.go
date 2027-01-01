package kv

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
)

// A FLOOR READ IS TWO OR THREE SMALL REQUESTS (the leader's message, its index, a member's word
// that there is nothing newer) AND CREATES NO CONSUMER.
//
// That is why [FleetStore.Floor] exists: the state-log write fence reads a
// floor on every write at an expectation of zero, and a listing is an index, a
// consumer and a pass over every floor there is. A tap on `$JS.API.>` sees every API request the read
// sends. The listing is the control: the tap must see a listing's consumer,
// or a blind tap would pass a read that lists.
func TestAFloorReadCreatesNoConsumer(t *testing.T) {
	t.Parallel()
	ns, nc := embeddedServer(t)
	fleet := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	ctx := t.Context()
	if err := coordtest.SetFloor(ctx, fleet, coord.TrimFloor{
		Domain: "tracker", Generation: 1, TrimTo: 40, Floor: 40,
		At: time.Now().UTC(), By: "node-a",
	}); err != nil {
		t.Fatalf("PutFloor: %v", err)
	}
	if err := fleet.PutHold(ctx, coord.TrimHold{
		Owner:   "backup",
		Streams: map[string]coord.Position{"LOG": {Stream: "LOG", Generation: 1, Seq: 5}},
	}); err != nil {
		t.Fatalf("PutHold: %v", err)
	}

	requests := tapAPI(t, ns)

	for _, domain := range []string{"tracker", "pages"} {
		if _, _, err := fleet.Floor(ctx, domain); err != nil {
			t.Fatalf("Floor(%s): %v", domain, err)
		}
	}
	read := requests()
	// HOW MANY is a matter of when the leader last gave its word ([jsapi.Proof]).
	if len(read) == 0 || slices.ContainsFunc(read, func(subject string) bool {
		return !strings.HasPrefix(subject, "$JS.API.STREAM.MSG.GET.") && !strings.HasPrefix(subject, "$JS.API.STREAM.INFO.") &&
			!strings.HasPrefix(subject, "$JS.API.DIRECT.GET.")
	}) {
		t.Fatalf("a read of a floor and one of none sent %v, want the leader's message get, "+
			"its index and a direct get alone — anything else is a consumer or a listing the write "+
			"fence would wait on", read)
	}

	// THE CONTROL: a listing of the register, seen by the same tap.
	if _, err := fleet.Holds(ctx); err != nil {
		t.Fatalf("Holds: %v", err)
	}
	listed := requests()
	var created bool
	for _, subject := range listed {
		created = created || strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE.")
	}
	if !created {
		t.Fatalf("the tap saw no consumer created by a listing of the register "+
			"(%v), so it cannot tell a floor read that lists from one that does "+
			"not", listed)
	}
}

// A ROW THE KEY READ CANNOT VOUCH FOR IS RAISED, never read as no floor.
//
// PutFloor validates and keys by domain, so the test writes the bucket
// directly: undecodable bytes, and a valid row under another domain's key.
// Read as absent, either is a domain whose trim never ran, which clears every
// write fence against a log the trim may have moved past.
func TestAFloorRowTheKeyCannotVouchForIsRaised(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	fleet := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	ctx := t.Context()

	if _, err := fleet.positions.Put(ctx, coord.FloorKey("tracker"), []byte("{")); err != nil {
		t.Fatalf("plant an undecodable floor: %v", err)
	}
	row, found, err := fleet.Floor(ctx, "tracker")
	if err == nil {
		t.Fatalf("an undecodable floor read as (%+v, %v) with no error", row, found)
	}
	rowFault(t, "an undecodable row", err)

	other, err := json.Marshal(coord.TrimFloor{Domain: "tracker", Floor: 90, TrimTo: 90,
		At: time.Now().UTC(), By: "node-a"})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if _, err := fleet.positions.Put(ctx, coord.FloorKey("pages"), other); err != nil {
		t.Fatalf("plant a row under another domain's key: %v", err)
	}
	row, found, err = fleet.Floor(ctx, "pages")
	if err == nil {
		t.Fatalf("pages' key holding the tracker's row read as (%+v, %v) with no "+
			"error — a cursor on the pages log compared against the tracker's "+
			"sequences", row, found)
	}
	rowFault(t, "another domain's row under the key", err)
	if !strings.Contains(err.Error(), coord.FloorKey("pages")) {
		t.Fatalf("the refusal %q does not name the damaged key", err)
	}
	// AND IT NAMES WHAT ENDS IT, which is the trim and nobody's hand: a removed key
	// clears every write fence, and nothing wakes the trim for it.
	if !strings.Contains(err.Error(), "until the next trim writes the row anew") ||
		strings.Contains(err.Error(), "purge") {
		t.Fatalf("the refusal %q does not say that the next trim ends it, or sends "+
			"its reader to remove the key", err)
	}

	// AND A STORE THAT DOES NOT ANSWER IS THE OTHER CLASS: nothing is wrong
	// with any row, and the refusal clears by itself when it answers again.
	nc.Close()
	if _, _, err := fleet.Floor(ctx, "tracker"); !errors.Is(err, coord.ErrUnavailable) ||
		errors.Is(err, coord.ErrFloorUnreadable) {
		t.Fatalf("a floor read over a closed connection = %v, want coord.ErrUnavailable "+
			"and not coord.ErrFloorUnreadable — a store that did not answer is no "+
			"damaged row", err)
	}
}

// A DAMAGED ROW IS WRITTEN ANEW BY WHOEVER READ IT, and by nobody else: refused with no
// version it would stay for good, and written blind it would hide a row that came since.
func TestADamagedFloorIsWrittenOnlyOverTheRowThatWasRead(t *testing.T) {
	t.Parallel()
	fleet := openFleetForTest(t, embeddedNATS(t), fmt.Sprintf("f%d", bucketSeq.Add(1)))
	ctx, key := t.Context(), coord.FloorKey("tracker")
	put := func(version, floor uint64) bool {
		t.Helper()
		written, err := fleet.PutFloor(ctx, coord.TrimFloor{Domain: "tracker", Floor: floor, TrimTo: floor,
			At: time.Now().UTC(), By: "node-a", Version: version})
		if err != nil {
			t.Fatalf("PutFloor at version %d: %v", version, err)
		}
		return written
	}
	for what, body := range map[string]string{"undecodable": "{", "another domain's": `{"domain":"pages","floor":7}`} {
		if _, err := fleet.positions.Put(ctx, key, []byte(body)); err != nil {
			t.Fatalf("plant a row: %v", err)
		}
		read, found, err := fleet.Floor(ctx, "tracker")
		rowFault(t, what, err)
		if found || read.Version == 0 || read.Domain != "" || read.Floor != 0 {
			t.Fatalf("%s: it is read as %+v (%v), want its version alone", what, read, found)
		}
		if put(0, 40) || put(read.Version-1, 40) {
			t.Errorf("%s: it was written over by somebody who had not read it", what)
		}
		if !put(read.Version, 90) || put(read.Version, 40) {
			t.Errorf("%s: want whoever read it to write it anew, once", what)
		}
		row, _, err := fleet.Floor(ctx, "tracker")
		if err != nil || row.Floor != 90 {
			t.Fatalf("%s: written anew it reads %+v (%v)", what, row, err)
		}
		// AND A ROW REMOVED SINCE IS NONE: its version is spent, and a new one can be written.
		if err := fleet.positions.Purge(ctx, key); err != nil {
			t.Fatalf("remove the row: %v", err)
		}
		if put(row.Version, 40) || !put(0, 95) {
			t.Errorf("%s: want a removed row written as one that was never there, and not over its version", what)
		}
	}
}

// rowFault holds a refusal of a floor row to its class: the row's fault
// ([coord.ErrFloorUnreadable]), never the store's ([coord.ErrUnavailable]),
// since the two clear in opposite ways and a refusal built on one names the
// remedy by it.
func rowFault(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, coord.ErrFloorUnreadable) || errors.Is(err, coord.ErrUnavailable) {
		t.Fatalf("%s is refused %v, want coord.ErrFloorUnreadable and not "+
			"coord.ErrUnavailable — the store answered, and the row is what is wrong",
			what, err)
	}
}
