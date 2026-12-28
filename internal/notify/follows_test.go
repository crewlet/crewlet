package notify_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/notify"
)

// THE STRONGER REASON STAYS. It decides whether a later message obliges an
// answer, so one shouted at after it was named is still in the conversation
// because it was named, and one named after a shout is from there on.
//
// A REASON THIS BUILD DOES NOT KNOW IS KEPT: a newer build wrote it, and nothing
// here can say whether a mention outranks it. Mutation: answer the asserted
// reason always, or rank an unknown one last, and a case is red.
func TestAFollowKeepsTheStrongerReason(t *testing.T) {
	t.Parallel()
	const mention, collective, spoke = notify.FollowMention, notify.FollowCollective, notify.FollowParticipated
	for name, c := range map[string]struct {
		held      notify.FollowReason
		following bool
		asserted  notify.FollowReason
		want      notify.FollowReason
	}{
		"nobody was in it":                 {"", false, collective, collective},
		"a follow with no reason":          {"", true, spoke, spoke},
		"named, then shouted at":           {mention, true, collective, mention},
		"named, then spoke":                {mention, true, spoke, mention},
		"shouted at, then named":           {collective, true, mention, mention},
		"spoke, then shouted at":           {spoke, true, collective, collective},
		"shouted at, then spoke":           {collective, true, spoke, collective},
		"named twice":                      {mention, true, mention, mention},
		"a reason from a newer build":      {"authored", true, mention, "authored"},
		"what an ended follow held is not": {mention, false, spoke, spoke},
	} {
		if got := notify.Keep(c.held, c.following, c.asserted); got != c.want {
			t.Errorf("%s: holding %q (%v), asserted for %q, it keeps %q, want %q",
				name, c.held, c.following, c.asserted, got, c.want)
		}
	}
}

// EVERY WORD A FOLLOW IS HELD FOR FITS ITS RECORD: the store refuses a
// reason past coord.MaxFollowReasonBytes, so a word of the vocabulary past it
// would fail every follow asserted for it.
//
// Mutation: lower coord.MaxFollowReasonBytes to 8, and the collective reason
// is red.
func TestEveryFollowReasonFitsWhatAFollowHolds(t *testing.T) {
	t.Parallel()
	for _, reason := range notify.FollowReasons {
		if err := coord.CheckFollowReason(string(reason)); err != nil {
			t.Errorf("the follow reason %q: %v", reason, err)
		}
	}
	if len(notify.FollowReasons) < 3 {
		t.Fatalf("premise: %d follow reasons, want the vocabulary's three", len(notify.FollowReasons))
	}
}
