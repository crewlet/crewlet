package executordomain

import (
	"slices"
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
			set := FollowUpSet{Handle: "ana", ID: uuid.NewString(),
				Turn: "0192f3c4-1d2e-7a8b-9c0d-1e2f3a4b5c6d", Task: "Check the deploy.", At: due, Until: due,
				Next: due, WorkingFor: tc.w}
			if _, written := e.apply(SeatSubject("ana"), OpFollowUpSet, seatScope("ana"), set); written != tc.rows {
				t.Errorf("the set wrote %d rows, want %d", written, tc.rows)
			}
		})
	}
}

// A FOLLOW-UP NAMING ITS WORK ITEM, ITS ORDER, WHOSE WORDS IT CAME WITH OR A PERSON'S WORD IS RETAINED BY A
// BUILD THAT WOULD APPLY IT WITHOUT, and one naming none is read by the first build that reads
// a follow-up at all, which is what an engine sets beside an older node.
//
// Mutation: drop either's row from versionedFields, and its case goes red.
func TestAFollowUpNamingItsItemIsRetainedByAnOlderReader(t *testing.T) {
	t.Parallel()
	due := monday.Add(time.Hour)
	for name, tc := range map[string]struct {
		item  *types.WorkItem
		asked types.Asked
		words string
		needs []string
	}{
		"on a task": {item: &types.WorkItem{Backend: types.WorkWorklet, ID: "t-1", Key: "ENG-1", Project: "ENG"},
			needs: []string{opFollowUpSetField, fieldFollowUpItem}},
		"with its order": {asked: types.Asked{Order: "jane, in chat: Check it."},
			needs: []string{opFollowUpSetField, fieldFollowUpAsked}},
		"with an outsider's words": {words: types.WordsUntold,
			needs: []string{opFollowUpSetField, fieldFollowUpWords}},
		"with them and a person's word": {words: types.WordsUntold, asked: types.Asked{Order: "jane, in chat: Yes, on Monday.", Freed: true},
			needs: []string{opFollowUpSetField, fieldFollowUpWords, fieldFollowUpAsked, fieldFollowUpFreed}},
		"with none of them": {needs: []string{opFollowUpSetField}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			encoded := newEstate(t).encode(SeatSubject("ana"), OpFollowUpSet, seatScope("ana"),
				FollowUpSet{Handle: "ana", ID: uuid.NewString(),
					Turn: "0192f3c4-1d2e-7a8b-9c0d-1e2f3a4b5c6d", Task: "Check the deploy.", At: due, Until: due,
					Next: due, WorkingFor: &types.WorkingFor{Kind: types.WorkingForNobody, WordsOf: tc.words},
					WorkItem: tc.item, Asked: tc.asked})
			env, err := Domain{}.Envelope(encoded)
			if err != nil {
				t.Fatalf("envelope the set: %v", err)
			}
			slices.Sort(tc.needs)
			if got := slices.Sorted(slices.Values(env.Needs)); !slices.Equal(got, tc.needs) {
				t.Errorf("the set needs %q, want %q: a build that lacks one of them must retain it", got, tc.needs)
			}
		})
	}
}
