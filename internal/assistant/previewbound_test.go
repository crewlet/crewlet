package assistant_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/wire"
)

// busyAgent is GET /agents/pm for a seat that has worked a while: its live
// overlay and the fifty finished phases the route answers, each with the
// detail a phase carries, which together run past what one step reads.
func busyAgent() exec.Response {
	history := make([]any, 0, 50)
	for i := range 50 {
		history = append(history, map[string]any{"phase": "execute", "model": "claude-sonnet-5",
			"turn_id": fmt.Sprintf("turn-%02d", i), "summary": strings.Repeat("Reviewed the "+
				"settle-up tests and commented on the work item. ", 30)})
	}
	return evals.JSON(map[string]any{"handle": "pm", "role": "Product manager",
		"live": map[string]any{"activity": "working"}, "llm_history": history})
}

// A WRITE'S PREVIEW READS THE RECORD IT DIFFS WHOLE, HOWEVER LONG.
//
// The QA run (X1): every attempt to pause the QA Engineer was refused "the
// answer is larger than one step reads", because the pause's preview read the
// agent through a step's bound, and an agent with fifty phases of history is
// past it. A preview decodes what it reads and draws the fields that move,
// never handing the answer to the model, so its read takes the preview's own
// bound (exec.PreviewMaxResponseBytes), and the pause is a card. Mutation:
// drop the bound from the surface's preview read and the pause is refused
// before any card.
func TestAPreviewReadsALongRecordWhole(t *testing.T) {
	t.Parallel()
	agent := busyAgent()
	if len(agent.Body) <= exec.MaxResponseBytes {
		t.Fatalf("the agent is %d bytes, not past a step's %d", len(agent.Body),
			exec.MaxResponseBytes)
	}
	for _, tool := range []string{"pause_agent", "resume_agent"} {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()
			f := assistanttest.NewRig(t, evals.RigOptions{
				Tools: []catalog.Tool{assistanttest.Tool(t, tool)},
				Handler: func(r exec.Request) exec.Response {
					if r.Path == "/agents/pm" {
						return agent
					}
					return assistanttest.Answer(assistanttest.World(), r)
				},
				Rounds: []evals.Round{
					evals.Call("c1", tool, assistanttest.ProposalArgs[tool]),
					evals.Say("Done.")}})
			accepted, err := f.Ask("page", "Pause the product manager", nil)
			if err != nil {
				t.Fatal(err)
			}
			frames := f.Follow(accepted.TurnID, 0)
			if proposals := f.Store.Proposals(); len(proposals) != 1 {
				res, _ := f.Model.Answer("c1")
				t.Fatalf("recorded %d proposals; the call was answered %q", len(proposals),
					res.Output)
			}
			if card := evals.Last(frames, wire.EventCard); card == nil ||
				card.Card.Card.Type != wire.CardProposal {
				t.Errorf("no proposal card was drawn: %+v", card)
			}
		})
	}
}

// A NAME RESOLVES IN A COMPANY OF ANY SIZE: the chart a name is read against is
// decoded and never handed on, so it too is read past what one step reads, and
// a task for "QA Engineer" is a task for `qa` however many seats stand beside
// it. A chart cut short is one nobody can read a name in, and the name would be
// sent as the model wrote it.
//
// Mutation: drop the bound from the resolver's read, and the task names a seat
// that is not there.
func TestANameResolvesInACompanyPastWhatAStepReads(t *testing.T) {
	t.Parallel()
	seats := []any{map[string]any{"handle": "qa", "name": "QA Engineer", "kind": "agent"}}
	for i := range 400 {
		seats = append(seats, map[string]any{"handle": fmt.Sprintf("engineer-%d", i),
			"name": fmt.Sprintf("Engineer %d", i), "kind": "agent",
			"goal": strings.Repeat("Settling up takes seconds. ", 8)})
	}
	chart := evals.JSON(map[string]any{"timezone": "UTC", "roles": seats})
	if len(chart.Body) <= exec.MaxResponseBytes {
		t.Fatalf("the chart is %d bytes, not past a step's %d", len(chart.Body), exec.MaxResponseBytes)
	}
	f := assistanttest.NewRig(t, evals.RigOptions{
		Tools: []catalog.Tool{assistanttest.Tool(t, catalog.CreateTaskTool)},
		Handler: func(r exec.Request) exec.Response {
			if r.Path == "/org" {
				return chart
			}
			return assistanttest.Answer(assistanttest.World(), r)
		},
		Rounds: []evals.Round{
			evals.Call("c1", catalog.CreateTaskTool,
				map[string]any{"title": "Test the release", "assignee": "QA Engineer"}),
			evals.Say("Done.")}})
	accepted, err := f.Ask("page", "Ask QA to test the release", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	proposed := f.Store.Proposals()
	if len(proposed) != 1 || !strings.Contains(string(proposed[0].Body), `"assignee":"qa"`) {
		res, _ := f.Model.Answer("c1")
		t.Fatalf("the task proposed is %+v, and the call was answered %q", proposed, res.Output)
	}
}
