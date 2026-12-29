package assistant

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/wire"
)

// THE MODEL IS TOLD WHERE A DOWNLOADED FILE IS, in the step's own words and
// never by the file's name: held by the app for the step until a time, with
// the copy the app saved in Downloads as it arrived, or in Downloads alone.
// No button copies it: the app does. A file of another plan or step is not
// said. Mutation: say a file of another plan, or name a copy button, and this
// fails.
func TestTheModelIsToldWhereAStepsDownloadedFileIs(t *testing.T) {
	t.Parallel()
	plan := uuid.New()
	card := wire.PlanCard{PlanID: plan, Steps: []wire.PlanStep{
		{ID: "make-key", Title: "Make a new key at Google Cloud"},
		{ID: "hand-in", Title: "Hand the key to Crewlet"},
	}}
	until := time.Date(2026, 12, 1, 21, 32, 0, 0, time.UTC)
	said := heldSaid(card, []wire.HeldFile{
		{PlanID: plan, Step: "hand-in", Where: wire.HeldInApp, Until: &until},
		{PlanID: uuid.New(), Step: "hand-in", Where: wire.HeldInDownloads},
		{PlanID: plan, Step: "elsewhere", Where: wire.HeldInDownloads},
	})
	for _, want := range []string{"“Hand the key to Crewlet”", "held by the Crewlet app for " +
		"that step until 2026-12-01T21:32:00Z", "saved a copy in their Downloads folder as it arrived"} {
		if !strings.Contains(said, want) {
			t.Errorf("the model was told %q, want %q in it", said, want)
		}
	}
	if strings.Contains(said, "button") {
		t.Errorf("the model was told %q: no button copies the file, the app does", said)
	}
	if strings.Count(said, "\n") != 1 {
		t.Errorf("the model was told %q, want one line: a file of another plan or step is not said", said)
	}
	gone := heldSaid(card, []wire.HeldFile{{PlanID: plan, Step: "hand-in", Where: wire.HeldInDownloads}})
	if !strings.Contains(gone, "is in the person's Downloads folder") {
		t.Errorf("a file in Downloads is told %q", gone)
	}
}
