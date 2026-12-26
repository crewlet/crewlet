package meet_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
)

// TestTheDashboardKnowsEveryMeetCode holds `contract/meet.ts` to the record's
// codes, in the engine's order: a reason, close reason, state or kind of message
// this build writes that the dashboard does not know would reach a reader as a
// bare code instead of a sentence, and one it knows that the engine dropped is
// a sentence for nothing.
func TestTheDashboardKnowsEveryMeetCode(t *testing.T) {
	t.Parallel()
	tree := clientsource.Tree(t)
	keys := func(name string) []string {
		body, err := clientsource.Literal(tree, name)
		if err != nil {
			t.Fatal(err)
		}
		k, err := clientsource.Keys(body)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	list := func(name string) []string {
		body, err := clientsource.Literal(tree, name)
		if err != nil {
			t.Fatal(err)
		}
		return clientsource.Strings(body)
	}
	for _, c := range []struct {
		name           string
		client, engine []string
	}{
		{"MEET_REASONS", keys("MEET_REASONS"), codes(meet.Reasons)},
		{"MEET_CLOSE_REASONS", keys("MEET_CLOSE_REASONS"), codes(meet.CloseReasons)},
		{"MEET_PARTICIPANT_STATES", list("MEET_PARTICIPANT_STATES"), codes(meet.States)},
		{"MEET_MESSAGE_KINDS", keys("MEET_MESSAGE_KINDS"), codes(types.MeetMessageKinds)},
	} {
		if !slices.Equal(c.client, c.engine) {
			t.Errorf("the dashboard's %s is %q and the engine's is %q: change contract/meet.ts",
				c.name, c.client, c.engine)
		}
	}
}

func codes[S ~string](in []S) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = string(s)
	}
	return out
}
