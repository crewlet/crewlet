package harnessprompt

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// record is a run's record: what a person let the run take, and each question put on it.
type record struct {
	run     sandbox.PendingRun
	gone    bool
	allowed []string
	took    []string
	asks    []sandbox.Ask
	// outcome is what an ask is answered with, recorded where it is "".
	outcome                 sandbox.AskOutcome
	getErr, takeErr, askErr error
}

func (r *record) Get(context.Context, string) (sandbox.PendingRun, bool, error) {
	return r.run, !r.gone && r.getErr == nil, r.getErr
}

func (r *record) TakeStep(_ context.Context, turnID, launch, step, call string) (bool, error) {
	r.took = append(r.took, strings.Join([]string{turnID, launch, step, call}, " "))
	return slices.Contains(r.allowed, step), r.takeErr
}

func (r *record) RecordAsk(_ context.Context, _, _ string, ask sandbox.Ask) (sandbox.AskOutcome, error) {
	if err := errors.Join(ask.Validate(), r.askErr); err != nil {
		return "", err
	}
	if r.outcome != "" {
		return r.outcome, nil
	}
	r.asks = append(r.asks, ask)
	return sandbox.AskRecorded, nil
}

// harness hands over asked and reads its answers as "yes: <tool>" and "no: <why>".
type harness struct {
	asked sandbox.PromptAsked
	err   error
}

func (h harness) Read(json.RawMessage) (sandbox.PromptAsked, error) { return h.asked, h.err }
func (harness) Allow(asked sandbox.PromptAsked) string              { return "yes: " + asked.Tool }
func (harness) Deny(why string) string                              { return "no: " + why }
func (harness) Before(may bool) string {
	if may {
		return "unreviewed"
	}
	return "reviewed"
}

// publish is a step a harness asks about, and planned a plan it wants approved.
func publish() sandbox.PromptAsked {
	return sandbox.PromptAsked{Kind: sandbox.PromptStep, Step: sandbox.StepID("Bash", []byte("npm publish")),
		Call: "toolu_1", Tool: "Bash", Act: "run", On: "npm publish",
		Input: json.RawMessage(`{"command":"npm publish","description":"Publish the package"}`)}
}

func planned() sandbox.PromptAsked {
	return sandbox.PromptAsked{Kind: sandbox.PromptPlan, Step: sandbox.StepID("ExitPlanMode", []byte("plan")),
		Call: "toolu_2", Tool: "ExitPlanMode", Plan: "# Move the queue to v2\n\n1. Add the column.\n2. Backfill it."}
}

// asker answers asked over r, its engine deciding no tool itself, and nudged counting
// each time it is told that a question went on the record.
func asker(r *record, asked sandbox.PromptAsked, nudged *int) Asker {
	return Asker{Runs: r, Prompts: harness{asked: asked}, TurnID: "t1", Launch: "job-1", Seat: "swe",
		Decides: func(string) bool { return false }, Recorded: func(context.Context) { *nudged++ }}
}

// A STEP NOBODY ALLOWED IS PUT TO A PERSON, and its agent is told so at once: the
// question is on the run's record for whoever the work is for, answered by the options a
// step has and by no view of the engine's, and the run's waiter looks at it at once.
//
// Mutation: let the step through as it is asked, or leave the waiter untold, and this is
// red.
func TestAStepNobodyAllowedIsPutToAPerson(t *testing.T) {
	t.Parallel()
	nudged := 0
	r := &record{run: sandbox.PendingRun{WorkItem: &types.WorkItem{Backend: types.WorkWorklet,
		ID: "0190c6e4-0000-7000-8000-000000000001", Key: "ENG-7"}}}
	if got := asker(r, publish(), &nudged).Answer(t.Context(), nil, ""); got != "no: "+sayOfStep.put {
		t.Fatalf("the harness is told %q, want no, and that a person is asked", got)
	}
	if len(r.asks) != 1 || nudged != 1 {
		t.Fatalf("%d questions recorded, the waiter told %d times; want one of each", len(r.asks), nudged)
	}
	ask := r.asks[0]
	if ask.Question != "May swe run `npm publish`?" || ask.To != sandbox.AskToRequester {
		t.Errorf("the question is %q to %q", ask.Question, ask.To)
	}
	if p := ask.Prompt; p == nil || p.Kind != sandbox.PromptStep || p.Step != publish().Step {
		t.Errorf("the question decides the prompt %+v, want the step's", ask.Prompt)
	}
	var offered []string
	for _, o := range ask.Decision.Options {
		offered = append(offered, o.ID)
	}
	if !slices.Equal(offered, []string{sandbox.PromptOnce, sandbox.PromptEach, sandbox.PromptDeny}) ||
		ask.Decision.Recommended != "" {
		t.Errorf("it offers %v, recommending %q", offered, ask.Decision.Recommended)
	}
	if e := ask.Decision.Evidence; len(e) != 1 || e[0].Label != "ENG-7" {
		t.Errorf("it cites %+v, want the run's work item", e)
	}
	if r.took[0] != "t1 job-1 "+publish().Step+" toolu_1" {
		t.Errorf("the record was asked for %q", r.took[0])
	}
}

// A STEP A PERSON ALLOWED GOES THROUGH, and nobody is asked again.
//
// Mutation: ask before the record is read, and this is red.
func TestAStepAPersonAllowedGoesThrough(t *testing.T) {
	t.Parallel()
	nudged := 0
	r := &record{allowed: []string{publish().Step}}
	if got := asker(r, publish(), &nudged).Answer(t.Context(), nil, ""); got != "yes: Bash" {
		t.Errorf("the harness is told %q, want yes", got)
	}
	if len(r.asks) != 0 || nudged != 0 {
		t.Errorf("a step already allowed was asked about: %+v", r.asks)
	}
}

// A HARNESS THAT REVIEWS EACH STEP ITSELF TAKES UNREVIEWED ONLY WHAT A PERSON ALLOWED OR THE
// ENGINE DECIDES. Everything else is the review's, never let through and never refused here,
// and nobody is asked: a step nobody allowed, one whose record can't be read, one asked once
// the run is over, and what is no step at all.
//
// Mutations, each red: let a step through on a fault, or on the record's word for a plan; ask a
// person; leave the engine's own calls to the review.
func TestAStepIsTakenUnreviewedOnlyWhereSomebodyAllowedIt(t *testing.T) {
	t.Parallel()
	own := publish()
	own.Tool = "mcp__crewlet__work_comment"
	for name, c := range map[string]struct {
		asked   sandbox.PromptAsked
		readErr error
		record  record
		closed  string
		want    string
	}{
		"allowed by a person":  {asked: publish(), record: record{allowed: []string{publish().Step}}, want: "unreviewed"},
		"decided by Crewlet":   {asked: own, want: "unreviewed"},
		"allowed by nobody":    {asked: publish(), want: "reviewed"},
		"a prompt that is odd": {asked: publish(), readErr: errors.New("no JSON"), want: "reviewed"},
		"a record out of reach": {asked: publish(), record: record{allowed: []string{publish().Step},
			takeErr: errors.New("no broker")}, want: "reviewed"},
		"a run that is over": {asked: publish(), record: record{allowed: []string{publish().Step}}, closed: "it ended",
			want: "reviewed"},
		"a plan": {asked: planned(), record: record{allowed: []string{planned().Step}}, want: "reviewed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			nudged, r := 0, &c.record
			a := asker(r, c.asked, &nudged)
			a.Prompts = harness{asked: c.asked, err: c.readErr}
			a.Decides = func(tool string) bool { return tool == own.Tool }
			if got := a.Before(t.Context(), nil, c.closed); got != c.want {
				t.Errorf("the step is to be taken %q, want %q", got, c.want)
			}
			if len(r.asks) != 0 || nudged != 0 {
				t.Errorf("a person was asked: %+v", r.asks)
			}
		})
	}
}

// WHAT THE ENGINE DECIDES ITSELF IS NOT ASKED HERE, or one call is put to people twice. A
// PLAN IS ASKED WHATEVER IT IS CALLED BY: no engine decides one.
//
// Mutation: ask before the engine's own word is taken, or take it for a plan, and this is
// red.
func TestWhatTheEngineDecidesIsNotAskedTwice(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		asked sandbox.PromptAsked
		want  string
		asks  int
	}{
		"a step": {publish(), "yes: Bash", 0},
		"a plan": {planned(), "no: " + sayOfPlan.put, 1},
	} {
		nudged, r := 0, &record{}
		a := asker(r, c.asked, &nudged)
		a.Decides = func(name string) bool { return name == c.asked.Tool }
		if got := a.Answer(t.Context(), nil, ""); got != c.want || len(r.asks) != c.asks {
			t.Errorf("%s: the harness is told %q with %d asked, want %q with %d", name, got, len(r.asks), c.want, c.asks)
		}
	}
}

// NOTHING GOES THROUGH ON A FAULT, and the agent is told what is so: that nobody was
// asked where nobody was, and never that a person will answer.
//
// Mutation: answer yes on any one of them, or say of an unrecorded question that it was
// put, and this is red.
func TestNothingGoesThroughOnAFault(t *testing.T) {
	t.Parallel()
	down := errors.New("the store is down")
	for name, c := range map[string]struct {
		record record
		fault  func(*Asker)
		closed string
		want   string
	}{
		"the run was closed":            {closed: "This run was stopped.", want: "This run was stopped."},
		"the prompt was not read":       {fault: func(a *Asker) { a.Prompts = harness{err: down} }, want: sayUnread},
		"this node holds no record":     {fault: func(a *Asker) { a.Runs = nil }, want: sayOfStep.notAsked},
		"the step could not be taken":   {record: record{takeErr: down}, want: sayOfStep.notAsked},
		"the run could not be read":     {record: record{getErr: down}, want: sayOfStep.notAsked},
		"the run is gone":               {record: record{gone: true}, want: sayEnded},
		"the question was not recorded": {record: record{askErr: down}, want: sayOfStep.notAsked},
		"the run runs no more":          {record: record{outcome: sandbox.AskNotRunning}, want: sayEnded},
	} {
		t.Run(name, func(t *testing.T) {
			nudged := 0
			a := asker(&c.record, publish(), &nudged)
			if c.fault != nil {
				c.fault(&a)
			}
			if got := a.Answer(t.Context(), nil, c.closed); got != "no: "+c.want {
				t.Errorf("the harness is told %q, want no: %q", got, c.want)
			}
			if nudged != 0 {
				t.Error("the waiter was told of a question nobody recorded")
			}
		})
	}
}

// A RUN WAITS ON ONE QUESTION AT A TIME, one answer carrying it on: asked about while it
// waits, the same step is told it waits already, and another to come back to.
//
// Mutation: tell both alike, and the agent takes the person's one answer for both.
func TestARunWaitsOnOneQuestionAtATime(t *testing.T) {
	t.Parallel()
	waiting := func(step string) sandbox.PendingRun {
		return sandbox.PendingRun{HarnessPrompt: &sandbox.HarnessPrompt{Kind: sandbox.PromptStep, Step: step}}
	}
	for name, c := range map[string]struct {
		run  sandbox.PendingRun
		want string
	}{
		"the same step":         {waiting(publish().Step), sayOfStep.waitsAlready},
		"another step":          {waiting(planned().Step), sayOfStep.waitsOnAnother},
		"a question of its own": {sandbox.PendingRun{Question: "Which branch?"}, sayOfStep.waitsOnAnother},
	} {
		nudged := 0
		r := &record{run: c.run, outcome: sandbox.AskAlreadyAsked}
		if got := asker(r, publish(), &nudged).Answer(t.Context(), nil, ""); got != "no: "+c.want {
			t.Errorf("%s: the harness is told %q, want no: %q", name, got, c.want)
		}
	}
}

// THE QUESTION SAYS WHAT THE STEP DOES where one line can, and by its tool where that is
// too long, more than a line, or no code a line can hold. NO SECRET IS IN IT, for the
// question is on every surface a person reads.
//
// Mutation: put the raw words in the question, or skip a fallback, and this is red.
func TestTheQuestionSaysWhatTheStepDoes(t *testing.T) {
	t.Parallel()
	const key = "sk-ant-api03-" + "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"
	for name, c := range map[string]struct {
		act, on, tool, want string
	}{
		"a command":         {"run", " npm publish ", "Bash", "May swe run `npm publish`?"},
		"a script":          {"run", "cd app\nnpm publish", "Bash", "May swe use `Bash`?"},
		"a long command":    {"run", strings.Repeat("a", decision.MaxQuestion), "Bash", "May swe use `Bash`?"},
		"code in it":        {"run", "echo `date`", "Bash", "May swe use `Bash`?"},
		"a tool unknown":    {"", "", "mcp__linear__create_issue", "May swe use `mcp__linear__create_issue`?"},
		"a tool too long":   {"", "", strings.Repeat("t", decision.MaxQuestion), "May swe take the step below?"},
		"a tool of no name": {"", "", "a`b", "May swe take the step below?"},
	} {
		question, _ := Asker{Seat: "swe"}.wordStep(sandbox.PromptAsked{Kind: sandbox.PromptStep, Tool: c.tool,
			Act: c.act, On: c.on, Input: json.RawMessage(`{}`)})
		if question != c.want {
			t.Errorf("%s: a person is asked %q, want %q", name, question, c.want)
		}
	}
	question, beside := Asker{Seat: "swe"}.wordStep(sandbox.PromptAsked{Kind: sandbox.PromptStep, Tool: "Bash",
		Act: "run", On: "curl -H 'x-api-key: " + key + "' https://example.com",
		Input: json.RawMessage(`{"command":"curl -H 'x-api-key: ` + key + `' https://example.com"}`)})
	if strings.Contains(question+beside, key) || !strings.Contains(question, "https://example.com") {
		t.Errorf("a person is asked %q, beside %q", question, beside)
	}
}

// A PERSON READS THE STEP WHOLE, field by field and in the order it was written: a short
// value on its field's line, a script in a block nothing in it can close, anything but
// text as JSON. What is no object, or has more fields than one reads, is shown as it was
// called.
//
// Mutation: drop a field, sort them, or fence with three backticks whatever the text
// holds, and this is red.
func TestAPersonReadsTheStepWhole(t *testing.T) {
	t.Parallel()
	beside := func(tool, input string) string {
		_, beside := Asker{Seat: "swe"}.wordStep(sandbox.PromptAsked{Kind: sandbox.PromptStep, Tool: tool,
			Input: json.RawMessage(input)})
		return beside
	}
	got := beside("Bash", `{"command":"cat <<'E'\n`+"```"+`\nE","timeout":120000,"env":{"CI":"1"},"note":null}`)
	want := "This step is one a person allows first, so it has not been taken: swe's run waits for this answer." +
		"\n\n**Tool:** `Bash`" +
		"\n\n**command**\n\n````text\ncat <<'E'\n```\nE\n````" +
		"\n\n**timeout:** `120000`" +
		"\n\n**env:** `{\"CI\":\"1\"}`" +
		"\n\n**note:** `null`"
	if got != want {
		t.Errorf("a person reads\n%s\nwant\n%s", got, want)
	}
	if got := beside("Bash", `"npm publish"`); !strings.HasSuffix(got, "**Input:** `\"npm publish\"`") {
		t.Errorf("a step called with no object reads %q", got)
	}
	var many strings.Builder
	for i := range maxFields + 1 {
		many.WriteString(strings.Repeat(",", min(i, 1)) + `"f` + strings.Repeat("x", i) + `":1`)
	}
	if got := beside("Bash", "{"+many.String()+"}"); strings.Count(got, "**") != 4 || !strings.Contains(got, many.String()) {
		t.Errorf("a step of %d fields reads %q, want its JSON whole", maxFields+1, got)
	}
	if got := beside("Edit", `{"[a](https://example.com)":"x"}`); strings.Contains(got, "[a](https") {
		t.Errorf("a field's name is drawn as a link: %q", got)
	}
}

// A STEP TOO LONG TO SHOW IS CUT IN ITS LONG FIELDS ALONE, in their middle and marked, and
// what is left out never hides the short ones. WHATEVER THE STEP HOLDS, its question fits
// the record: one refused there would leave a run nobody can be asked about. A SECRET IS
// HIDDEN BEFORE THE CUT, which would leave a part of one that no pattern knows.
//
// Mutation: cut every field alike, drop the last bound, or cut before a secret is hidden,
// and this is red.
func TestALongStepIsCutInItsLongFieldsAlone(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("line of a file\n", 4000)
	field := func(v string) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	_, beside := Asker{Seat: "swe"}.wordStep(sandbox.PromptAsked{Kind: sandbox.PromptStep, Tool: "Edit",
		Input: json.RawMessage(`{"old_string":` + field("OLD\n"+long+"old end") + `,"new_string":` +
			field("NEW\n"+long+"new end") + `,"file_path":"/srv/app/main.go"}`)})
	for _, want := range []string{"OLD\n", "old end", "NEW\n", "new end", "left out here", "**file\\_path:** `/srv/app/main.go`"} {
		if !strings.Contains(beside, want) {
			t.Errorf("a person does not read %q of a long step", want)
		}
	}
	if strings.Count(beside, "left out here") != 2 {
		t.Errorf("%d fields were cut, want the two long ones", strings.Count(beside, "left out here"))
	}
	for name, value := range map[string]string{
		"a file":             long,
		"one line":           strings.Repeat("a", 1<<20),
		"backticks":          strings.Repeat("`", 1<<20),
		"secrets":            strings.Repeat("AKIAABCDEFGHIJKLMNOP,", 4000),
		"no ASCII":           strings.Repeat("世界", 1<<18),
		"not UTF-8 at a cut": strings.Repeat("é", 1<<16),
	} {
		for _, input := range []string{`{"command":` + field(value) + `}`, field(value),
			`{"a":` + field(value) + `,"b":` + field(value) + `,"c":` + field(value) + `}`} {
			nudged, r := 0, &record{}
			step := publish()
			step.On, step.Input = value, json.RawMessage(input)
			if got := asker(r, step, &nudged).Answer(t.Context(), nil, ""); got != "no: "+sayOfStep.put {
				t.Errorf("%s: nobody can be asked about the step: %.200s", name, got)
			} else if strings.Contains(r.asks[0].Context, "AKIA") {
				t.Errorf("%s: a person reads a part of a key the cut went through", name)
			}
		}
	}
}

// A PLAN IS APPROVED WHOLE OR NOT ASKED ABOUT: its own words stand beside the question,
// and one too long to show, or with none, goes back to its agent with what to do.
//
// Mutation: cut a long plan to fit, and a person approves what they were not shown.
func TestAPlanIsApprovedWholeOrNotAskedAbout(t *testing.T) {
	t.Parallel()
	nudged, r := 0, &record{}
	if got := asker(r, planned(), &nudged).Answer(t.Context(), nil, ""); got != "no: "+sayOfPlan.put {
		t.Fatalf("the harness is told %q, want no, and that a person is asked", got)
	}
	ask := r.asks[0]
	if ask.Question != "May swe carry out this plan: Move the queue to v2?" || ask.Context != planned().Plan ||
		ask.Prompt.Kind != sandbox.PromptPlan || ask.Decision.Options[0].ID != sandbox.PromptApprove {
		t.Errorf("a person is asked %+v", ask)
	}
	for name, c := range map[string]struct{ plan, asked, told string }{
		"no heading":     {plan: "Add the column.", asked: "May swe carry out this plan?"},
		"a long heading": {plan: "# " + strings.Repeat("h", decision.MaxQuestion), asked: "May swe carry out this plan?"},
		"a question":     {plan: "## Move it?\nyes", asked: "May swe carry out this plan: Move it?"},
		"empty":          {plan: " \n", told: "Your plan is empty"},
		"too long":       {plan: strings.Repeat("step\n", besideBytes), told: "a person is shown at most 15 KiB"},
	} {
		plan := planned()
		plan.Plan = c.plan
		nudged, r := 0, &record{}
		got := asker(r, plan, &nudged).Answer(t.Context(), nil, "")
		switch {
		case c.told != "" && (len(r.asks) != 0 || !strings.Contains(got, c.told) || !strings.Contains(got, "`ExitPlanMode`")):
			t.Errorf("%s: the harness is told %q with %d asked", name, got, len(r.asks))
		case c.told == "" && (len(r.asks) != 1 || r.asks[0].Question != c.asked):
			t.Errorf("%s: a person is asked %+v, want %q", name, r.asks, c.asked)
		}
	}
}

// THE ROOM GOES TO THE SHORT VALUES FIRST, and what they leave to the long ones evenly:
// no value is cut while another has room it does not use.
func TestTheRoomIsSharedShortestFirst(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		sizes []int
		room  int
		want  []int
	}{
		{[]int{10, 1000, 20, 1000}, 230, []int{10, 100, 20, 100}},
		{[]int{10, 20}, 100, []int{10, 20}},
		{[]int{50, 50}, 0, []int{0, 0}},
		{nil, 10, []int{}},
	} {
		if got := shares(c.sizes, c.room); !slices.Equal(got, c.want) {
			t.Errorf("shares(%v, %d) = %v, want %v", c.sizes, c.room, got, c.want)
		}
	}
}
