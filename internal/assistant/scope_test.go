package assistant_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
)

// whoseWork is the question the system prompt puts before any request.
const whoseWork = "who knows enough to do it well"

// EVERY REQUEST IS ASKED WHOSE WORK IT IS, AND WHAT IS NOT ASK CREWLET'S GOES
// OUT BY THE DOOR THE TURN HOLDS: the chat itself where the person may write to
// the colleague, a task that is theirs to answer where they may only file one,
// and the person's own word to them where neither is offered. No tool hands work
// to a run of Ask Crewlet's own. Mutation: name one door whatever the turn is
// offered.
func TestWorkThatIsNotAskCrewletsIsHandedOver(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		tools []string
		door  string
	}{
		"may write to a colleague": {[]string{catalog.CreateTaskTool, catalog.HandOverTool},
			"propose hand_over_chat:"},
		"may only file a task": {[]string{catalog.CreateTaskTool},
			"propose create_task with them as assignee and ask:"},
		"may do neither": {nil, "tell the person to take it to them, and what to say:"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tools := []catalog.Tool{getTask(t)}
			for _, tool := range c.tools {
				tools = append(tools, assistanttest.Tool(t, tool))
			}
			f := assistanttest.NewRig(t, evals.RigOptions{Tools: tools,
				Rounds: []evals.Round{evals.Say("Done.")}})
			accepted, err := f.Ask("big", "Redesign the brand assets from last month's work", nil)
			if err != nil {
				t.Fatal(err)
			}
			f.Follow(accepted.TurnID, 0)
			system := f.Model.Requests()[0].Messages[0].Content
			if !strings.Contains(system, whoseWork) || !strings.Contains(system, c.door) {
				t.Errorf("the prompt does not hand work over by %q:\n%s", c.door, system)
			}
			for _, tool := range offered(t, f) {
				if strings.Contains(tool, "deep") {
					t.Errorf("the model was offered %s", tool)
				}
			}
		})
	}
}

// A PLAN STEP'S RUN IN THE BROWSER IS THAT STEP'S WORK: it is not asked whose
// work it is, so a step the person started is never handed to somebody else.
// Mutation: write the question into every prompt.
func TestAPlanStepsRunIsNobodyElsesWork(t *testing.T) {
	t.Parallel()
	f, _, card := browserRig(t, evals.Say("Reading the page."))
	bound, err := inBrowser(f, "bound", card, "guide-generate-a-team-api-key")
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(bound.TurnID, 0)
	requests := f.Model.Requests()
	if asked := requests[0].Messages[0].Content; !strings.Contains(asked, whoseWork) {
		t.Fatal("the question that drew the plan was not asked whose work it is")
	}
	if ran := requests[len(requests)-1].Messages[0].Content; strings.Contains(ran, whoseWork) {
		t.Errorf("a step's run was asked whose work it is:\n%s", ran)
	}
}
