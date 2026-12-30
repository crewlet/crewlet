package iamdomain_test

import (
	"context"
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
)

// errMayNot is a case's judge refusing.
var errMayNot = errors.New("the author may not")

// A JUDGED WRITE IS ASKED AGAIN ON EVERY FRESH SNAPSHOT, of the rows the record is
// decided from: here the first answer admits it, and a record landing before it
// publishes then moves the person, so the write is decided again, on rows that
// say no. Nothing of it lands.
//
// Mutations: ask the judge before the publish and not inside it; hand it the
// node's own reader, and the epoch it reads is the later one from the start.
func TestAJudgedWriteIsAskedAgainOnEveryFreshSnapshot(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolForSessions(t, rig)
	epoch := func(ctx context.Context, rows *iamdomain.Reader) uint64 {
		row, err := rows.Person(ctx, person)
		if err != nil {
			t.Errorf("read the person: %v", err)
		}
		return row.Epoch
	}
	var asked, reached []uint64
	may := func(ctx context.Context, rows *iamdomain.Reader) error {
		if len(asked) == 0 {
			//nolint:contextcheck // The rig applies the log for as long as the test runs, never the judge's ctx.
			if err := rig.draining(func() error {
				_, err := rig.node.Revoke(ctx, person, operationKey(), "signed out meanwhile")
				return err
			}); err != nil {
				t.Errorf("move the person: %v", err)
			}
		}
		asked = append(asked, epoch(ctx, rows))
		reached = append(reached, rows.Through().At.Seq)
		if len(asked) > 1 {
			return errMayNot
		}
		return nil
	}
	if _, err := rig.writer.Judged(rig.reader(t), may).Suspend(t.Context(), person, operationKey(),
		"left the company"); !errors.Is(err, errMayNot) {
		t.Fatalf("the write = %v, want its judge's refusal", err)
	}
	if len(asked) != 2 || asked[0] != 0 || asked[1] == 0 || reached[0] >= reached[1] {
		t.Errorf("the judge read epochs %v on rows through %v, want 0 and then the moved one on later rows", asked, reached)
	}
	rig.drain()
	if row := rig.heldBy(person); row.Stage != iam.StageActive {
		t.Errorf("the person is %q, want nothing of the refused write", row.Stage)
	}
}

// WHAT A SUSPENSION AND AN END OF EVERYBODY MOVED TO comes back with each, which a
// node whose rows won't take the record holds sessions to. Mutation: answer the
// value the decision read, and each is the one before.
func TestTakingAccessAwaySaysWhatItMovedTo(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolForSessions(t, rig)
	var epoch, generation uint64
	for round := range 2 {
		var suspended, everyone iamdomain.Ended
		if err := rig.during(func() (err error) {
			if suspended, err = rig.writer.Suspend(t.Context(), person, operationKey(), "a case"); err != nil {
				return err
			}
			everyone, err = rig.writer.InvalidateAll(t.Context(), operationKey(), "a case")
			return err
		}); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		rig.drain()
		seen, err := rig.reader(t).Resolve(t.Context(), "", person)
		if err != nil {
			t.Fatalf("read the person after round %d: %v", round, err)
		}
		if suspended.Epoch <= epoch || suspended.Epoch != seen.Person.Epoch ||
			everyone.Generation <= generation || everyone.Generation != seen.Generation {
			t.Errorf("round %d says %d and %d after %d and %d, want the later ones these rows hold, %d and %d",
				round, suspended.Epoch, everyone.Generation, epoch, generation, seen.Person.Epoch, seen.Generation)
		}
		epoch, generation = suspended.Epoch, everyone.Generation
	}
}
