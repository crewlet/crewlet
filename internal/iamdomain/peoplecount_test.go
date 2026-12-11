package iamdomain_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE PEOPLE COUNT IS EVERY PERSON WHO HAS NOT LEFT: invited, enrolling,
// active and suspended alike, never a retired person or a service account. And
// it is PROVED against the log's end: rows behind it would count too few, so
// they answer the unknown arm rather than a number.
//
// Mutation: count retired persons or every row, and the count moves; drop the
// coverage check and the behind arm answers a count.
func TestThePeopleCountIsEveryPersonWhoHasNotLeft(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	count := func() (int, error) {
		t.Helper()
		end, err := rig.end(t.Context())
		if err != nil {
			t.Fatalf("read the log's end: %v", err)
		}
		return rig.reader(t).PeopleCount(t.Context(), end)
	}

	for _, stage := range []iam.Stage{iam.StageInvited, iam.StageEnrolling, iam.StageActive,
		iam.StageSuspended, iam.StageRetired} {
		person, err := createOn(t, rig, rig.writer, "person-"+string(stage))
		if err != nil {
			t.Fatalf("create a person to be %s: %v", stage, err)
		}
		if stage == iam.StageActive {
			continue
		}
		if err := rig.draining(func() error {
			_, err := rig.writer.SetStage(t.Context(), person, stage, operationKey(), "a stage")
			return err
		}); err != nil {
			t.Fatalf("move a person to %s: %v", stage, err)
		}
	}
	if err := rig.enrol(iamdomain.Creation{
		PersonID: uuid.Must(uuid.NewV7()).String(), Kind: iam.KindMachine,
		Stage: iam.StageActive, Name: "Release pipeline", Login: "ci:release",
		OpID: operationKey(), Reason: "a service account",
	}); err != nil {
		t.Fatalf("enrol the service account: %v", err)
	}
	rig.drain()

	held, err := count()
	if err != nil {
		t.Fatalf("PeopleCount: %v", err)
	}
	if held != 4 {
		t.Errorf("the company counts %d people, want the 4 persons invited, enrolling, active "+
			"and suspended: a retired person has left and a service account is a credential", held)
	}

	behind, err := rig.behind(t.Context())
	if err != nil {
		t.Fatalf("read the log's end: %v", err)
	}
	held, err = rig.reader(t).PeopleCount(t.Context(), behind)
	if !errors.Is(err, iamdomain.ErrNotCurrent) || !errors.Is(err, statelog.ErrUnavailable) || held != 0 {
		t.Errorf("rows behind the log answered (%d, %v), want the unknown arm: their count may "+
			"miss a person the log already holds", held, err)
	}
}
