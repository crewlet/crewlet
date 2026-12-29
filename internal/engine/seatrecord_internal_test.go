package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// unlisted is a fleet whose seat access ledgers cannot be listed: a reader of
// one seat's record through a listing fails on it.
// (Embedded under an alias: coord.Fleet declares a method named Fleet.)
type unlisted struct{ wholeFleet }

type wholeFleet = coord.Fleet

func (unlisted) SeatAccessRecords(context.Context, string) (map[string][]byte, error) {
	return nil, errors.New("a reader of one seat's record listed its integration's ledger")
}

// ONE SEAT'S ACCESS RECORD IS READ BY ITS KEY wherever one seat's is asked for:
// a module's credential, issued on every launch and every 15 s poll of a running
// box. A listing of the integration's ledger would carry every other seat's
// record, each up to coord.MaxSeatAccessBytes, across a node's link, and fail
// on any other seat's unreadable one.
//
// Mutation: read it through ledger.Records, and it fails on the listing.
func TestOneSeatsAccessRecordIsReadByItsKey(t *testing.T) {
	t.Parallel()
	e, c := deskEngine(t, deskIssues(time.Hour))
	e.backends.Fleet = unlisted{wholeFleet: e.backends.Fleet}
	_, tokens := e.seatResolver(t.Context(), c, c.Org.AgentSeatByHandle("builder"), toolTokenLife)
	own := tokens.link(buildersDesk)
	if own == nil {
		t.Fatal("premise: builder is on and issued nothing")
	}
	if _, issued := own.Lookup(buildersDesk); !issued {
		t.Errorf("the desk's session: %v", own.err)
	}
}
