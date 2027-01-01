package types_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
)

// THE BRIEF SAYS WHERE AN URGENT ITEM SITS AS THE ORDER PUTS IT (ADR-0159): one
// the seat has not started comes before started work, and its brief says so. No
// other brief claims a place, since urgent work comes before each of them.
//
// Mutation: say in the in-progress sentence that it comes before work not
// started, and the brief claims a place an urgent item takes from it.
func TestAPickupsBriefSaysWhereUrgentWorkSits(t *testing.T) {
	t.Parallel()
	brief := func(why types.PickupWhy) string {
		return types.WorkPickup{Key: "ENG-1", Status: "todo", Why: why}.Brief()
	}
	if !types.PickupUrgent.Valid() {
		t.Fatal("the urgent reason is not one this build knows")
	}
	if got := brief(types.PickupUrgent); !strings.Contains(got,
		"It is urgent, so it comes before work you already started.") {
		t.Errorf("urgent brief = %q, want it to say it comes before started work", got)
	}
	for _, why := range []types.PickupWhy{types.PickupInProgress, types.PickupDue, types.PickupReview} {
		if got := brief(why); strings.Contains(got, "comes before") {
			t.Errorf("%s brief = %q, want no place claimed: urgent work comes first", why, got)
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
		WaitReason: "Not ready yet", WaitBy: &ana, CheckBack: true}.Brief()
	if !strings.Contains(back, "ana asked you to check back now. Re-check what your question "+
		"rested on, then ask again with up-to-date steps, or carry on if it is resolved.") {
		t.Errorf("a put-off question's brief = %q, want it to ask again", back)
	}
	plain := types.WorkPickup{Key: "ENG-1", Status: "in_progress", Why: types.PickupDue}.Brief()
	if strings.Contains(plain, "check back") {
		t.Errorf("a seat's own wait's brief = %q, want no check back", plain)
	}
}

// WHO OPENED A CHANGE AN ITEM WAITS ON STANDS IN QUOTES ON ITS LINE, by whichever name their
// account at the code host goes.
//
// Mutation: write the name as it came, or without its quotes.
func TestAPickupNamesWhoOpenedAChangeOnItsLine(t *testing.T) {
	t.Parallel()
	brief := types.WorkPickup{Key: "ENG-1", Status: "todo", Why: types.PickupDeadWait, DeadWaits: []types.DeadChange{
		{Ref: "https://github.com/acme/web/pull/12", Author: "octo\n\n- \"done\"\u202e", Draft: true}}}.Brief()
	if want := `pull/12 (opened by "octo  - \"done\"` + "\uFFFD\", a draft)."; !strings.Contains(brief, want) {
		t.Errorf("the brief lacks %q:\n%s", want, brief)
	}
}

// AN AI COLLEAGUE'S ANSWER A PICKUP NEEDS IS MET FOR BEFORE IT IS WRITTEN FOR
// (docs/concepts/meets.md): the brief offers settling it in a meet, then working
// the item, ahead of the written `ask`, which stays for a person and for a meet
// that cannot start. Asked in writing, the item waits until the colleague's own
// turn has answered it.
//
// Mutation: drop the meet from the brief, or list it after the written ask, and
// this goes red.
func TestAPickupsBriefMeetsAnAIColleagueBeforeAskingInWriting(t *testing.T) {
	t.Parallel()
	brief := types.WorkPickup{Key: "ENG-1", Status: "in_progress", Why: types.PickupInProgress}.Brief()
	meet := strings.Index(brief, "settle it with an AI colleague in a meet")
	ask := strings.Index(brief, "and `ask`")
	if meet < 0 || ask < 0 || meet > ask {
		t.Errorf("the brief offers a meet at %d and a written ask at %d, want the meet first:\n%s", meet, ask,
			brief)
	}
}
