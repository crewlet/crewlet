package builtin_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A SEAT CAN FIND AN ITEM BY WHAT ITS DESCRIPTION SAYS, which the board's
// `text` (a substring of key or title) cannot reach.
func TestASeatCanSearchWorkItemsByWhatTheySay(t *testing.T) {
	t.Parallel()
	trk := newFakeTracker()
	trk.ranked = []worklet.Ranked{
		{ID: "i1", Key: "ENG-7", Title: "Flaky checkout", Snippet: "…no backoff…"},
	}
	reg := workRegistry(t, builtin.WorkDeps{Reader: trk, Writer: trk.as, Search: trk})

	got := callWork(t, reg, builtin.SearchWorkItemsTool, map[string]any{
		"text": "retry backoff on the payment client",
	})
	if got.Failed {
		t.Fatalf("the search failed: %s", got.Output)
	}
	if len(trk.searched) != 1 || trk.searched[0] != "retry backoff on the payment client" {
		t.Fatalf("the tool searched for %v", trk.searched)
	}
	if !strings.Contains(got.Output, "ENG-7") {
		t.Errorf("the answer is %q and does not name the item's KEY — which "+
			"is what a caller pastes into every other verb here", got.Output)
	}
}

// A BUILDING INDEX IS NOT AN EMPTY ANSWER: a model acts on "there is nothing"
// by filing a duplicate, so a node that has not caught up says so.
func TestASearchOnABuildingIndexSaysSoRatherThanAnsweringEmpty(t *testing.T) {
	t.Parallel()
	trk := newFakeTracker()
	trk.searchErr = worklet.ErrIndexBuilding
	reg := workRegistry(t, builtin.WorkDeps{Reader: trk, Writer: trk.as, Search: trk})

	got := callWork(t, reg, builtin.SearchWorkItemsTool, map[string]any{"text": "anything"})
	if !got.Failed {
		t.Fatalf("a building index answered %q as though it were a result",
			got.Output)
	}
	// The tool's own sentence, saying the answer says NOTHING about whether
	// the work exists, not the sentinel wrapped in a generic read failure.
	if !strings.Contains(got.Output, "says nothing about whether the work exists") {
		t.Errorf("the refusal is %q — a model reading a generic read failure "+
			"here retries the call, where what it needs to know is that the "+
			"silence is about the index rather than about the company",
			got.Output)
	}
}

// A BUILD WITH NO INDEX DOES NOT ADVERTISE THE VERB, on [Register]'s rule: a
// tool that always fails teaches a model to distrust the catalogue.
func TestNoIndexMeansNoSearchTool(t *testing.T) {
	t.Parallel()
	trk := newFakeTracker()
	reg := workRegistry(t, builtin.WorkDeps{Reader: trk, Writer: trk.as})
	if _, held := reg.Lookup(builtin.SearchWorkItemsTool); held {
		t.Error("search_work_items was registered with no index behind it")
	}
}

// A RANKED ANSWER SAYS WHAT THE RANKING IS: a place, since the fan-out answers
// keys best first and a score means nothing outside its own search.
func TestARankedAnswerNumbersItsPlaces(t *testing.T) {
	t.Parallel()
	trk := newFakeTracker()
	trk.ranked = []worklet.Ranked{
		{ID: "i1", Key: "ENG-7", Title: "first", Rank: 1},
		{ID: "i2", Key: "ENG-9", Title: "second", Rank: 2},
	}
	reg := workRegistry(t, builtin.WorkDeps{Reader: trk, Writer: trk.as, Search: trk})

	got := callWork(t, reg, builtin.SearchWorkItemsTool, map[string]any{"text": "anything"})
	if got.Failed {
		t.Fatalf("the search failed: %s", got.Output)
	}
	if strings.Contains(got.Output, `"score"`) {
		t.Errorf("the answer still carries a score nothing can set: %s", got.Output)
	}
	if !strings.Contains(got.Output, `"rank": 1`) || !strings.Contains(got.Output, `"rank": 2`) {
		t.Errorf("the answer is %q and does not number its places", got.Output)
	}
}

// A SEAT'S SEARCH SAYS WHEN IT COVERED PART OF THE CORPUS, OR NONE OF IT, or a
// model concludes the items it was not shown do not exist and files them again.
func TestAWorkSearchSaysWhenItCoveredPartOrNothing(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		covered *knowledge.Coverage
		says    string
	}{
		"part of it": {&knowledge.Coverage{BucketsMissing: 21,
			Nodes: []knowledge.NodeCoverage{{ID: "node-1", Answered: true}, {ID: "node-2"}}},
			"only part of the company's work"},
		"none of it": {&knowledge.Coverage{BucketsMissing: 64,
			Nodes: []knowledge.NodeCoverage{{ID: "node-1"}}},
			"none of the company's work could be searched"},
		"all of it": {nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			trk := newFakeTracker()
			trk.ranked = []worklet.Ranked{{ID: "i1", Key: "ENG-7", Title: "Flaky checkout"}}
			trk.searchCovered = c.covered
			reg := workRegistry(t, builtin.WorkDeps{Reader: trk, Writer: trk.as, Search: trk})
			got := callWork(t, reg, builtin.SearchWorkItemsTool, map[string]any{"text": "checkout"})
			if got.Failed {
				t.Fatalf("the search failed: %s", got.Output)
			}
			if said := strings.Contains(got.Output, `"partial"`); said != (c.says != "") ||
				!strings.Contains(got.Output, c.says) {
				t.Errorf("a search that covered %s reached the seat as %q", name, got.Output)
			}
		})
	}
}

// A TEXT PAST THE SEARCH'S BOUND IS REFUSED NAMING IT, and never reaches the
// search, whose error reads as the tracker failing. At the bound it is a search.
func TestALongWorkSearchIsRefusedNotCut(t *testing.T) {
	t.Parallel()
	trk := newFakeTracker()
	reg := workRegistry(t, builtin.WorkDeps{Reader: trk, Writer: trk.as, Search: trk})

	got := callWork(t, reg, builtin.SearchWorkItemsTool, map[string]any{
		"text": strings.Repeat("w", knowledge.MaxQueryBytes+1),
	})
	if !got.Failed || !strings.Contains(got.Output, "takes at most 400") {
		t.Fatalf("a long text was not refused naming the limit: %q", got.Output)
	}
	if len(trk.searched) != 0 {
		t.Fatal("a refused text still reached the search")
	}
	if got := callWork(t, reg, builtin.SearchWorkItemsTool, map[string]any{
		"text": strings.Repeat("w", knowledge.MaxQueryBytes),
	}); got.Failed {
		t.Fatalf("a text at the bound was refused: %q", got.Output)
	}
}
