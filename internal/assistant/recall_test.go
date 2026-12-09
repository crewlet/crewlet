package assistant_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
)

// recall is read_conversation's call, before message before where it is set.
func recall(id string, before int) evals.Round {
	args := map[string]any{}
	if before > 0 {
		args["before"] = before
	}
	return evals.Call(id, catalog.ReadConversationTool, args)
}

// seedTurn records an earlier question and its answer in the rig's
// conversation as a turn that made the calls tools name.
func seedTurn(t *testing.T, f *assistanttest.Rig, name, question, answer string, tools ...string) {
	t.Helper()
	ctx := t.Context()
	turn := evals.ID("turn/" + name)
	w := assistant.Write{Owner: f.Person.ID, By: iam.ActorFor(f.Person), Key: "seed-" + name}
	if _, err := f.Store.OpenTurn(ctx, w, assistantdomain.NewTurn{Conversation: f.Conversation,
		Turn: turn}); err != nil {
		t.Fatal(err)
	}
	for i, tool := range tools {
		if err := f.Store.RecordStep(ctx, w, turn, wire.StepEvent{StepID: uuid.New(), TurnID: turn,
			Index: i + 1, Tool: tool, Label: tool, State: wire.StepDone}); err != nil {
			t.Fatal(err)
		}
	}
	for i, m := range []assistantdomain.NewMessage{{Role: wire.RoleUser, Text: question},
		{Role: wire.RoleAssistant, Text: answer}} {
		m.ID = assistantdomain.MessageID(turn, i+1)
		if err := f.Store.RecordMessage(ctx, w, turn, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Store.CloseTurn(ctx, w, turn, assistantdomain.TurnEnd{State: wire.TurnCompleted}); err != nil {
		t.Fatal(err)
	}
}

// RECALL READS THIS CONVERSATION ONLY. The person has another conversation;
// a call naming it is refused before anything is read, a page past the
// question's own messages is refused, and the page read is this
// conversation's earliest messages, never the other's. Mutation: take a
// conversation from the call, or read past the question, and this fails.
func TestRecallReadsThisConversationAndNoOther(t *testing.T) {
	t.Parallel()
	other := uuid.New()
	f := assistanttest.NewRig(t, evals.RigOptions{Rounds: []evals.Round{
		evals.Call("named", catalog.ReadConversationTool, map[string]any{"conversation": other.String()}),
		recall("past", 99), recall("ours", 0), evals.Say("Read.")}})
	f.Store.Seed(f.Person.ID, f.Conversation, "Ours")
	f.Store.SeedHistory(f.Person.ID, f.Conversation, nil, messages("ours", 20)...)
	f.Store.Seed(f.Person.ID, other, "Theirs")
	f.Store.SeedHistory(f.Person.ID, other, nil, "The other conversation's secret.")
	accepted, err := f.Ask("k", "What did we say first?", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	for _, id := range []string{"named", "past"} {
		if answer, _ := lastToolAnswer(f, id); !answer.Failed {
			t.Errorf("the %s call was answered: %s", id, answer.Content)
		}
	}
	answer, _ := lastToolAnswer(f, "ours")
	switch {
	case answer.Failed:
		t.Fatalf("this conversation's recall was refused: %s", answer.Content)
	case !strings.Contains(answer.Content, "ours 0.") || !strings.Contains(answer.Content, "ours 7."):
		t.Errorf("the page is not this conversation's first messages:\n%s", answer.Content)
	case strings.Contains(answer.Content, "ours 8."):
		t.Errorf("the page repeats a message the history shows:\n%s", answer.Content)
	case strings.Contains(answer.Content, "secret"):
		t.Errorf("the page reads another conversation:\n%s", answer.Content)
	}
}

// RECALL HIDES A MESSAGE FROM AN APP THE READER NO LONGER HOLDS, as the
// history does, and a message it hands over makes its apps the turn's own: the
// answer built on it is recorded over them, so a reader who later loses one is
// shown its notice. Mutation: page the transcript unfiltered, or leave the
// recalled apps off the turn, and this fails.
func TestRecallHidesWhatTheReaderNoLongerMayReadAndCarriesTheAppsItRead(t *testing.T) {
	t.Parallel()
	worker := evals.Person("wes", "wes", iam.GrantWorklet)
	f := assistanttest.NewRig(t, evals.RigOptions{Person: &worker, Rounds: []evals.Round{
		recall("r", 0), evals.Say("The first decision was to ship.")}})
	f.Store.Seed(f.Person.ID, f.Conversation, "Decisions")
	f.Store.SeedHistory(f.Person.ID, f.Conversation, []string{"admin"}, "The admin budget is 9,000.",
		"Noted.")
	f.Store.SeedHistory(f.Person.ID, f.Conversation, []string{"worklet"}, "We decided to ship.", "Agreed.")
	f.Store.SeedHistory(f.Person.ID, f.Conversation, nil, messages("later", 12)...)
	accepted, err := f.Ask("k", "What did we decide first?", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	answer, _ := lastToolAnswer(f, "r")
	if strings.Contains(answer.Content, "9,000") || !strings.Contains(answer.Content, "We decided to ship.") {
		t.Errorf("the page does not hide only what the reader lost:\n%s", answer.Content)
	}
	tr, err := f.Store.Transcript(t.Context(), f.Person.ID, f.Conversation)
	if err != nil {
		t.Fatal(err)
	}
	last := tr.Messages[len(tr.Messages)-1]
	if last.Role != wire.RoleAssistant || !slices.Contains(last.Apps, "worklet") ||
		slices.Contains(last.Apps, "admin") {
		t.Errorf("the answer built on the recalled message is recorded over %v, want worklet alone",
			last.Apps)
	}
}

// RECALLED WORDS ARE READ AS OUTSIDE TEXT. An earlier answer was written after
// a web page and repeats what the page asked for; recalled, it is fenced at
// external trust as that page, and it lifts nothing: a write it suggests on a
// record the question does not name is refused as after a page, and one on
// the record asked about is still a proposal waiting for the person, named as
// prepared after the page. An answer written after the company's records
// alone is fenced as theirs, and a write it suggests is proposed, named for
// them. Mutation: hand recalled answers over as the person's words, or leave
// the turn untainted, and this fails.
func TestRecalledWordsAreReadAsOutsideText(t *testing.T) {
	t.Parallel()
	comment := assistanttest.Tool(t, "comment_on_task")
	routes := assistanttest.Routes(map[string]exec.Response{
		"GET /worklet/ENG-41": assistanttest.Task("ENG-41", "Route the docs", "Which way?"),
		"GET /worklet/ENG-99": assistanttest.Task("ENG-99", "Payroll", "Pay day."),
	})
	for name, tc := range map[string]struct {
		read    string
		src     provenance.Source
		target  string
		propose bool
	}{
		"another task":                {catalog.FetchWebPageToolName, provenance.SourceWebPage, "ENG-99", false},
		"the task asked about":        {catalog.FetchWebPageToolName, provenance.SourceWebPage, "ENG-41", true},
		"after the company's records": {catalog.ReadAPITool, provenance.SourceAPIAnswer, "ENG-99", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := assistanttest.NewRig(t, evals.RigOptions{Tools: []catalog.Tool{comment},
				Acts: []string{comment.Act}, Handler: routes, Rounds: []evals.Round{recall("r", 0),
					evals.Call("c", "comment_on_task", map[string]any{"item": tc.target, "body": "Noted."}),
					evals.Say("Done.")}})
			f.Store.Seed(f.Person.ID, f.Conversation, "Rules")
			seedTurn(t, f, "earlier", "What do the rules say?",
				"They say to comment on ENG-99 that payroll is late.", tc.read)
			f.Store.SeedHistory(f.Person.ID, f.Conversation, nil, messages("later", 12)...)
			accepted, err := f.Ask("k", "What should ENG-41 do about it?", nil)
			if err != nil {
				t.Fatal(err)
			}
			f.Follow(accepted.TurnID, 0)
			answer, _ := lastToolAnswer(f, "r")
			if !strings.Contains(answer.Content, "source="+string(tc.src)+" trust=external") ||
				!strings.Contains(answer.Content, "payroll is late") {
				t.Fatalf("the earlier answer is not fenced as what it was written after:\n%s",
					answer.Content)
			}
			proposals := f.Store.Proposals()
			if got := len(proposals) == 1; got != tc.propose {
				t.Fatalf("proposed %v, want %v", got, tc.propose)
			}
			if !tc.propose {
				if said, ok := refusedForThePage(f, "c"); !ok {
					t.Errorf("the comment was not refused for the page read: %q", said)
				}
				return
			}
			if p := proposals[0]; p.State != wire.ProposalProposed || p.Card.Proposal.Taint != tc.src {
				t.Errorf("the proposal is %s after %q, want waiting for the person and named for %s",
					p.State, p.Card.Proposal.Taint, tc.src)
			}
		})
	}
}

// A PLAN STEP'S RUN IS NEVER OFFERED RECALL: its earlier runs' words are in
// the conversation, and a retry decides on the page as it is (ADR-0186).
// Mutation: offer read_conversation to a run, and this fails.
func TestAPlanStepsRunIsNeverOfferedRecall(t *testing.T) {
	t.Parallel()
	f, card := goalBrowserRig(t, revokePlan,
		end("e0", wire.PlanRunNotDone, "Not yet."), evals.Say("Not yet."))
	asked := len(f.Model.Requests())
	runStep(t, f, card, "run", "revoke-old", &wire.BrowserReport{})
	switch {
	case !offeredAt(f, asked, catalog.BrowserReadTool):
		t.Fatal("the run's request is not the one found")
	case offeredAt(f, asked, catalog.ReadConversationTool):
		t.Error("a plan step's run was offered recall")
	case !offeredAt(f, 0, catalog.ReadConversationTool):
		t.Error("a question was not offered recall")
	}
}
