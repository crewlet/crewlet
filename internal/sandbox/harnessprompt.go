package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/redact"
)

// A RUN'S HARNESS ASKS A PERSON ITSELF: before a step its permission rules hold
// for one, to have a plan the run wrote approved, and with its own question tool,
// where its agent has questions of its own. In a box nobody is at its
// terminal, so a harness that hands its prompts to a tool ([Prompter]) hands
// them to the run's bridge, and the engine puts each to a person as the job's
// question ([Ask.Prompt]): the run parks on it as on one it asked itself, and
// the answer is its next prompt.
//
// THE RUN TAKES THE STEP AGAIN, never the engine. The answer lets the step
// through ([PendingRun.AllowedSteps]), its harness asks about it once more, and
// is told yes ([PendingStore.TakeStep]).

// Prompter is the optional word of a runner whose harness hands a prompt it would
// put to the person at its terminal to a tool of the run's bridge instead. A
// runner without it, or with none, has no prompts or answers them itself.
// EXPORTED so a runner asserts it implements it.
type Prompter interface {
	// Prompts reads and answers its harness's prompts, nil for a harness that
	// hands none over.
	Prompts() Prompts
}

// Prompts reads what a harness hands over when it would ask the person at its
// terminal, and writes the answers it takes. The runner's, for both shapes are its
// harness's own.
type Prompts interface {
	// Read reads the arguments the harness called the prompt tool with.
	Read(args json.RawMessage) (PromptAsked, error)
	// Allow is the answer that lets the harness go on with what asked was about.
	Allow(asked PromptAsked) string
	// Deny is the answer that does not, why being what its agent is told.
	Deny(why string) string
	// Before is the answer to a harness that asks of a step before its own review of it,
	// read as a prompt is: may takes the step unreviewed, and otherwise the review
	// decides.
	Before(may bool) string
}

// PromptAsked is a prompt as its harness handed it over ([Prompts.Read]).
type PromptAsked struct {
	Kind PromptKind

	// Step names what is asked about ([StepID]), and Call is the id the harness gave
	// the call that asks, "" for none.
	Step, Call string

	// Tool is the tool the step calls, by the name its agent calls it by, and Input
	// what it was called with, as the harness wrote it.
	Tool  string
	Input json.RawMessage

	// Act and On say the step in a few words, for "May swe <Act> <On>?": a verb, and
	// what its tool acts on, a command, a file or an address. Both are "" for a tool the
	// runner has no such words for.
	Act, On string

	// Plan is the plan put to a person, in Markdown, "" for any other prompt.
	Plan string

	// Questions are what the agent asks a person through its harness, nil for any
	// other prompt, and Previews what it shows beside their options.
	Questions []decision.Question
	Previews  []OptionPreview
}

// OptionPreview is what an agent shows beside an option of one of its questions, a
// mock-up or a snippet: Question and Option are their places in
// [PromptAsked.Questions], and Shows its text, as its harness would draw it.
type OptionPreview struct {
	Question, Option int
	Shows            string
}

// PromptWiring is where a run's harness hands its prompts ([RunRequest.Prompts]):
// Tool, a tool of the MCP server the run's tool bridge is, listed for the harness and
// never offered its model; and Before, one listed to nobody, which a harness that reviews
// each step itself asks of a step first ([RunRequest.AutoMode]).
type PromptWiring struct{ Server, Tool, Before string }

// Set reports whether the wiring names a tool.
func (w PromptWiring) Set() bool { return w.Server != "" && w.Tool != "" }

// PromptKind is what the answer to a harness's prompt decides.
type PromptKind string

const (
	// PromptStep is a step of the run's, a command or a call of a tool.
	PromptStep PromptKind = "step"
	// PromptPlan is a plan the run wrote and has not begun on.
	PromptPlan PromptKind = "plan"
	// PromptQuestions is what the run's agent asks with its harness's own question
	// tool, one question or several. NOTHING OF THE RUN'S WAITS ON IT but the agent, so
	// the answer is told as any to a question the run asked ([answeredPrompt]).
	PromptQuestions PromptKind = "questions"
)

// Valid reports whether k is a kind this build knows.
func (k PromptKind) Valid() bool {
	return k == PromptStep || k == PromptPlan || k == PromptQuestions
}

// The answers a harness's prompt offers, each a [decision.Option] id
// ([PromptDecision]). A person may also answer in words, as any question.
const (
	// PromptOnce lets the run take the step once.
	PromptOnce = "once"
	// PromptEach lets it take the step each time in this run.
	PromptEach = "each"
	// PromptDeny is a step not to take.
	PromptDeny = "deny"
	// PromptApprove is a plan to carry out, and PromptDecline one not to.
	PromptApprove = "approve"
	PromptDecline = "decline"
)

// HarnessPrompt is a prompt of a run's harness, on the row beside the question
// that puts it to a person ([PendingRun.HarnessPrompt]).
//
// A SECTION WITH AN EXTRA OF ITS OWN (wirekeys.go).
type HarnessPrompt struct {
	Kind PromptKind `json:"kind"`

	// Step names what was asked about ([StepID]): asked about again, it is the
	// same one.
	Step string `json:"step"`

	// Job is the job whose harness asked, written by the ask's write whatever
	// the ask carried, for the reason [CallWait.Job] is.
	Job string `json:"job"`

	// Extra is every key of the section this build does not know: see
	// [RunSteer.Extra].
	Extra map[string]json.RawMessage `json:"-"`
}

// AsksApproval reports whether run's question asks a person to let something of the
// run's go on, a held call, a step or a plan, in the engine's words; false for one the
// run asks in its own.
func (r PendingRun) AsksApproval() bool {
	return r.HeldCall != nil || (r.HarnessPrompt != nil && r.HarnessPrompt.Kind != PromptQuestions)
}

// StepID names a step by what it does: the tool, and its input as the runner
// that read the prompt holds it to be the same step ([Prompter]).
func StepID(tool string, input []byte) string {
	sum := sha256.New()
	fmt.Fprintf(sum, "%d:%s\n", len(tool), tool)
	sum.Write(input)
	return base64.RawURLEncoding.EncodeToString(sum.Sum(nil))
}

// stepIDBytes is a [StepID]'s length: a SHA-256 in base64 without padding.
var stepIDBytes = base64.RawURLEncoding.EncodedLen(sha256.Size)

// validate is every fault of p on an ask that carries d, or several questions.
func (p HarnessPrompt) validate(d *decision.Decision, several []decision.Question) []error {
	var found []error
	if !p.Kind.Valid() {
		found = append(found, fieldRefusal("prompt", fmt.Sprintf("is of the kind %q, which is none a harness's "+
			"prompt has", p.Kind)))
	}
	if len(p.Step) != stepIDBytes {
		found = append(found, fieldRefusal("prompt", "names no step its answer would decide"))
	}
	switch {
	case d == nil && several == nil:
		found = append(found, fieldRefusal("options", "is empty, and a prompt is answered by choosing one"))
	case d != nil && several != nil:
		found = append(found, fieldRefusal("questions", "is set beside one question's own options"))
	case several != nil && p.Kind != PromptQuestions:
		found = append(found, fieldRefusal("questions", "is set on a prompt that asks one"))
	case several != nil:
		if err := decision.ValidateQuestionsAt("", several); err != nil {
			found = append(found, err)
		}
	}
	return found
}

// PromptDecision is the decision a harness's prompt of kind is asked as. No
// recommendation, since the engine asks for the harness and has no view.
func PromptDecision(kind PromptKind, question string, evidence []decision.Evidence) *decision.Decision {
	d := &decision.Decision{Question: question, Evidence: evidence, Role: decision.RoleApprover}
	if kind == PromptPlan {
		d.Options = []decision.Option{
			{ID: PromptApprove, Label: "Approve the plan", Detail: "The agent carries it out."},
			{ID: PromptDecline, Label: "Decline", Detail: "The agent does not carry it out. To ask for changes " +
				"instead, answer in words."},
		}
		return d
	}
	d.Options = []decision.Option{
		{ID: PromptOnce, Label: "Allow once", Detail: "The agent does it, and asks again next time."},
		{ID: PromptEach, Label: "Allow in this run", Detail: "The agent does it, and does not ask about it " +
			"again in this run."},
		{ID: PromptDeny, Label: "Deny", Detail: "The agent goes on without it."},
	}
	return d
}

// StepLeave is what an answer lets a run do of the step its harness asked about.
type StepLeave string

const (
	// StepLeaveOnce lets it take the step once.
	StepLeaveOnce StepLeave = "once"
	// StepLeaveEach lets it take the step each time, in this run.
	StepLeaveEach StepLeave = "each"
)

// Valid reports whether l is a leave this build knows; "" is none.
func (l StepLeave) Valid() bool { return l == StepLeaveOnce || l == StepLeaveEach }

// leaveOf is what words let run take of the step its question asks about, "" for
// none: the option chosen, and for an answer in words alone, once. THE AGENT
// READS THE WORDS, as it reads any answer to a question of its own, and takes the
// step only where they let it: held to the options alone, a run told "yes, go
// ahead" would put the same question again. A plan has no step to take, and
// neither a reply the run was not given nor the seat's own withdrawal lets it
// take one.
func leaveOf(run PendingRun, words AnswerWords) StepLeave {
	p := run.HarnessPrompt
	if p == nil || p.Kind != PromptStep || words.Refusal != nil || WithdrawnBy(run, words.By, words.ByKind) {
		return ""
	}
	switch words.Choice {
	case PromptOnce, "":
		return StepLeaveOnce
	case PromptEach:
		return StepLeaveEach
	}
	return ""
}

// AllowedStep is a step a person let the run take at a prompt of its harness's
// ([PendingRun.AllowedSteps]).
//
// A SECTION WITH AN EXTRA OF ITS OWN (wirekeys.go).
type AllowedStep struct {
	// Step names it ([StepID]).
	Step string `json:"step"`

	// Each lets it be taken each time in this run; once otherwise, Taken then
	// saying it was.
	Each  bool `json:"each,omitempty"`
	Taken bool `json:"taken,omitempty"`

	// Call is the id the harness gave the call a step allowed once was taken
	// by, "" where it gave none the log keeps ([ValidCallID]): that call asked
	// about again, its first answer lost, is let through as it was.
	Call string `json:"call,omitempty"`

	// Extra is every key of the section this build does not know: see
	// [RunSteer.Extra].
	Extra map[string]json.RawMessage `json:"-"`
}

// MaxAllowedSteps bounds the steps a row holds a person's leave for. EIGHT, a
// judgment: each is an answer somebody gave in this run, and one dropped past it
// is asked about again.
const MaxAllowedSteps = 8

// allow records on the row that a person let step be taken, replacing what it
// held of it. Past [MaxAllowedSteps] a step already taken goes first, then the
// oldest.
func (r *PendingRun) allow(step string, leave StepLeave) {
	kept := slices.DeleteFunc(slices.Clone(r.AllowedSteps), func(a AllowedStep) bool { return a.Step == step })
	if len(kept) >= MaxAllowedSteps {
		oldest := max(slices.IndexFunc(kept, func(a AllowedStep) bool { return a.Taken }), 0)
		kept = slices.Delete(kept, oldest, oldest+1)
	}
	kept = append(kept, AllowedStep{Step: step, Each: leave == StepLeaveEach})
	r.AllowedSteps = kept
}

// disallow takes back what the row holds of step: the answer that let it be
// taken was let go of.
func (r *PendingRun) disallow(step string) {
	kept := slices.DeleteFunc(slices.Clone(r.AllowedSteps), func(a AllowedStep) bool { return a.Step == step })
	r.AllowedSteps = nil
	if len(kept) > 0 {
		r.AllowedSteps = kept
	}
}

// TakeStep reports whether a person let job launch take step. See the contract
// on [PendingStore].
func (s *CoordStore) TakeStep(ctx context.Context, turnID, launch, step, call string) (bool, error) {
	if launch == "" {
		return false, nil
	}
	call = keptCallID(call)
	// standing is a leave no write uses up. An ending decided under the write refuses
	// it before this is asked again, so only took says a once-allowed step was taken.
	standing := false
	_, took, err := s.mutate(ctx, turnID, func(run *PendingRun) bool {
		standing = false
		if run.LaunchID != launch || (run.Status != StatusLaunching && run.Status != StatusRunning) {
			return false
		}
		at := slices.IndexFunc(run.AllowedSteps, func(a AllowedStep) bool { return a.Step == step })
		if at < 0 {
			return false
		}
		held := run.AllowedSteps[at]
		if held.Each || held.Taken {
			standing = held.Each || (call != "" && held.Call == call)
			return false
		}
		held.Taken, held.Call = true, call
		run.AllowedSteps = slices.Clone(run.AllowedSteps)
		run.AllowedSteps[at] = held
		return true
	})
	return took || standing, err
}

// AnsweredPrompt is the harness's prompt an answer was given to, as the run
// that asked is told it ([AskedRun.Prompt]).
type AnsweredPrompt struct {
	Kind PromptKind
	// Choice is the option chosen, "" for an answer in words alone.
	Choice string
	// Shown is what the person read beside the question, in Markdown: the step's
	// input or the plan, which a run that does not remember asking goes by.
	Shown string
}

// answeredPrompt is the prompt run's question was, answered with choice, nil for a
// question the run asked itself, with its harness's own tool or with ours.
func answeredPrompt(run PendingRun, choice string) *AnsweredPrompt {
	p := run.HarnessPrompt
	if p == nil || p.Kind == PromptQuestions {
		return nil
	}
	return &AnsweredPrompt{Kind: p.Kind, Choice: choice, Shown: redact.Secrets(run.QuestionContext)}
}

// MarshalJSON writes the prompt with the keys a later build added to it.
func (p HarnessPrompt) MarshalJSON() ([]byte, error) {
	type plain HarnessPrompt
	return marshalCarrying(plain(p), wireKeys(reflect.TypeFor[HarnessPrompt]()), p.Extra)
}

// UnmarshalJSON reads the prompt and keeps the keys this build does not know.
func (p *HarnessPrompt) UnmarshalJSON(raw []byte) error {
	type plain HarnessPrompt
	var read plain
	extra, err := unmarshalCarrying(raw, &read, wireKeys(reflect.TypeFor[HarnessPrompt]()))
	if err != nil {
		return err
	}
	read.Extra = extra
	*p = HarnessPrompt(read)
	return nil
}

// MarshalJSON writes the step with the keys a later build added to it.
func (a AllowedStep) MarshalJSON() ([]byte, error) {
	type plain AllowedStep
	return marshalCarrying(plain(a), wireKeys(reflect.TypeFor[AllowedStep]()), a.Extra)
}

// UnmarshalJSON reads the step and keeps the keys this build does not know.
func (a *AllowedStep) UnmarshalJSON(raw []byte) error {
	type plain AllowedStep
	var read plain
	extra, err := unmarshalCarrying(raw, &read, wireKeys(reflect.TypeFor[AllowedStep]()))
	if err != nil {
		return err
	}
	read.Extra = extra
	*a = AllowedStep(read)
	return nil
}
