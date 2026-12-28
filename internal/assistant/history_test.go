package assistant_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/providers/llm"
)

// runsConclusion is an earlier run's closing words: a conclusion drawn from a
// page, which no later turn may be handed back as a summary's fact.
const runsConclusion = "The old key shows revoked, so a new key would be revoked too."

// seedRun records a finished run of step of plan in the rig's conversation,
// as a plan step's run in the person's browser records itself: the engine's
// question and the run's closing words.
func seedRun(t *testing.T, f *assistanttest.Rig, name string, plan uuid.UUID, step, said string) uuid.UUID {
	t.Helper()
	ctx := t.Context()
	turn := evals.ID("run/" + name)
	w := assistant.Write{Owner: f.Person.ID, By: iam.ActorFor(f.Person), Key: "seed-" + name}
	if _, err := f.Store.OpenTurn(ctx, w, assistantdomain.NewTurn{Conversation: f.Conversation,
		Turn: turn, Browser: &wire.TurnBrowser{PlanID: plan, Step: step}}); err != nil {
		t.Fatal(err)
	}
	for i, m := range []assistantdomain.NewMessage{
		{Role: wire.RoleUser, Text: "Do the plan step “" + step + "” in my browser."},
		{Role: wire.RoleAssistant, Text: said},
	} {
		m.ID = assistantdomain.MessageID(turn, i+1)
		if err := f.Store.RecordMessage(ctx, w, turn, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Store.CloseTurn(ctx, w, turn, assistantdomain.TurnEnd{State: wire.TurnCompleted}); err != nil {
		t.Fatal(err)
	}
	return turn
}

// messages are n seeded messages named prefix and their place.
func messages(prefix string, n int) []string {
	out := make([]string, 0, n)
	for i := range n {
		out = append(out, fmt.Sprintf("%s %d.", prefix, i))
	}
	return out
}

// summaryCall is the request the summary call was handed, the rig's only
// request offered no tool; false for none.
func summaryCall(f *assistanttest.Rig) (string, bool) {
	for _, r := range f.Model.Requests() {
		if r.Tools != nil || len(r.Messages) < 2 || r.Messages[0].Role != llm.RoleSystem ||
			!strings.HasPrefix(r.Messages[0].Content, "Summarize this earlier part") {
			continue
		}
		return r.Messages[1].Content, true
	}
	return "", false
}

// A SUMMARY NEVER CARRIES A RUN'S CONCLUSION (ADR-0186). A plan step's run
// in the browser ended on a conclusion it drew from a page; twenty of the
// person's and Ask Crewlet's messages later its words have left the history
// window. The summary folds in the earlier messages and never the run's: a
// later turn, a retry of that step among them, is never handed what the run
// concluded as a summary's fact. Mutation: summarize the run's messages with
// the rest, and this fails.
func TestASummaryNeverCarriesARunsConclusion(t *testing.T) {
	t.Parallel()
	f := assistanttest.NewRig(t, evals.RigOptions{Rounds: []evals.Round{
		evals.Say("Answer."), evals.Say("They chose a Worker route.")}})
	f.Store.Seed(f.Person.ID, f.Conversation, "Keys")
	f.Store.SeedHistory(f.Person.ID, f.Conversation, nil, messages("before the run", 10)...)
	seedRun(t, f, "revoke", uuid.New(), "revoke-old", runsConclusion)
	f.Store.SeedHistory(f.Person.ID, f.Conversation, nil, messages("after the run", 10)...)

	summarized := make(chan struct{})
	f.Store.OnSummary(func() { close(summarized) })
	accepted, err := f.Ask("k", "And now?", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	select {
	case <-summarized:
	case <-t.Context().Done():
		t.Fatal("no summary was recorded")
	}
	input, ok := summaryCall(f)
	if !ok {
		t.Fatal("no summary call was made")
	}
	if !strings.Contains(input, "before the run 0.") {
		t.Errorf("the summary did not fold in the earliest messages:\n%s", input)
	}
	for _, gone := range []string{runsConclusion, "in my browser"} {
		if strings.Contains(input, gone) {
			t.Errorf("the summary call was handed the run's words %q:\n%s", gone, input)
		}
	}
}

// promptOf is a request's messages as one text.
func promptOf(r llm.Request) string {
	var b strings.Builder
	for _, m := range r.Messages {
		b.WriteString(m.Content + "\n")
	}
	return b.String()
}

// A PLAN STEP'S RUNS LEAVE THE PERSON'S EXCHANGES IN THE WINDOW. Four of a
// plan's browser runs came between the person's first exchange and their
// later ones: the window still holds all ten of the person's and Ask
// Crewlet's messages, and the newest runs' messages ride along up to their
// own bound, the oldest run's left out. Mutation: count a run's messages
// against the window, or let every run's ride along, and this fails.
func TestAPlanStepsRunsLeaveThePersonsExchangesInTheWindow(t *testing.T) {
	t.Parallel()
	f := assistanttest.NewRig(t, evals.RigOptions{Rounds: []evals.Round{evals.Say("Answer.")}})
	f.Store.Seed(f.Person.ID, f.Conversation, "Keys")
	f.Store.SeedHistory(f.Person.ID, f.Conversation, nil, messages("first exchange", 2)...)
	plan := uuid.New()
	for i := range 4 {
		seedRun(t, f, fmt.Sprint("run-", i), plan, fmt.Sprint("step-", i), fmt.Sprintf("run %d said.", i))
	}
	f.Store.SeedHistory(f.Person.ID, f.Conversation, nil, messages("later", 8)...)
	accepted, err := f.Ask("k", "What next?", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	prompt := promptOf(f.Model.Requests()[0])
	for _, want := range []string{"first exchange 0.", "first exchange 1.", "later 7.", "run 1 said.",
		"run 3 said."} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the window does not carry %q:\n%s", want, prompt)
		}
	}
	for _, gone := range []string{"are not shown", "run 0 said."} {
		if strings.Contains(prompt, gone) {
			t.Errorf("the window carries %q:\n%s", gone, prompt)
		}
	}
}

// A RETRY READS THE LEDGER, NEVER THE EARLIER RUN'S WORDS (ADR-0186). A
// revoke step's first run ended not done on a conclusion; the retry is told
// from the engine's record that the step's run began, ended and was recorded
// not done, and nothing that run said, its recorded line included.
// Mutation: tell a run the ledger's records without the plan's record of a
// run, or hand it the earlier run's words, and this fails.
func TestARetryReadsTheLedgerAndNeverTheEarlierRunsWords(t *testing.T) {
	t.Parallel()
	const line = "Google Cloud showed the old key as compromised."
	f, card := goalBrowserRig(t, revokePlan,
		evals.Call("r0", "browser_read", map[string]any{}),
		end("e0", wire.PlanRunNotDone, line), evals.Say(guessed),
		evals.Call("r1", "browser_read", map[string]any{}),
		end("e1", wire.PlanRunDone, "Old key revoked."), evals.Say("Revoked."))
	page := &wire.BrowserReport{URL: cloudKeysURL, Title: "Credentials", Outline: "- main"}
	runStep(t, f, card, "first", "revoke-old", page, &wire.BrowserReport{})
	asked := len(f.Model.Requests())
	runStep(t, f, card, "retry", "revoke-old", page, &wire.BrowserReport{})
	requests := f.Model.Requests()
	if len(requests) <= asked {
		t.Fatal("the retry never asked the model")
	}
	told := promptOf(requests[asked])
	if !strings.Contains(told, "the browser run of step revoke-old of the plan “Retire the SRE agent's "+
		"old key”, begun ") || !strings.Contains(told, "the plan recorded the step not done") {
		t.Errorf("the retry was not told the earlier run from the ledger:\n%s", told)
	}
	for _, gone := range []string{guessed, line} {
		if strings.Contains(told, gone) {
			t.Errorf("the retry was handed the earlier run's words %q:\n%s", gone, told)
		}
	}
}
