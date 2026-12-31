package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/iam"
)

// steppedOn is a run whose harness asks about the step step.
func steppedOn(step string) PendingRun {
	return PendingRun{TurnID: "t1", LaunchID: "job-1", AgentHandle: "swe", Question: "May swe run `npm publish`?",
		QuestionContext: "**command:** `npm publish`",
		Decision:        PromptDecision(PromptStep, "May swe run `npm publish`?", nil),
		HarnessPrompt:   &HarnessPrompt{Kind: PromptStep, Step: step, Job: "job-1"}}
}

// AN ANSWER LEAVES THE RUN WHAT ITS PERSON SAID AND NOTHING MORE. Words alone leave the
// step once: the agent reads them, and held to the options a run told "yes, go ahead"
// would put the same question again. No other answer leaves a step: a plan's has none to
// take, and neither the seat's own withdrawal, a reply the run was never given, nor an
// option this build does not know is a person's yes.
//
// Mutation: leave the step at any choice, or at the seat's own answer, and this is red.
func TestAnAnswerLeavesWhatItsPersonSaid(t *testing.T) {
	t.Parallel()
	step, plan, own := steppedOn(StepID("Bash", nil)), steppedOn(StepID("Plan", nil)), PendingRun{TurnID: "t1"}
	plan.HarnessPrompt.Kind = PromptPlan
	for name, c := range map[string]struct {
		run   PendingRun
		words AnswerWords
		want  StepLeave
	}{
		"allow once":           {step, AnswerWords{Choice: PromptOnce}, StepLeaveOnce},
		"allow in this run":    {step, AnswerWords{Choice: PromptEach}, StepLeaveEach},
		"words alone":          {step, AnswerWords{Text: "yes, go ahead"}, StepLeaveOnce},
		"words with a choice":  {step, AnswerWords{Choice: PromptEach, Text: "but tag it"}, StepLeaveEach},
		"deny":                 {step, AnswerWords{Choice: PromptDeny}, ""},
		"an unknown option":    {step, AnswerWords{Choice: "forever"}, ""},
		"withdrawn":            {step, AnswerWords{Text: "no need", By: "swe", ByKind: string(iam.ActorAgent)}, ""},
		"a reply never given":  {step, AnswerWords{Refusal: &AnswerRefusal{Bytes: 1, MaxBytes: 1}}, ""},
		"a plan approved":      {plan, AnswerWords{Choice: PromptApprove}, ""},
		"a plan in words":      {plan, AnswerWords{Text: "looks good"}, ""},
		"the run's own ask":    {own, AnswerWords{Choice: PromptOnce}, ""},
		"another agent's name": {step, AnswerWords{Choice: PromptOnce, By: "qa", ByKind: string(iam.ActorAgent)}, StepLeaveOnce},
	} {
		if got := leaveOf(c.run, c.words); got != c.want {
			t.Errorf("%s: leaveOf = %q, want %q", name, got, c.want)
		}
	}
}

// A PROMPT IS HELD TO ITS SHAPE where it is recorded: a kind this build knows, a step an
// answer can decide, options to choose from, and no other question on the same ask. ITS
// DECISION RECOMMENDS NOTHING, for the engine asks for the harness and has no view.
//
// Mutation: drop any one check, or hold the decision to a recommendation, and this is red.
func TestAPromptIsHeldToItsShape(t *testing.T) {
	t.Parallel()
	asked := func(change func(*Ask)) error {
		const question = "May swe run `npm publish`?"
		ask := Ask{Question: question, To: AskToRequester, Decision: PromptDecision(PromptStep, question, nil),
			Prompt: &HarnessPrompt{Kind: PromptStep, Step: StepID("Bash", nil)}}
		change(&ask)
		return ask.Validate()
	}
	for _, kind := range []PromptKind{PromptStep, PromptPlan} {
		if err := asked(func(a *Ask) {
			a.Decision, a.Prompt.Kind = PromptDecision(kind, a.Question, nil), kind
		}); err != nil {
			t.Errorf("the prompt of a %s was refused: %v", kind, err)
		}
	}
	for want, change := range map[string]func(*Ask){
		"is of the kind":        func(a *Ask) { a.Prompt.Kind = "wish" },
		"names no step":         func(a *Ask) { a.Prompt.Step = "" },
		"options is empty":      func(a *Ask) { a.Decision = nil },
		"also another question": func(a *Ask) { a.Wait = &RunWait{Turn: "t2", Seat: "qa"} },
		"prompt is a prompt":    func(a *Ask) { a.Branch = "wip/swe" },
	} {
		if err := asked(change); !errors.Is(err, decision.ErrInvalid) || !strings.Contains(err.Error(), want) {
			t.Errorf("Validate = %v, want a refusal saying %q", err, want)
		}
	}
}

// PAST ITS BOUND A ROW DROPS A STEP ALREADY TAKEN FIRST, then the oldest: a leave used up
// is worth nothing but to the call that used it, and one still open is an answer a person
// gave. The step answered for again takes its own place, never a second.
//
// Mutation: drop the oldest whatever it is, or keep a step twice, and this is red.
func TestThePastStepsOfARowAreDroppedTakenFirst(t *testing.T) {
	t.Parallel()
	var run PendingRun
	for i := range MaxAllowedSteps {
		run.allow(fmt.Sprintf("step-%d", i), StepLeaveOnce)
	}
	run.allow("step-3", StepLeaveEach)
	if len(run.AllowedSteps) != MaxAllowedSteps {
		t.Fatalf("a step answered for again made %d steps of %d", len(run.AllowedSteps), MaxAllowedSteps)
	}
	run.AllowedSteps[4].Taken = true
	taken := run.AllowedSteps[4].Step
	run.allow("newer", StepLeaveOnce)
	run.allow("newest", StepLeaveOnce)
	var held []string
	for _, a := range run.AllowedSteps {
		held = append(held, a.Step)
	}
	all := strings.Join(held, " ")
	if len(held) != MaxAllowedSteps || strings.Contains(all, taken) || strings.Contains(all, "step-0") ||
		!strings.HasSuffix(all, "newer newest") || !strings.Contains(all, "step-1") {
		t.Errorf("the row holds %q, want the taken %s and then the oldest dropped", all, taken)
	}
	run.disallow("newest")
	if got := run.AllowedSteps[len(run.AllowedSteps)-1].Step; got != "newer" {
		t.Errorf("taking the newest back leaves %q last", got)
	}
}

// A PROMPT OF ANOTHER JOB'S IS READ AS NONE: a build that does not know the section
// carries it through its relaunch, and an answer to the next job's own question must not
// decide a step that job never asked about. WHAT A LATER BUILD ADDS to either section
// rides every write of this one.
//
// Mutation: leave the prompt out of forgetOtherJobs, or decode a section without its
// extra, and this is red.
func TestAnotherJobsPromptIsReadAsNone(t *testing.T) {
	t.Parallel()
	row := steppedOn(StepID("Bash", nil))
	row.AllowedSteps = []AllowedStep{{Step: row.HarnessPrompt.Step, Taken: true, Call: "toolu_1"}}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	later := strings.Replace(string(raw), `"kind":"step"`, `"kind":"step","later":{"a":1}`, 1)
	later = strings.Replace(later, `"call":"toolu_1"`, `"call":"toolu_1","until":"noon"`, 1)
	read, err := decodeRun(coord.Record{Key: "t1", Value: []byte(later)})
	if err != nil {
		t.Fatalf("decoding the row: %v", err)
	}
	if read.HarnessPrompt == nil || read.HarnessPrompt.Step != row.HarnessPrompt.Step {
		t.Fatalf("its own job's prompt was read as %+v", read.HarnessPrompt)
	}
	written, err := json.Marshal(read)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"later":{"a":1}`, `"until":"noon"`} {
		if !strings.Contains(string(written), want) {
			t.Errorf("a later build's %s is gone from the row this build wrote", want)
		}
	}
	moved, err := decodeRun(coord.Record{Key: "t1",
		Value: []byte(strings.Replace(string(raw), `"launch_id":"job-1"`, `"launch_id":"job-2"`, 1))})
	if err != nil {
		t.Fatalf("decoding the row: %v", err)
	}
	if moved.LaunchID != "job-2" {
		t.Fatalf("the premise: the row runs job-2, not %q", moved.LaunchID)
	}
	if moved.HarnessPrompt != nil {
		t.Errorf("job-2 reads the prompt of job-1: %+v", moved.HarnessPrompt)
	}
	if len(moved.AllowedSteps) != 1 {
		t.Errorf("job-2 reads %d of the turn's allowed steps, want 1", len(moved.AllowedSteps))
	}
}

// THE RUN IS TOLD WHICH PROMPT WAS ANSWERED, how, and what the person was shown of it,
// whether the answer reached it or was too large to; its own question is no prompt.
//
// Mutation: leave the prompt off a refused reply, and the run is told to ask with a tool
// whose answer lets nothing through.
func TestAnAnsweredPromptIsToldAsOne(t *testing.T) {
	t.Parallel()
	run := steppedOn(StepID("Bash", nil))
	for name, c := range map[string]struct {
		words  AnswerWords
		choice string
	}{
		"chosen":  {AnswerWords{Choice: PromptEach}, PromptEach},
		"words":   {AnswerWords{Text: "go ahead"}, ""},
		"refused": {AnswerWords{Refusal: &AnswerRefusal{Bytes: 1, MaxBytes: 1}}, ""},
	} {
		got := askedRun(run, c.words).Prompt
		if got == nil || got.Kind != PromptStep || got.Choice != c.choice || got.Shown != run.QuestionContext {
			t.Errorf("%s: the run is told of the prompt %+v", name, got)
		}
	}
	run.HarnessPrompt = nil
	if got := askedRun(run, AnswerWords{Text: "go ahead"}).Prompt; got != nil {
		t.Errorf("the run's own question is told as the prompt %+v", got)
	}
}

// WHAT SOMEBODY CHOOSES OF AN APPROVAL STANDS APART FROM WHAT THEY SAY, for a held call as for a step or a plan of
// a run's harness: a click decides what was put to them and is no word of theirs. Of a question the run asked
// itself, with a tool of ours or its harness's own, the choice is what they answered.
//
// Mutation: join the two of an approval, take an answer in words alone for a choice, or keep the choice apart in
// a question of the run's own.
func TestAChoiceOfAnApprovalStandsApartFromWhatTheySay(t *testing.T) {
	t.Parallel()
	const note = "But not on a Friday."
	asks := func(d *decision.Decision, held *HeldCall, prompt *HarnessPrompt) PendingRun {
		return PendingRun{TurnID: "t1", Question: d.Question, Decision: d, HeldCall: held, HarnessPrompt: prompt}
	}
	step, plan := steppedOn(StepID("Bash", nil)), asks(PromptDecision(PromptPlan, "Is this the plan?", nil), nil, &HarnessPrompt{Kind: PromptPlan})
	held := asks(HeldDecision("May swe call vendor_post?", nil), &HeldCall{ID: "held-1", Tool: "vendor_post"}, nil)
	own := &decision.Decision{Question: "Which one?", Options: []decision.Option{{ID: "red", Label: "The red one"}, {ID: "blue", Label: "The blue one"}}}
	for name, c := range map[string]struct {
		run         PendingRun
		words       AnswerWords
		chosen, own string
	}{
		"a held call denied":              {held, AnswerWords{Choice: HeldDeny}, "Chosen option: Deny (`deny`).", ""},
		"allowed":                         {held, AnswerWords{Choice: HeldOnce}, "Chosen option: Allow once (`once`).", ""},
		"allowed for good, with a note":   {held, AnswerWords{Choice: HeldAlways, Text: " " + note}, "Chosen option: Always allow (`always`).", note},
		"a step allowed":                  {step, AnswerWords{Choice: PromptOnce}, "Chosen option: Allow once (`once`).", ""},
		"a step denied, with a note":      {step, AnswerWords{Choice: PromptDeny, Text: note}, "Chosen option: Deny (`deny`).", note},
		"a step answered in words alone":  {step, AnswerWords{Text: note}, "", note},
		"a plan approved":                 {plan, AnswerWords{Choice: PromptApprove}, "Chosen option: Approve the plan (`approve`).", ""},
		"a question of the run's own":     {asks(own, nil, nil), AnswerWords{Choice: "red"}, "", "Chosen option: The red one (`red`)."},
		"one its harness asks, and words": {asks(own, nil, &HarnessPrompt{Kind: PromptQuestions}), AnswerWords{Choice: "red", Text: note}, "", "Chosen option: The red one\n\n" + note},
	} {
		if asked := askedRun(c.run, c.words); asked.Chosen != c.chosen || asked.Answer != c.own {
			t.Errorf("%s: the run is told the choice %q and the words %q, want %q and %q", name, asked.Chosen, asked.Answer, c.chosen, c.own)
		}
	}
}

// A STEP IS NAMED BY ITS TOOL AND ITS INPUT, each kept apart from the other: two that
// differ in either are two steps, however their words run together.
//
// Mutation: hash the two joined with no length, and the pair that runs together is one.
func TestAStepIsNamedByItsToolAndInput(t *testing.T) {
	t.Parallel()
	seen := map[string]string{}
	for _, s := range [][2]string{{"Bash", "x"}, {"Bash", "y"}, {"Bas", "hx"}, {"Bash:", "x"}, {"Bash\nx", ""}, {"", "Bash\nx"}} {
		id := StepID(s[0], []byte(s[1]))
		if len(id) != stepIDBytes {
			t.Errorf("StepID(%q, %q) is %d bytes, want %d", s[0], s[1], len(id), stepIDBytes)
		}
		if other, dup := seen[id]; dup {
			t.Errorf("%q and %q are one step", s, other)
		}
		seen[id] = fmt.Sprintf("%q", s)
	}
	if _, same := seen[StepID("Bash", []byte("x"))]; !same {
		t.Error("one step has two names")
	}
}
