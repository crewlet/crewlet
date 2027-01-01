package unseen

import (
	"testing"

	"github.com/crewlet/crewlet/internal/clientsource"
)

// WHAT THE ENGINE REFUSES IN A COMMAND HAS ITS CODE WHERE A PERSON READS ONE, so the dashboard knows the same
// blanks: one that it lacks would be drawn there as a space.
//
// Mutation: take a blank off either list.
func TestTheDashboardKnowsEveryOtherBlank(t *testing.T) {
	t.Parallel()
	got, err := clientsource.Scalar(clientsource.Tree(t), "OTHER_BLANKS")
	if err != nil {
		t.Fatal(err)
	}
	if got != otherBlanks {
		t.Errorf("the dashboard has %+q for the blanks that are signs (contract/unseen.ts), want %+q", got, otherBlanks)
	}
}
