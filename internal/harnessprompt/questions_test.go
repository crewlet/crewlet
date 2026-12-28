package harnessprompt

import (
	"reflect"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// databaseQuestion takes one option, the first recommended, and checksQuestion any.
func databaseQuestion() decision.Question {
	return decision.Question{ID: "1", Header: "Database", Question: "Which database should the service use?",
		Options: []decision.Option{{ID: "1", Label: "Postgres", Detail: "What the other services use"},
			{ID: "2", Label: "SQLite", Detail: "No server to run"}}, Recommended: []string{"1"}}
}

func checksQuestion() decision.Question {
	return decision.Question{ID: "2", Header: "Checks", Question: "Which checks should run on each push?",
		Multiple: true, Options: []decision.Option{{ID: "1", Label: "Lint"}, {ID: "2", Label: "Tests"},
			{ID: "3", Label: "Scan"}}}
}

// questioned is a call of a harness's question tool, asking questions.
func questioned(questions ...decision.Question) sandbox.PromptAsked {
	return sandbox.PromptAsked{Kind: sandbox.PromptQuestions, Tool: "AskUserQuestion", Call: "toolu_3",
		Step: sandbox.StepID("AskUserQuestion", []byte(questions[0].Question)), Questions: questions}
}

// AN AGENT'S OWN QUESTION IS PUT AS IT ASKED IT: one that takes one option is the decision
// it is, answered with one press, and several, or one that takes any of its options, are
// each put whole, named in a line. The agent is told its answer is its next prompt, and no
// step is looked for, since none waits.
//
// Mutation: put every call as several questions, drop what is recommended, or look for a
// step it may take, and this is red.
func TestAnAgentsQuestionIsPutAsItAskedIt(t *testing.T) {
	t.Parallel()
	one, any := databaseQuestion(), checksQuestion()
	noHeader := one
	noHeader.Header = ""
	for name, c := range map[string]struct {
		asked sandbox.PromptAsked
		want  sandbox.Ask
	}{
		"one that takes one option": {questioned(one), sandbox.Ask{Question: one.Question,
			Decision: &decision.Decision{Question: one.Question, Options: one.Options, Recommended: "1",
				Role: decision.RoleApprover, Evidence: []decision.Evidence{{Kind: decision.EvidenceTask,
					Ref: "0190c6e4-0000-7000-8000-000000000001", Label: "ENG-7"}}}}},
		"one that takes any": {questioned(any), sandbox.Ask{Question: any.Question, Questions: []decision.Question{any}}},
		"several": {questioned(one, any), sandbox.Ask{Question: "2 questions: Database, Checks",
			Questions: []decision.Question{one, any}}},
		"several, one with no header": {questioned(any, noHeader), sandbox.Ask{
			Question: "2 questions, the first: " + any.Question, Questions: []decision.Question{any, noHeader}}},
	} {
		nudged, r := 0, &record{run: sandbox.PendingRun{WorkItem: &types.WorkItem{Backend: types.WorkWorklet,
			ID: "0190c6e4-0000-7000-8000-000000000001", Key: "ENG-7"}}}
		if got := asker(r, c.asked, &nudged).Answer(t.Context(), nil, ""); got != "no: "+sayOfQuestions.put {
			t.Errorf("%s: the harness is told %q, want no, and that a person is asked", name, got)
			continue
		}
		c.want.To = sandbox.AskToRequester
		c.want.Prompt = &sandbox.HarnessPrompt{Kind: sandbox.PromptQuestions, Step: c.asked.Step}
		if len(r.asks) != 1 || !reflect.DeepEqual(r.asks[0], c.want) || nudged != 1 {
			t.Errorf("%s: a person is asked\n%+v\nwant\n%+v", name, r.asks, c.want)
		}
		if len(r.took) != 0 {
			t.Errorf("%s: a step was looked for: %q", name, r.took)
		}
	}
}

// WHAT AN AGENT SHOWS BESIDE AN OPTION IS READ BESIDE THE QUESTION, under the option's
// name, as text: nothing in it draws a link or closes its block early.
//
// Mutation: leave a preview out, or its option unnamed, and this is red.
func TestWhatIsShownBesideAnOptionIsRead(t *testing.T) {
	t.Parallel()
	asked := questioned(databaseQuestion(), checksQuestion())
	asked.Previews = []sandbox.OptionPreview{{Question: 0, Option: 1, Shows: "a.db\n```\n[x](http://x)"},
		{Question: 1, Option: 0, Shows: "make lint"}}
	ask, refusal := wordQuestions(asked, nil)
	want := "**Question 1, SQLite**\n\n````text\na.db\n```\n[x](http://x)\n````\n\n" +
		"**Question 2, Lint**\n\n```text\nmake lint\n```"
	if refusal != "" || ask.Context != want {
		t.Errorf("beside the questions a person reads\n%s\nwant\n%s (%s)", ask.Context, want, refusal)
	}
	asked.Questions, asked.Previews = asked.Questions[:1], asked.Previews[:1]
	if ask, _ = wordQuestions(asked, nil); !strings.HasPrefix(ask.Context, "**SQLite**\n") {
		t.Errorf("beside one question a person reads\n%s\nwant its option named alone", ask.Context)
	}
}

// A QUESTION TOO LONG TO SHOW IS THE AGENT'S TO SHORTEN, every text of it named at once as
// the agent wrote it, and so is one nobody could answer. Nobody is asked.
//
// Mutation: cut a text to fit, stop at the first fault, or record what was refused, and
// this is red.
func TestAQuestionNobodyCanBeShownIsSentBack(t *testing.T) {
	t.Parallel()
	long, first := checksQuestion(), databaseQuestion()
	long.Question = strings.Repeat("q", decision.MaxQuestion+1)
	long.Header = strings.Repeat("h", decision.MaxHeader+1)
	long.Options[2].Label = strings.Repeat("l", decision.MaxOptionLabel+1)
	long.Options[2].Detail = strings.Repeat("d", decision.MaxOptionDetail+1)
	beside := questioned(first)
	beside.Previews = []sandbox.OptionPreview{{Shows: strings.Repeat("p", besideBytes)}}
	alike := checksQuestion()
	alike.Options = alike.Options[:1]
	for name, c := range map[string]struct {
		asked sandbox.PromptAsked
		says  []string
	}{
		"each text of it": {questioned(first, long), []string{"question 2: 301 bytes, of at most 300",
			"the header of question 2: 41 bytes, of at most 40",
			"the label of option 3 of question 2: 81 bytes, of at most 80",
			"the description of option 3 of question 2: 501 bytes, of at most 500"}},
		"its previews":        {beside, []string{"the previews together: ", "Shorten that"}},
		"one with one option": {questioned(alike), []string{"nobody could answer it", "questions[0].options holds 1"}},
	} {
		nudged, r := 0, &record{}
		got := asker(r, c.asked, &nudged).Answer(t.Context(), nil, "")
		for _, said := range append(c.says, "Nobody was asked") {
			if !strings.Contains(got, said) {
				t.Errorf("%s: the agent is told %q, want it to say %q", name, got, said)
			}
		}
		if len(r.asks) != 0 || nudged != 0 {
			t.Errorf("%s: a person was asked %+v", name, r.asks)
		}
	}
}

// AN AGENT THAT ASKED IS TOLD OF A QUESTION, never of a step a person has to allow: that
// this one waits already, that another does, or that it was not recorded.
//
// Mutation: tell it what a step is told, and this is red.
func TestAnAgentIsToldOfItsQuestionAsOne(t *testing.T) {
	t.Parallel()
	asked := questioned(databaseQuestion())
	for name, c := range map[string]struct {
		run  sandbox.PendingRun
		runs bool
		want string
	}{
		"the same question": {sandbox.PendingRun{Question: "x", HarnessPrompt: &sandbox.HarnessPrompt{
			Step: asked.Step}}, true, sayOfQuestions.waitsAlready},
		"another":   {sandbox.PendingRun{Question: "x"}, true, sayOfQuestions.waitsOnAnother},
		"no record": {sandbox.PendingRun{}, false, sayOfQuestions.notAsked},
	} {
		nudged := 0
		a := asker(&record{run: c.run, outcome: sandbox.AskAlreadyAsked}, asked, &nudged)
		if !c.runs {
			a.Runs = nil
		}
		if got := a.Answer(t.Context(), nil, ""); got != "no: "+c.want {
			t.Errorf("%s: the agent is told %q, want %q", name, got, c.want)
		}
		for _, step := range []sayings{sayOfStep, sayOfPlan} {
			if c.want == step.waitsAlready || c.want == step.waitsOnAnother || c.want == step.notAsked {
				t.Errorf("%s: a question is spoken of as a step: %q", name, c.want)
			}
		}
	}
}
