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

// A FOLLOW-UP NAMING ITS WORK ITEM IS RETAINED BY A BUILD THAT WOULD APPLY IT
// WITHOUT THE ITEM, and one naming none is read by the first build that reads a
// follow-up at all, which is what an engine sets beside an older node.
//
// Mutation: drop the item's row from versionedFields, or name it since the
// follow-ups' own version, and the first case goes red.
func TestAFollowUpNamingItsItemIsRetainedByAnOlderReader(t *testing.T) {
	t.Parallel()
	due := monday.Add(time.Hour)
	for name, tc := range map[string]struct {
		item  *types.WorkItem
		reads int
	}{
		"on a task": {&types.WorkItem{Backend: types.WorkWorklet, ID: "t-1", Key: "ENG-1", Project: "ENG"},
			followUpItemVersion},
		"on none": {nil, followUpVersion},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			encoded := newEstate(t).encode(SeatSubject("ana"), OpFollowUpSet, seatScope("ana"),
				FollowUpSet{V: baseRecordVersion, Handle: "ana", ID: uuid.NewString(),
					Turn: "0192f3c4-1d2e-7a8b-9c0d-1e2f3a4b5c6d", Task: "Check the deploy.", At: due, Until: due,
					Next: due, WorkingFor: &types.WorkingFor{Kind: types.WorkingForNobody}, WorkItem: tc.item})
			env, err := Domain{}.Envelope(encoded)
			if err != nil {
				t.Fatalf("envelope the set: %v", err)
			}
			if env.V != tc.reads || env.ReadableBy(tc.reads-1) || !env.ReadableBy(tc.reads) {
				t.Errorf("the set is stamped %d, want %d: a build reading %d must retain it", env.V, tc.reads,
					tc.reads-1)
			}
		})
	}
}
