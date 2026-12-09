package screen_test

import (
	"slices"
	"strconv"
	"testing"

	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/clientsource"
)

// THE DASHBOARD KNOWS EVERY OUTCOME A SEAT'S BROWSER IS SHOWN AS, both ways: an
// outcome it does not know is drawn as whatever its last word is, and one it
// names that the engine never decides is a word nothing reaches.
//
// Mutation: drop `box_paused` from contract/browser.ts's
// BROWSER_VIEW_OUTCOMES, and this names it.
func TestTheDashboardKnowsEveryBrowserOutcome(t *testing.T) {
	t.Parallel()
	body, err := clientsource.Literal(clientsource.Tree(t), "BROWSER_VIEW_OUTCOMES")
	if err != nil {
		t.Fatal(err)
	}
	client := clientsource.Strings(body)
	var engine []string
	for _, o := range screen.ViewOutcomes {
		engine = append(engine, string(o))
	}
	slices.Sort(client)
	slices.Sort(engine)
	if !slices.Equal(client, engine) {
		t.Errorf("the dashboard names the outcomes %v and the engine decides %v: change "+
			"contract/browser.ts's BROWSER_VIEW_OUTCOMES to the engine's set", client, engine)
	}
}

// THE DASHBOARD READS A SEAT'S BROWSER STATE AT THE ENGINE'S VERSION: it
// refuses an answer whose `v` is above its copy, so a copy below the engine's
// would turn every answer this build sends into the row's word and a reload,
// and one above would read a newer shape as this one.
//
// Mutation: put 2 in contract/browser.ts's BROWSER_STATUS_VERSION, and this
// names it.
func TestTheDashboardReadsABrowsersStateAtTheEnginesVersion(t *testing.T) {
	t.Parallel()
	raw, err := clientsource.Scalar(clientsource.Tree(t), "BROWSER_STATUS_VERSION")
	if err != nil {
		t.Fatal(err)
	}
	switch client, err := strconv.Atoi(raw); {
	case err != nil:
		t.Errorf("contract/browser.ts's BROWSER_STATUS_VERSION = %q is not a whole number: %v", raw, err)
	case client != screen.StatusVersion:
		t.Errorf("contract/browser.ts's BROWSER_STATUS_VERSION is %d and screen.StatusVersion %d: change "+
			"it to the engine's", client, screen.StatusVersion)
	}
}
