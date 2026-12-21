package sandbox_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// A RUN IS IN AT MOST MaxRunMeets MEETS, each once: a join it is in already
// changes nothing, one past the bound is refused with the list as it was, and
// a leave frees its place.
//
// Mutation: drop the bound, and the ninth join lands; drop the duplicate
// check, and a meet is listed twice.
func TestARunIsInAtMostItsBoundOfMeetsEachOnce(t *testing.T) {
	t.Parallel()
	var run sandbox.PendingRun
	ids := make([]uuid.UUID, sandbox.MaxRunMeets+1)
	for i := range ids {
		ids[i] = uuid.New()
	}
	for _, id := range ids[:sandbox.MaxRunMeets] {
		if changed, err := run.JoinMeet(id); err != nil || !changed {
			t.Fatalf("JoinMeet = %v, %v; want it joined", changed, err)
		}
	}
	if changed, err := run.JoinMeet(ids[0]); err != nil || changed {
		t.Errorf("joining a meet it is in = %v, %v; want no change", changed, err)
	}
	before := slices.Clone(run.Meets)
	if _, err := run.JoinMeet(ids[sandbox.MaxRunMeets]); !errors.Is(err, sandbox.ErrRunMeetsFull) ||
		!slices.Equal(run.Meets, before) {
		t.Errorf("a join past the bound = %v with %d meets, want ErrRunMeetsFull and the list unchanged",
			err, len(run.Meets))
	}
	if !run.LeaveMeet(ids[3]) || run.LeaveMeet(ids[3]) || slices.Contains(run.Meets, ids[3]) {
		t.Error("a leave did not free the meet's place once and only once")
	}
	if changed, err := run.JoinMeet(ids[sandbox.MaxRunMeets]); err != nil || !changed {
		t.Errorf("a join after a leave = %v, %v; want it joined", changed, err)
	}
	for _, id := range slices.Clone(run.Meets) {
		run.LeaveMeet(id)
	}
	if run.Meets != nil {
		t.Errorf("a run in no meet lists %v, want none, so the key is left off the row", run.Meets)
	}
}
