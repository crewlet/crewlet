package assistant_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/iam"
)

// missWords is the engine's sentence a missed answer is handed back with.
const missWords = "Your answer sends the person to Google Cloud console without a link"

// missRig runs one turn of rounds and answers what each harness run read, and
// the turn's audit record and stream, as JSON.
func missRig(t *testing.T, rounds ...evals.Round) (requests []string, audit, stream string) {
	t.Helper()
	person := evals.Person("grace", "grace", iam.GrantWorklet)
	f := assistanttest.NewRig(t, evals.RigOptions{
		Tools:  []catalog.Tool{assistanttest.Tool(t, catalog.OpenOutsideTool)},
		Person: &person, Rounds: rounds})
	accepted, err := f.Ask("miss", "How do I add a variable to our service?", nil)
	if err != nil {
		t.Fatal(err)
	}
	frames, _ := json.Marshal(f.Follow(accepted.TurnID, 0))
	for _, r := range f.Model.Requests() {
		if r.Tools == nil {
			continue // the conversation's title, not the turn
		}
		var said []string
		for _, m := range r.Messages {
			said = append(said, m.Content)
		}
		requests = append(requests, strings.Join(said, "\n"))
	}
	published, ok := f.Audit.Await(1, auditWait)
	if !ok {
		t.Fatal("the turn published no audit record")
	}
	raw, _ := json.Marshal(published)
	return requests, string(raw), string(frames)
}

// AN ANSWER THAT SENDS THE PERSON TO A VENDOR IN WORDS IS HANDED BACK ONCE, and
// the link it then adds clears the miss. Mutation: skip the review, and the
// model is never asked again.
func TestAnAnswerWithARouteInWordsGetsOneCorrectionRound(t *testing.T) {
	t.Parallel()
	requests, audit, stream := missRig(t,
		evals.Say("In Google Cloud open acme-prod, then Cloud Run, Variables and secrets."),
		evals.Call("c1", catalog.OpenOutsideTool, map[string]any{"integration": "google_cloud", "root": "home"}),
		evals.Say("The card opens Google Cloud."))
	if len(requests) != 2 || strings.Contains(requests[0], missWords) || !strings.Contains(requests[1], missWords) {
		t.Fatalf("%d runs, want two with the second the first to read the correction", len(requests))
	}
	if strings.Contains(stream, missWords) {
		t.Error("the person was shown the engine's correction")
	}
	if strings.Contains(audit, "outside_unlinked") {
		t.Errorf("a corrected answer recorded a miss: %s", audit)
	}
}

// A LINKED ANSWER IS NEVER HANDED BACK. Mutation: review without the cards.
func TestALinkedAnswerGetsNoCorrectionRound(t *testing.T) {
	t.Parallel()
	requests, audit, _ := missRig(t,
		evals.Call("c1", catalog.OpenOutsideTool, map[string]any{"integration": "google_cloud", "root": "home"}),
		evals.Say("Open Google Cloud, then click Variables on the card's page."))
	if len(requests) != 1 {
		t.Fatalf("%d runs, want one and no correction", len(requests))
	}
	if strings.Contains(audit, "outside_unlinked") {
		t.Errorf("a linked answer recorded a miss: %s", audit)
	}
}

// A MISS THAT STAYS IS RECORDED on the segment's audit record, once corrected
// at most once. Mutation: drop the record, or correct twice.
func TestAMissThatStaysIsRecorded(t *testing.T) {
	t.Parallel()
	requests, audit, _ := missRig(t,
		evals.Say("In Google Cloud open acme-prod, then Cloud Run, Variables and secrets."),
		evals.Say("No link reaches it: in Google Cloud open the service, then click Variables."))
	if len(requests) != 2 {
		t.Fatalf("%d runs, want the answer and one correction", len(requests))
	}
	if !strings.Contains(audit, `"outside_unlinked":["google_cloud"]`) {
		t.Errorf("audit = %s, want google_cloud recorded as unlinked", audit)
	}
}
