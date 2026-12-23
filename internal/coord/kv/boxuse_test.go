package kv

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
)

// A DAMAGED RECORD COSTS ITS OWN SEAT WHAT WAS KEPT OF IT, AND NOBODY ELSE ANYTHING: raised, it
// would keep every node from reading what any agent uses, so that none was given away, and its
// own seat's next run from writing it anew. Its seat is still named, for the sweep of the removed.
//
// Mutations: raise it in either read, or leave it out of the listing.
func TestABoxUseThatDoesNotDecodeIsItsSeatsWithNothingInIt(t *testing.T) {
	t.Parallel()
	fleet := openFleetForTest(t, embeddedNATS(t), fmt.Sprintf("f%d", bucketSeq.Add(1)))
	ctx, swe, qa := t.Context(), uuid.New(), uuid.New()
	used := func(seat uuid.UUID) coord.SeatBoxUse {
		return coord.SeatBoxUse{Seat: seat, Boxes: []coord.BoxUse{{MemoryMiB: 512, At: time.Now().UTC()}}}
	}
	if err := fleet.PutSeatBoxUse(ctx, used(qa)); err != nil {
		t.Fatal(err)
	}
	if _, err := fleet.positions.Put(ctx, coord.BoxUseKey(swe), []byte(`{"seat":7}`)); err != nil {
		t.Fatalf("plant a record that does not decode: %v", err)
	}
	reads := func(what string, boxes int) {
		t.Helper()
		all, err := fleet.ListSeatBoxUses(ctx)
		if err != nil {
			t.Fatalf("%s, the listing: %v", what, err)
		}
		for seat, want := range map[uuid.UUID]int{swe: boxes, qa: 1} {
			i := slices.IndexFunc(all, func(u coord.SeatBoxUse) bool { return u.Seat == seat })
			if i < 0 || len(all[i].Boxes) != want {
				t.Errorf("%s, the listing is %+v; want %d boxes of %s", what, all, want, seat)
			}
			if u, kept, err := fleet.SeatBoxUse(ctx, seat); err != nil || !kept || u.Seat != seat || len(u.Boxes) != want {
				t.Errorf("%s, %s reads (%+v, %v, %v); want %d boxes", what, seat, u, kept, err, want)
			}
		}
	}
	reads("damaged", 0)
	if err := fleet.PutSeatBoxUse(ctx, used(swe)); err != nil {
		t.Fatal(err)
	}
	reads("written anew", 1)
}
