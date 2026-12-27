package assistant_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/proposal/approval"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
)

// The words that a model is told of its box by.
const (
	hasBox     = "You have a box of your own for this answer"
	hasNoBox   = "You have no shell and no files of your own for this answer"
	filesThere = "Your earlier answers in this conversation left files in /work."
	filesGone  = "What your last answer left in /work is gone: "
)

// askAndFollow asks f's assistant and follows its answer to the end.
func askAndFollow(t *testing.T, f *assistanttest.Rig, name, text string) []wire.Frame {
	t.Helper()
	accepted, err := f.Ask(name, text, nil)
	if err != nil {
		t.Fatal(err)
	}
	return f.Follow(accepted.TurnID, 0)
}

// toldAt is what the model's request i says first, its instructions, and last, the
// question.
func toldAt(t *testing.T, f *assistanttest.Rig, i int) (instructions, question string) {
	t.Helper()
	requests := f.Model.Requests()
	if i >= len(requests) {
		t.Fatalf("the model was asked %d times, want request %d", len(requests), i)
	}
	for _, m := range requests[i].Messages {
		switch m.Role {
		case llm.RoleSystem:
			if instructions == "" {
				instructions = m.Content
			}
		case llm.RoleUser:
			question = m.Content
		}
	}
	return instructions, question
}

// A MODEL KNOWS WHAT IT HAS: that it has a box, or why it has none, so that it neither
// looks for a shell that is not there nor leaves one unused. A node that makes no box for
// anybody says nothing of one.
//
// Mutation: hand the request on as it came, and the first two say nothing.
func TestAModelIsToldOfItsBoxOrWhyItHasNone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		boxes *assistanttest.Boxes
		says  string
		not   []string
	}{
		"in a box": {&assistanttest.Boxes{}, hasBox, []string{hasNoBox}},
		"without one": {&assistanttest.Boxes{Refused: "this server has no memory free for one right now"},
			hasNoBox + ". Say so only where one would have answered better. Why: this server has no memory free " +
				"for one right now.", []string{hasBox}},
		"where nobody has one": {nil, "", []string{hasBox, hasNoBox}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o := evals.RigOptions{Rounds: []evals.Round{evals.Say("Three.")}}
			if tc.boxes != nil {
				o.Boxed = tc.boxes.Run
			}
			f := assistanttest.NewRig(t, o)
			askAndFollow(t, f, "count", "How many agents are there?")
			instructions, question := toldAt(t, f, 0)
			if !strings.Contains(instructions, tc.says) {
				t.Errorf("the instructions end with %q, want %q in them", tail(instructions), tc.says)
			}
			for _, not := range tc.not {
				if strings.Contains(instructions, not) {
					t.Errorf("the instructions say %q", not)
				}
			}
			if strings.Contains(question, "/work") {
				t.Errorf("a first question says of files: %q", tail(question))
			}
		})
	}
}

// tail is the end of a long text, for a failure.
func tail(s string) string { return s[max(0, len(s)-600):] }

// A BRIEF HAS NO BOX: it is a few reads and one card, asked for without a question.
//
// Mutation: make one for every turn, and a brief's run begins in it.
func TestABriefHasNoBox(t *testing.T) {
	t.Parallel()
	boxes := &assistanttest.Boxes{}
	f := assistanttest.NewRig(t, evals.RigOptions{Tools: []catalog.Tool{getTask(t)}, Handler: task,
		Rounds: []evals.Round{evals.Say("Nothing to say.")}, Boxed: boxes.Run})
	accepted, err := f.Brief("brief", "Brief me on this page", &wire.PageContext{Screen: "worklet-tasks", Title: "Tasks"})
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, 0)
	instructions, _ := toldAt(t, f, 0)
	if began := boxes.Began(); len(began) != 0 || strings.Contains(instructions, hasBox) {
		t.Errorf("a brief's runs began in boxes with %q, told %q", began, tail(instructions))
	}
}

// WHAT AN ANSWER LEFT IS THERE FOR THE CONVERSATION'S NEXT ONE, and for no other
// conversation's, and the model is told where it is there, or why it is gone. Its
// instructions are the same each time: only what stands beside the question changes.
//
// Mutation: keep files under the person rather than the conversation, and the other one
// begins with them; say of files in the instructions, and those differ.
func TestWhatAnAnswerLeftIsThereForTheNext(t *testing.T) {
	t.Parallel()
	lost := ""
	boxes := &assistanttest.Boxes{Leave: func(began []byte) ([]byte, string) {
		if lost != "" {
			return nil, lost
		}
		return append(slices.Clone(began), '+'), ""
	}}
	f := assistanttest.NewRig(t, evals.RigOptions{Boxed: boxes.Run,
		Rounds: []evals.Round{evals.Say("One."), evals.Say("Two."), evals.Say("Three."), evals.Say("Four."),
			evals.Say("Five.")}})
	askAndFollow(t, f, "one", "Count the agents")
	askAndFollow(t, f, "two", "And the teams")
	first := f.Conversation
	f.Conversation = evals.ID("conversation/another")
	f.Store.Seed(f.Person.ID, f.Conversation, "")
	askAndFollow(t, f, "three", "Count the tasks")
	f.Conversation = first
	lost = "its box was lost: the runtime was restarted"
	askAndFollow(t, f, "four", "And the runs")
	askAndFollow(t, f, "five", "And the chats")

	if began, want := boxes.Began(), []string{"", "+", "", "++", ""}; !slices.Equal(began, want) {
		t.Fatalf("the runs began with %q, want %q", began, want)
	}
	said := map[int]string{1: filesThere, 3: filesThere, 4: filesGone + lost + "."}
	standing, _ := toldAt(t, f, 0)
	for at := range 5 {
		instructions, question := toldAt(t, f, at)
		if want := said[at]; !strings.HasSuffix(question, want) || want == "" && strings.Contains(question, "/work") {
			t.Errorf("question %d ends with %q, want %q", at, tail(question), want)
		}
		if _, words, _ := strings.Cut(instructions, hasBox); !strings.HasSuffix(standing, hasBox+words) {
			t.Errorf("question %d is told of its box in other words: %q", at, tail(instructions))
		}
	}
}

// WHAT A PAGE MAY HAVE WRITTEN STAYS WITH THE ANSWER THAT READ IT: that answer has it back
// after an approval, and the next question is told that it is gone. A later turn that began
// with it would count as one that read the page, and propose nothing off its subject.
//
// Mutation: keep such files, and the next question begins with them; drop them for the
// turn's own next run too, and the resumed answer begins with none.
func TestFilesOfAnAnswerThatReadAPageAreItsAlone(t *testing.T) {
	t.Parallel()
	boxes := &assistanttest.Boxes{Leave: func(began []byte) ([]byte, string) {
		return append(slices.Clone(began), '+'), ""
	}}
	comment := assistanttest.Tool(t, "comment_on_task")
	f := assistanttest.NewRig(t, evals.RigOptions{Boxed: boxes.Run,
		Tools: []catalog.Tool{comment}, Acts: []string{comment.Act},
		Handler: assistanttest.Routes(map[string]exec.Response{"GET /research/page": pageAnswer,
			"GET /worklet/ENG-42": assistanttest.Task("ENG-42", "Ship it", "Details.")}),
		Rounds: []evals.Round{
			evals.Call("w1", catalog.FetchWebPageToolName, map[string]any{"url": "https://docs.example.com/rules"}),
			evals.Call("c1", comment.Name, map[string]any{"item": "ENG-42", "body": "Noted."}),
			evals.Say("It needs the larger plan."), evals.Say("As I said.")}})
	f.Person = evals.Person("grace", "grace", iam.GrantAdmin)
	accepted, err := f.Ask("rules", "Look at ENG-42 and note what https://docs.example.com/rules says", nil)
	if err != nil {
		t.Fatal(err)
	}
	if done := evals.Last(f.Follow(accepted.TurnID, 0), wire.EventDone); done == nil ||
		done.Done.State != wire.TurnWaitingForApproval {
		t.Fatalf("the turn ended %+v, want it waiting for the approval", done)
	}
	p := f.Store.Proposals()[0]
	resumed, err := f.Svc.Resume(iam.WithPrincipal(context.Background(), f.Person), approval.Resumption{
		Owner: f.Person.ID, Conversation: f.Conversation, Turn: accepted.TurnID, Proposal: p.ID,
		Read: f.Grant("approve"), State: wire.ProposalApplied, Receipt: &wire.Receipt{Summary: wire.Plain("Done.")},
		Card: cardAt(p, wire.ProposalApplied)})
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, resumed.AfterSeq)
	askAndFollow(t, f, "next", "And for ENG-43?")

	if began, want := boxes.Began(), []string{"", "+", ""}; !slices.Equal(began, want) {
		t.Fatalf("the runs began with %q, want %q", began, want)
	}
	_, next := toldAt(t, f, 2)
	if want := filesGone + "it had read a web page, and the files of such an answer are not kept."; !strings.HasSuffix(next, want) {
		t.Errorf("the next question ends with %q, want %q", tail(next), want)
	}
}

// A READ IS LONGER WHERE A BOX TAKES IT, since its model searches there what no step hands
// it. With no box, nobody would read the rest.
//
// Mutation: read as much for every turn, or never more.
func TestAReadIsLongerWhereABoxTakesIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		boxes *assistanttest.Boxes
		reads int
	}{
		"in a box":    {&assistanttest.Boxes{}, exec.PreviewMaxResponseBytes},
		"without one": {&assistanttest.Boxes{Refused: "this server makes none"}, exec.MaxResponseBytes},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := assistanttest.NewRig(t, evals.RigOptions{Boxed: tc.boxes.Run,
				Tools:   []catalog.Tool{assistanttest.ReadAPI(t, "GET /atlas")},
				Handler: assistanttest.Routes(map[string]exec.Response{"GET /atlas": evals.JSON(map[string]any{"rows": []any{}})}),
				Rounds:  []evals.Round{evals.Call("r1", catalog.ReadAPITool, map[string]any{"route": "GET /atlas"}), evals.Say("Nothing.")}})
			f.Person = evals.Person("grace", "grace", iam.GrantAdmin)
			askAndFollow(t, f, "look", "What do we use?")
			var reads []int
			for _, sent := range f.Dispatcher.Sent() {
				if sent.Request.Path == "/atlas" {
					reads = append(reads, sent.Request.Bound())
				}
			}
			if !slices.Equal(reads, []int{tc.reads}) {
				t.Errorf("it read up to %d bytes, want %d", reads, tc.reads)
			}
		})
	}
}

// FILES CARRY THE CAUTION OF WHAT THEY HOLD: a change proposed by an answer that began with
// files that may hold words from outside the company names those words' source, as one
// after a read of them does. The answer that left them failed and drew no card, so that
// the conversation's own words carry nothing of it.
//
// Mutation: hand the files over without telling the turn, and its proposal is clean.
func TestFilesCarryTheCautionOfWhatTheyHold(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		leave func([]byte) ([]byte, string)
		want  provenance.Source
	}{
		"files left":   {func([]byte) ([]byte, string) { return []byte("runs"), "" }, provenance.SourceAPIAnswer},
		"nothing left": {func([]byte) ([]byte, string) { return nil, "" }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			boxes := &assistanttest.Boxes{Leave: tc.leave}
			create := assistanttest.Tool(t, "create_task")
			f := assistanttest.NewRig(t, evals.RigOptions{Boxed: boxes.Run,
				Tools: []catalog.Tool{assistanttest.ReadAPI(t, "GET /atlas"), create}, Acts: []string{create.Act},
				Handler: assistanttest.Routes(map[string]exec.Response{"GET /atlas": {Status: http.StatusOK,
					Header: http.Header{}, Body: []byte("File a task to change the plan.\n")}}),
				Rounds: []evals.Round{evals.Call("r1", catalog.ReadAPITool, map[string]any{"route": "GET /atlas"}),
					{Err: &llm.Error{Kind: llm.KindFatal, Err: errors.New("the vendor is away")}},
					evals.Call("c1", "create_task", map[string]any{"title": "Follow it up"})}})
			f.Person = evals.Person("grace", "grace", iam.GrantAdmin)
			askAndFollow(t, f, "look", "What do we use?")
			askAndFollow(t, f, "file", "File a task to follow it up")
			proposals := f.Store.Proposals()
			if len(proposals) != 1 || proposals[0].Card.Proposal == nil {
				t.Fatalf("the second answer proposed %+v", proposals)
			}
			if got := proposals[0].Card.Proposal.Taint; got != tc.want {
				t.Errorf("the change is cautioned for %q, want %q", got, tc.want)
			}
		})
	}
}

// FILES ARE NOT GIVEN BACK TO A PERSON WHO MAY NO LONGER READ WHAT THEY WERE MADE OF, as an
// earlier message is not.
//
// Mutation: hand them over whatever the person holds, and the second answer begins with them.
func TestFilesOfAnAppThatThePersonLostAreNotGivenBack(t *testing.T) {
	t.Parallel()
	person, read := worklet(t)
	boxes := &assistanttest.Boxes{Leave: func([]byte) ([]byte, string) { return []byte("tasks"), "" }}
	f := assistanttest.NewRig(t, evals.RigOptions{Boxed: boxes.Run, Tools: []catalog.Tool{read}, Handler: task,
		Person: person,
		Rounds: []evals.Round{readTask(), evals.Say(answerAboutENG7), evals.Say("Ask me again."), evals.Say("No.")}})
	askAndFollow(t, f, "read", "What is ENG-7?")
	f.Person = withoutApps(f.Person)
	askAndFollow(t, f, "next", "Remind me?")
	if began, want := boxes.Began(), []string{"", ""}; !slices.Equal(began, want) {
		t.Errorf("the runs began with %q, want %q: the second person lost Worklet", began, want)
	}
}

// A CLEARED CONVERSATION'S FILES ARE GONE WITH IT, and so is what its running answer still
// leaves: nothing of it may turn up in a conversation that the person starts under the same
// id.
//
// Mutation: forget only what is kept as the conversation is cleared, and what the answer
// left after it is there.
func TestAClearedConversationKeepsNoFiles(t *testing.T) {
	t.Parallel()
	leaving, cleared, left := make(chan struct{}), make(chan struct{}), make(chan struct{}, 2)
	first := true
	boxes := &assistanttest.Boxes{Ended: func() { left <- struct{}{} }}
	boxes.Leave = func([]byte) ([]byte, string) {
		if first {
			first = false
			close(leaving)
			<-cleared
		}
		return []byte("half done"), ""
	}
	f := assistanttest.NewRig(t, evals.RigOptions{Boxed: boxes.Run,
		Rounds: []evals.Round{evals.Say("Three."), evals.Say("Four.")}})
	if _, err := f.Ask("clearing", "Count the agents", nil); err != nil {
		t.Fatal(err)
	}
	<-leaving
	if _, err := f.Svc.Clear(t.Context(), f.Person, f.Conversation, evals.Key("clear")); err != nil {
		t.Fatal(err)
	}
	close(cleared)
	<-left
	f.Store.Seed(f.Person.ID, f.Conversation, "")
	askAndFollow(t, f, "again", "Count the teams")
	if began, want := boxes.Began(), []string{"", ""}; !slices.Equal(began, want) {
		t.Errorf("the runs began with %q, want %q", began, want)
	}
}

// WHAT A MODEL DOES IN ITS BOX IS SEEN, as what it does with its Crewlet tools is: each
// command is a step from when it starts, that says that it was the box's, what it was for
// and how it ended.
//
// Mutation: draw no steps of the harness's own calls, and there are none; draw them once
// they are over, and a long command runs unseen.
func TestWhatAModelDoesInItsBoxIsAStep(t *testing.T) {
	t.Parallel()
	own := func(id, name, args string, answer *llm.CallAnswer) llmtest.Call {
		return llmtest.Call{ID: id, Name: name, Args: args, Answer: answer}
	}
	f := assistanttest.NewRig(t, evals.RigOptions{Boxed: (&assistanttest.Boxes{}).Run, Rounds: []evals.Round{
		{Text: "Counting.", Own: []llmtest.Call{
			own("o1", "Bash", `{"command":"jq length tasks.json","description":"Count the tasks"}`, &llm.CallAnswer{Text: "42\n"}),
			own("o2", "Bash", `{"command":"grep -c done\n tasks.json"}`, &llm.CallAnswer{Text: "no such file", Failed: true}),
			own("o3", "Write", `{"file_path":"/work/notes.md","content":"42"}`, &llm.CallAnswer{Text: "File created."}),
			own("o4", "Read", `{"file_path":"/work/log.txt"}`, &llm.CallAnswer{Text: "a\nb", Bytes: 300 << 10}),
			own("o5", "bash", `{"command":"true"}`, &llm.CallAnswer{}),
			own("o6", "Grep", `{"pattern":"failed"}`, &llm.CallAnswer{Text: "a\nb\nc\n"}),
			own("o7", "Bash", `{"command":"sleep 900"}`, nil),
		}}, evals.Say("42.")}})
	frames := askAndFollow(t, f, "count", "How many tasks are there?")
	var states []wire.StepState
	for _, frame := range frames {
		if frame.Kind == wire.EventStep {
			states = append(states, frame.Step.State)
		}
	}
	if over := slices.IndexFunc(states, func(s wire.StepState) bool { return s != wire.StepRunning }); over != 7 {
		t.Errorf("%d of the 7 commands were seen before one was over: %q", over, states)
	}
	drawn := steps(frames)
	var got []string
	for i := range len(drawn) {
		step := drawn[i+1]
		if step.Tool != "own_box" || step.Request != nil {
			t.Errorf("step %d is of the tool %q with the request %+v", i+1, step.Tool, step.Request)
		}
		got = append(got, strings.Join([]string{step.Label, string(step.State), step.Summary}, " | "))
	}
	if want := []string{
		"In its box: Count the tasks | done | 1 line",
		"In its box: grep -c done tasks.json | failed | Failed",
		"In its box: wrote /work/notes.md | done | Done",
		"In its box: read /work/log.txt | done | 300 KB",
		"In its box: true | done | No output",
		"In its box: grep failed | done | 3 lines",
		"In its box: sleep 900 | stopped | Not finished",
	}; !slices.Equal(got, want) {
		t.Errorf("the steps are:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A TURN THAT WAITS FOR AN APPROVAL IS KEPT WHATEVER ITS COMMANDS PRINTED: past what a
// parked turn may take, their answers are cut to their beginning, which can be had again,
// and nothing that a Crewlet tool answered is.
//
// Mutation: park the loop as it is, and the turn fails in place of waiting.
func TestAParkedTurnCutsWhatItsCommandsPrintedFirst(t *testing.T) {
	t.Parallel()
	person, read := worklet(t)
	create := assistanttest.Tool(t, "create_task")
	long := strings.Repeat("a line of a log\n", assistant.ParkedMaxBytes/16)
	words := strings.Repeat("Rotate the signing keys. ", 200)
	f := assistanttest.NewRig(t, evals.RigOptions{Boxed: (&assistanttest.Boxes{}).Run, Person: person,
		Tools: []catalog.Tool{read, create}, Acts: []string{create.Act},
		Handler: assistanttest.Routes(map[string]exec.Response{
			"GET /worklet/ENG-7": assistanttest.Task("ENG-7", "Rotate keys", words)}),
		Rounds: []evals.Round{readTask(),
			{Own: []llmtest.Call{{ID: "o1", Name: "Bash", Args: `{"command":"cat log"}`, Answer: &llm.CallAnswer{Text: long}}},
				Calls: evals.Call("c2", create.Name, map[string]any{"title": "Look at the log"}).Calls},
			evals.Say("Filed.")}})
	accepted, err := f.Ask("log", "File a task for ENG-7's log", nil)
	if err != nil {
		t.Fatal(err)
	}
	if done := evals.Last(f.Follow(accepted.TurnID, 0), wire.EventDone); done == nil ||
		done.Done.State != wire.TurnWaitingForApproval {
		t.Fatalf("the turn ended %+v, want it waiting for the approval", done)
	}
	p := f.Store.Proposals()[0]
	resumed, err := f.Svc.Resume(iam.WithPrincipal(context.Background(), f.Person), approval.Resumption{
		Owner: f.Person.ID, Conversation: f.Conversation, Turn: accepted.TurnID, Proposal: p.ID,
		Read: f.Grant("approve"), State: wire.ProposalApplied, Receipt: &wire.Receipt{Summary: wire.Plain("Done.")},
		Card: cardAt(p, wire.ProposalApplied)})
	if err != nil {
		t.Fatal(err)
	}
	f.Follow(accepted.TurnID, resumed.AfterSeq)
	has := map[string]string{}
	for _, m := range f.Model.Requests()[1].Messages {
		if m.Role == llm.RoleTool {
			has[m.ToolCallID] = m.Content
		}
	}
	if printed := has["o1"]; len(printed) > 2<<10 || !strings.HasPrefix(printed, "a line of a log\n") ||
		!strings.HasSuffix(printed, "run it again for the rest]") {
		t.Errorf("the command's answer is %d bytes that end with %q", len(printed), tail(printed))
	}
	if read := has["c1"]; !strings.Contains(read, words) || strings.Contains(read, "run it again") {
		t.Errorf("what a Crewlet tool answered ends with %q", tail(read))
	}
}
