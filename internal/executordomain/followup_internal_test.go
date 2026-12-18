package executordomain

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
)

// A FOLLOW-UP ALWAYS NAMES WHOM IT WORKS FOR, at its record's apply too: a set
// naming nobody, a seat without the grants its scheduling turn held, or one
// whose pin no turn holds (types.WorkingFor.PinFault), writes no row on any
// node, while the nobody kind and a seat with its grants (none among them, too)
// do. Mutation: drop the carrier or its pin from the apply's guard, and a row
// is written.
func TestAFollowUpRecordThatNamesNobodyItWorksForWritesNothing(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		w    *types.WorkingFor
		rows int
	}{
		"nobody named":          {nil, 0},
		"a seat without grants": {&types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada"}, 0},
		"the nobody kind":       {&types.WorkingFor{Kind: types.WorkingForNobody}, 1},
		"a seat with no grants": {&types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada",
			Grants: &[]iam.Grant{}}, 1},
		"a seat with a faulty pin": {&types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada",
			Grants: &[]iam.Grant{iam.GrantAdmin}}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEstate(t)
			due := monday.Add(time.Hour)
			set := FollowUpSet{V: baseRecordVersion, Handle: "ana", ID: uuid.NewString(),
				Turn: "0192f3c4-1d2e-7a8b-9c0d-1e2f3a4b5c6d", Task: "Check the deploy.", At: due, Until: due,
				Next: due, WorkingFor: tc.w}
			if _, written := e.apply(SeatSubject("ana"), OpFollowUpSet, seatScope("ana"), set); written != tc.rows {
				t.Errorf("the set wrote %d rows, want %d", written, tc.rows)
			}
		})
	}
}
