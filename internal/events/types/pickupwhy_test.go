package types_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
)

// THE BRIEF SAYS WHERE AN ITEM SITS AS THE ORDER PUTS IT (ADR-0159). An urgent
// item the seat has not started comes before started work, and its brief says
// so; started work and a review come before unstarted work only where that
// work is not urgent, and their briefs say that too.
//
// Mutation: say the old in-progress sentence, and the brief claims started
// work comes before an urgent item the pickup hands over first.
func TestAPickupsBriefSaysWhereUrgentWorkSits(t *testing.T) {
	t.Parallel()
	brief := func(why types.PickupWhy) string {
		return types.WorkPickup{Key: "ENG-1", Status: "todo", Why: why}.Brief()
	}
	if !types.PickupUrgent.Valid() {
		t.Fatal("the urgent reason is not one this build knows")
	}
	if got := brief(types.PickupUrgent); !strings.Contains(got,
		"It is urgent, so it comes before every item that is not, work you already started included.") {
		t.Errorf("urgent brief = %q, want it to say it comes before started work", got)
	}
	for _, why := range []types.PickupWhy{types.PickupInProgress, types.PickupReview} {
		if got := brief(why); !strings.Contains(got, "unless that work is urgent") {
			t.Errorf("%s brief = %q, want it to say urgent work comes first", why, got)
		}
	}
}

// A DUE ITEM A PERSON PUT OFF ASKS FOR THE QUESTION AGAIN (ADR-0122). Its brief
// names who asked to be checked back with and says to re-check what the
// question rested on; a due item set aside by its seat says nothing of it.
//
// Mutation: drop the CheckBack branch, and the seat reads a plain due item and
// carries on as if its question had been answered.
func TestAPutOffQuestionComesBackAsAskAgain(t *testing.T) {
	t.Parallel()
	ana := provenance.Author{Kind: iam.ActorHuman, Seat: "ana"}
	back := types.WorkPickup{Key: "ENG-1", Status: "in_progress", Why: types.PickupDue,
		WaitReason: "ana asked to check back: Not ready yet", WaitBy: &ana, CheckBack: true}.Brief()
	if !strings.Contains(back, "ana asked you to check back now. Re-check what your question "+
		"rested on, then ask again with up-to-date steps, or carry on if it is resolved.") {
		t.Errorf("a put-off question's brief = %q, want it to ask again", back)
	}
	plain := types.WorkPickup{Key: "ENG-1", Status: "in_progress", Why: types.PickupDue}.Brief()
	if strings.Contains(plain, "check back") {
		t.Errorf("a seat's own wait's brief = %q, want no check back", plain)
	}
}
