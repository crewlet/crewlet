package session_test

import (
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A PERSON STANDS WITH NOBODY SIGNED IN: what ends their sign-ins says nothing
// of whether they are somebody and may act, and what a node cannot say of them
// is never read as no. Mutation: judge the session row the identity carries, or
// leave out the generation the rows hold, and signing out ends the person.
func TestAPersonsStandingAsksNothingOfASignIn(t *testing.T) {
	t.Parallel()
	const person = "018f3a9c-0000-7000-8000-0000000000aa"
	for _, tc := range []struct {
		name  string
		since uint64
		world func(*session.Identity, *error)
		row   session.Row
	}{
		{"they may act", 4096, func(*session.Identity, *error) {}, session.RowValid},
		{"with no position known of them", 0, func(*session.Identity, *error) {}, session.RowValid},
		{"every session of the company was ended", 4096, func(i *session.Identity, _ *error) {
			i.Generation = 9
		}, session.RowValid},
		{"every session of theirs was ended", 4096, func(i *session.Identity, _ *error) {
			i.Person.Epoch = 9
		}, session.RowValid},
		{"the session it was read beside is over", 4096, func(i *session.Identity, _ *error) {
			i.Session = session.LineageRow{Found: true, Epoch: 1, Ended: true}
		}, session.RowValid},
		{"they are suspended", 4096, func(i *session.Identity, _ *error) {
			i.Person.Stage = iam.StageSuspended
		}, session.RowEnded},
		{"they are gone", 4096, func(i *session.Identity, _ *error) {
			i.Person = session.PersonRow{}
		}, session.RowGone},
		{"this node has not heard of them yet", 5000, func(i *session.Identity, _ *error) {
			i.Person = session.PersonRow{}
		}, session.RowBehind},
		{"nobody of that name, and no position known", 0, func(i *session.Identity, _ *error) {
			i.Person = session.PersonRow{}
		}, session.RowGone},
		{"the copy is past the stall grace", 4096, func(i *session.Identity, _ *error) {
			i.Lag = 2 * statelog.StallGrace
		}, session.RowStalled},
		{"the copy holds a record about them it cannot read", 4096, func(i *session.Identity, _ *error) {
			i.Deferred = true
		}, session.RowStalled},
		{"the rows could not be read", 4096, func(_ *session.Identity, err *error) {
			*err = errors.New("the estate is not open")
		}, session.RowStalled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			identity, err := session.Identity{Applied: 4096, Generation: 2,
				Person: session.PersonRow{Found: true, Epoch: 3, Stage: iam.StageActive,
					Login: "sarah.chen", Seat: "platform-lead"}}, error(nil)
			tc.world(&identity, &err)
			got := session.StandingOf(person, tc.since, identity, err)
			if got.Row != tc.row {
				t.Fatalf("row %q (%s), want %q", got.Row, got.Detail, tc.row)
			}
			if got.Row == session.RowValid && got.Person.Seat != "platform-lead" {
				t.Errorf("a serving row did not carry the person a principal is composed from: %+v", got)
			}
		})
	}
}
