package engine

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
)

// A REMOVED SEAT'S BOX USES GO WITH IT, so a handle used again asks the
// default size for its first box; another seat's stay.
//
// Mutation: skip the sweep, or sweep every seat, and this goes red.
func TestARemovedSeatLeavesNoBoxUse(t *testing.T) {
	t.Parallel()
	e, fleet := boxedEngine(t)
	ctx := t.Context()
	for _, seat := range []string{"ceo", "ghost"} {
		if err := fleet.PutSeatBoxUse(ctx, coord.SeatBoxUse{Seat: seatOf(seat),
			Boxes: []coord.BoxUse{{MemoryMiB: 3000, At: time.Now()}}}); err != nil {
			t.Fatalf("PutSeatBoxUse: %v", err)
		}
	}
	origin := coord.RevisionOrigin{Author: "maya", AuthorKind: iam.ActorHuman, Source: "api", CreatedAt: time.Now()}
	activated, err := fleet.Activate(ctx, coord.ActivationRequest{RevisionID: "rev-1", Payload: []byte("{}"),
		At: time.Now(), Origin: origin})
	if err != nil {
		t.Fatalf("Activate: %v", err)
	}
	next := companyFor(t, "name: Acme\nroles:\n  - name: CEO\n    handle: ceo\n")
	next.ActivatedAt = activated.At
	e.clearRemovedBoxUses(ctx, next)
	all, err := fleet.ListSeatBoxUses(ctx)
	if err != nil || len(all) != 1 || all[0].Seat != ceoSeat {
		t.Errorf("after the ghost seat left the box uses are %+v (%v), want ceo's alone", all, err)
	}
}
