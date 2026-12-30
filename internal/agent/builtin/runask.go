package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/toolname"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/words"
	"github.com/crewlet/crewlet/internal/worklet"
)

// AskAndWaitTool is the tool's wire name, declared at [toolname.AskAndWait]:
// no authority row names the run's own ending, so the walk holding every tool
// name to one declaration reads it there. The run record's call-log bound
// ([sandbox.AskAndWaitTool]) and the bridge's nudge ([sandbox.EndsRun]) read
// the same constant.
const AskAndWaitTool = toolname.AskAndWait

// RunAskDesk is the run record an executor asks through: the write recording
// its question on the job's row ([sandbox.PendingStore.RecordAsk]) and the
// read of that row ([sandbox.PendingStore.Get]) a submission is held to
// ([AskAndWait.Gate]), handed over through the engine's sandbox runtime.
type RunAskDesk interface {
	RecordAsk(ctx context.Context, turnID, launch string, ask sandbox.Ask) (sandbox.AskOutcome, error)
	Get(ctx context.Context, turnID string) (sandbox.PendingRun, bool, error)
}

// RunAskDeps are ask_and_wait's dependencies.
type RunAskDeps struct {
	// Desk records the ask. Required: [NewAskAndWait] builds no tool
	// without one.
	Desk RunAskDesk

	// Work and Pages check an ask's evidence as a work item's decision is
	// checked ([worklet.ValidateDecision]): a task resolves to its id, a page
	// must exist. Either nil refuses evidence of its kind and tells the run to
	// cite a url: a company without Worklet or Doclet.
	Work  WorkDeps
	Pages PageReader
}

// NewAskAndWait is the tool a seat's executor run asks a person through and
// parks on, or nil without a desk. A headless run cannot wait inside its
// harness, so the ask is recorded on the job's row, the launch ends, and the
// answer resumes the same executor. A tool rather than a shell argument, so
// the ask is validated whole before anything is written (ADR-0059) and its
// options are a structure, not a paragraph. Offered only on the run's
// surface, beside `submit_work`: no other phase has a run to park; a question
// that only shapes what comes next is asked with the run's other tools
// ([AskAndWait.DescriptionAmong]). The choice is a [decision.Decision], read
// with [choiceProperties] and checked as a work item's is (ADR-0068), always
// with a recommended option (ADR-0100), since a person can still answer in
// words. No `inform`: the answer resumes the run itself.
func NewAskAndWait(deps RunAskDeps) *AskAndWait {
	if deps.Desk == nil {
		return nil
	}
	return &AskAndWait{deps: deps}
}

// AskAndWait is the `ask_and_wait` tool ([NewAskAndWait]).
type AskAndWait struct{ deps RunAskDeps }

var (
	_ tools.SeatCallable   = (*AskAndWait)(nil)
	_ tools.DescribedAmong = (*AskAndWait)(nil)
)

// Name is the tool's wire name, [AskAndWaitTool].
func (t *AskAndWait) Name() string { return AskAndWaitTool }

// Description is what the run is told the tool is for and when to use it,
// offered nothing beside it ([AskAndWait.DescriptionAmong]).
func (t *AskAndWait) Description() string { return t.DescriptionAmong(nil) }

// DescriptionAmong is [AskAndWait.Description] for a run offered the tools
// named in offered: a question it can go on without goes on the work item
// where it holds the comment tool, which a run of a company on another tracker
// or none does not, and in a message otherwise, at no place a turn a schedule
// woke lacks; and work still running holds the run open, by its agent's choice
// or by default, where it holds finish_run, as only a run whose box asks does
// (ADR-0213).
func (t *AskAndWait) DescriptionAmong(offered []string) string {
	instead := "goes in a message"
	if slices.Contains(offered, CommentOnWorkTool) {
		instead = "goes on the work item with `" + CommentOnWorkTool + "` and `ask`"
	}
	running := "Any sub-agent or shell still running then is stopped."
	if slices.Contains(offered, FinishRunTool) {
		running = "Work still running then may hold the run open, as `" + FinishRunTool + "` says."
	}
	return "Ask a person a question you cannot go on without, and park this run until they answer. One that only " +
		"shapes what comes next " + instead + ", and you finish as usual. First commit and push your work in " +
		"progress. Once it is recorded, end your turn: their answer is your next prompt. " + running
}

// pushedBranchParam is the branch a run that parks has pushed its work to, which
// is where it goes on from if its machine is gone by then.
func pushedBranchParam() map[string]any {
	return map[string]any{"type": "string", "description": "The branch you pushed it to, exactly: a fresh machine " +
		"goes on from there. Leave it out only if you pushed nothing."}
}

// Parameters is the ask's schema: the question, its context and the choice.
func (t *AskAndWait) Parameters() map[string]any {
	properties := choiceProperties()
	properties["question"] = map[string]any{
		"type": "string",
		"description": fmt.Sprintf("One self-contained sentence of at most %d bytes: the title they read first.",
			decision.MaxQuestion),
	}
	properties["context"] = map[string]any{
		"type": "string",
		"description": fmt.Sprintf("What they need to answer well, in Markdown: what you found, what is at stake, "+
			"where your work stands. Link what you cite, and leave the options to `options`. At most %d KiB.",
			sandbox.MaxAskContextBytes>>10),
	}
	properties["to"] = map[string]any{
		"type": "string",
		"description": fmt.Sprintf("`%s` (who asked for this work), `%s` (a design or technical decision), `%s`, "+
			"or a teammate's handle.", sandbox.AskToRequester, sandbox.AskToTeam, sandbox.AskToManager),
	}
	properties["branch"] = pushedBranchParam()
	return map[string]any{
		"type":       "object",
		"properties": properties,
		"required":   []any{"question", "to", "options", "recommended", "rationale", "role"},
	}
}

// askArgs is the arguments as the tool reads them. Unknown keys are refused
// by name ([readAsk]): a misspelled `recommendation` would otherwise read as
// an ask with no recommendation, and be refused for the wrong reason.
type askArgs struct {
	Question    string              `json:"question"`
	Context     string              `json:"context"`
	To          string              `json:"to"`
	Branch      string              `json:"branch"`
	Options     []decision.Option   `json:"options"`
	Recommended string              `json:"recommended"`
	Rationale   string              `json:"rationale"`
	Evidence    []decision.Evidence `json:"evidence"`
	Role        decision.Role       `json:"role"`
}

// Call is [AskAndWait.CallForTurn] with no turn, which no run makes.
func (t *AskAndWait) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

// CallForTurn records the ask a run's job makes over its bridge, or refuses
// it with every fault at once.
func (t *AskAndWait) CallForTurn(ctx context.Context, turn *turnctx.Turn,
	args map[string]any) (tools.Result, error) {

	if refusal := nobodyAsked(AskAndWaitTool, turn); refusal != nil {
		return *refusal, nil
	}
	runID, launch := "", turnctx.JobOf(ctx)
	if turn != nil {
		runID = turn.RunID
	}
	if runID == "" || launch == "" {
		// NOT AN EXECUTOR'S CALL: nothing names the launch to park. The tool is
		// on the executor's surface alone, so this is a wiring fault, said as one,
		// and the other way to ask named only to a caller offered it.
		instead := "Ask in a message instead."
		if tools.Offers(ctx, CommentOnWorkTool) {
			instead = "Ask on the work item with `" + CommentOnWorkTool + "` and `ask` instead."
		}
		return refusedBy(tools.RefusalUnavailable, waitless(), AskAndWaitTool+
			" is unavailable here: it parks a seat's executor in its box, and this call "+
			"was not made by one. "+instead), nil
	}
	ask, refusal := t.readAsk(ctx, args)
	if refusal != nil {
		return *refusal, nil
	}
	outcome, err := t.deps.Desk.RecordAsk(ctx, runID, launch, ask)
	switch {
	case err != nil:
		return nodeFailure(ctx, AskAndWaitTool, err, AskAndWaitTool+" could not record "+
			"your question", "Nothing was asked: call it again."), nil
	case outcome == sandbox.AskAlreadyAsked:
		return t.alreadyAsked(ctx, runID, launch), nil
	case outcome != sandbox.AskRecorded:
		return refused(tools.RefusalNotRunning, "This run is no longer running, so "+
			"nothing can wait on a question here. End your turn."), nil
	}
	put, arrives := "Your question is recorded, and is put to a person once this run has ended. ",
		"in this session, on this machine or, if it is gone by then, on a fresh one from your branch; "
	if tools.Offers(ctx, FinishRunTool) {
		// HELD OPEN by work still running, its agent's choice or by default
		// (ADR-0213), said only to a run offered finish_run, whose box asks.
		put = "Your question is recorded, and is put to a person once this run has ended, or at once " +
			"while work still running holds it open. "
		arrives = "in this session: while that work runs, within about half a minute of their giving it; " +
			"otherwise on this machine or, if it is gone by then, on a fresh one from your branch; "
	}
	return tools.Result{Output: put + "END YOUR TURN NOW: stop working and do not call `" + toolname.SubmitWork +
		"`. Their answer arrives as your next prompt " + arrives + "only where this session cannot be " +
		"continued does a fresh run start from your branch with your question and their answer."}, nil
}

// alreadyAsked refuses job launch of run runID a second question, saying what the row
// holds instead; a row it cannot read says the least, that one stands.
//
// NOT RUNNING, not a conflict: a conflict clears on a retry, and this never does while
// what the row holds stands.
func (t *AskAndWait) alreadyAsked(ctx context.Context, runID, launch string) tools.Result {
	run, found, err := t.deps.Desk.Get(ctx, runID)
	if err != nil || !found || !run.AskedBy(launch) {
		run = sandbox.PendingRun{}
	}
	switch {
	case run.WaitsOnOwnCalls():
		// PARKED ON ITS OWN CALLS, which it never asked about: said as that.
		return refused(tools.RefusalNotRunning, callsParked(run)+" still running, so this run is parked on it "+
			"and asks nothing now. END YOUR TURN NOW: you will be resumed with its result, and can ask then if "+
			"you still need to.")
	case run.JobHold().Answered:
		// ANSWERED WHILE HELD, the answer not yet said to it (ADR-0213).
		return refused(tools.RefusalNotRunning, answerComes+". END YOUR TURN NOW: read it, and ask again then if "+
			"you still need to.")
	}
	return refused(tools.RefusalNotRunning, "You already asked a question in this run, and it stands: one answer "+
		"resumes the run, so it asks one question at a time. End your turn now; ask the next question once you "+
		"have the answer."+withdrawOffer(ctx, run, launch))
}

// answerComes says of a question closed while its run worked that the run's next prompt
// says how. BY ANSWER OR WITHDRAWAL, both named: the row holds who closed it only sealed
// ([sandbox.RecordedAnswer]).
const answerComes = "The question you asked in this run was answered, or withdrawn, and your next prompt says which"

// withdrawOffer says how job launch of run lets go of the question it holds, which a
// person has: "" for a question no person has yet, which nothing withdraws, and for a
// caller not offered [WithdrawAskTool].
func withdrawOffer(ctx context.Context, run sandbox.PendingRun, launch string) string {
	if !run.AwaitsHeldAnswer(launch) {
		return ""
	}
	return ifOffers(ctx, WithdrawAskTool, " If you no longer need it, withdraw it with `"+WithdrawAskTool+
		"` (`run`: `"+run.TurnID+"`).")
}

// callsParked names the calls run's job parked on, as the subject of a
// sentence: "Your call to X is", or "Your calls to X and Y are".
func callsParked(run sandbox.PendingRun) string {
	called := make([]words.Said, len(run.ParkedCalls))
	for i, c := range run.ParkedCalls {
		called[i] = words.Said("`" + c.Tool + "`")
	}
	if len(called) == 1 {
		return "Your call to " + string(called[0]) + " is"
	}
	return "Your calls to " + words.And(called) + " are"
}

// readAsk reads and checks the arguments into the ask to record, or returns
// the refusal: every fault at once (ADR-0059), the world's checks of the
// evidence after the shape's.
func (t *AskAndWait) readAsk(ctx context.Context, args map[string]any) (sandbox.Ask, *tools.Result) {
	encoded, err := json.Marshal(args)
	if err != nil {
		return sandbox.Ask{}, refusalOf(failed(fmt.Sprintf("%s: the arguments are not "+
			"a JSON object (%v). Nothing was asked.", AskAndWaitTool, err)))
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	var in askArgs
	if err = decoder.Decode(&in); err != nil {
		return sandbox.Ask{}, refusalOf(failed(fmt.Sprintf("%s: the arguments do not have "+
			"the shape its schema describes (%v). It takes question, context, to, branch, "+
			"options [{id, label, detail}], recommended, rationale, evidence [{kind, ref, "+
			"label}] and role. Nothing was asked.", AskAndWaitTool, err)))
	}
	// EVERY QUESTION IS A CHOICE (ADR-0100): the decision is built even with
	// no options, so their absence is refused in the decision's own words.
	ask := sandbox.Ask{Question: in.Question, Context: in.Context, To: in.To, Branch: in.Branch,
		Decision: &decision.Decision{Question: in.Question, Options: in.Options,
			Recommended: in.Recommended, Rationale: in.Rationale, Evidence: in.Evidence,
			Role: in.Role}}
	// THE ASK'S FIELDS, THE DECISION'S SHAPE AND ITS EVIDENCE IN ONE PASS,
	// named as the arguments carry them (no `decision.` prefix), so one
	// refusal names every fault (ADR-0059, ADR-0068).
	var said []string
	if err = ask.ValidateOwn(); err != nil {
		said = append(said, err.Error())
	}
	// A RUN IS AN AGENT'S, so its decision recommends one option and says why.
	checked, err := worklet.ValidateDecisionAt(ctx, *ask.Decision, worklet.AuthorAgent,
		evidenceLookup{work: t.deps.Work, pages: t.deps.Pages}, "", tools.Offered(ctx))
	switch {
	case errors.Is(err, worklet.ErrInvalid):
		said = append(said, worklet.Sentence(err))
	case err != nil:
		return sandbox.Ask{}, refusalOf(readFailure(ctx, AskAndWaitTool, err))
	default:
		ask.Decision = &checked
	}
	if len(said) > 0 {
		refusal := decision.Refuse("%s", strings.Join(said, "; "))
		return sandbox.Ask{}, refusalOf(refusedBy(tools.RefusalInvalid, refusal, fmt.Sprintf(
			"%s was refused: %s. Nothing was asked.", AskAndWaitTool, refusal.Error())))
	}
	return ask, nil
}

// Gate is submit as an executor run's surface offers it beside this tool:
// refused to a job whose question is on its row ([sandbox.PendingRun.AskedBy]).
// Such a job is parked on the answer, and its round submits the work done
// after it; accepted, a `submit_work` made after the question would tell the
// harness its work was delivered while the turn waits on a person. The
// collection also never replays such a call (the runner's resume keeps only
// calls after the asking job): the gate is what the run is told, the cut what
// the round reports, and either holds without the other.
//
// The row is read before the submission is decoded, so an unreadable row
// refuses the call as the node's condition and the run calls again. A call
// with no run id or job on its context passes: it could have asked nothing.
func (t *AskAndWait) Gate(submit tools.Callable) tools.Callable {
	return &submitGate{submit: submit, desk: t.deps.Desk}
}

// submitGate is [AskAndWait.Gate]'s submission: a FORWARDER, reached only
// through [tools.Invoke], which checks the call against the submission's
// schema before the gate decides it (internal/tools' forwarders list holds
// it to that).
type submitGate struct {
	submit tools.Callable
	desk   RunAskDesk
}

var (
	_ tools.SeatCallable = (*submitGate)(nil)
	_ tools.Wrapper      = (*submitGate)(nil)
)

func (g *submitGate) Name() string               { return g.submit.Name() }
func (g *submitGate) Description() string        { return g.submit.Description() }
func (g *submitGate) Parameters() map[string]any { return g.submit.Parameters() }
func (g *submitGate) Unwrap() tools.Callable     { return g.submit }

func (g *submitGate) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return g.CallForTurn(ctx, nil, args)
}

func (g *submitGate) CallForTurn(ctx context.Context, turn *turnctx.Turn,
	args map[string]any) (tools.Result, error) {

	if turn != nil && turn.RunID != "" {
		if launch := turnctx.JobOf(ctx); launch != "" {
			run, found, err := g.desk.Get(ctx, turn.RunID)
			switch {
			case err != nil:
				return nodeFailure(ctx, g.submit.Name(), err, g.submit.Name()+" could not "+
					"read whether this run is waiting on a person", "Nothing was submitted: "+
					"call it again."), nil
			case found && run.AnswerSaidWhileHeld(launch):
				// THE TURN A HELD ANSWER GAVE (ADR-0213): the agent acts on the
				// answer, and the question it answered waits on nobody.
			case found && run.AskedBy(launch) && run.JobHold().Answered:
				return refused(tools.RefusalNotRunning, answerComes+", so this run takes no submission yet. "+
					"END YOUR TURN NOW: you submit your work once you have read it and finished."), nil
			case found && run.AskedBy(launch) && run.HeldCall != nil:
				// A CALL HELD FOR APPROVAL parks the job as its own question
				// does (ADR-0077), and is said as the call it is.
				return refused(tools.RefusalNotRunning, "Your call to "+run.HeldCall.Tool+
					" waits for a person's approval, so this run is parked on their answer and "+
					"takes no submission. END YOUR TURN NOW: their answer, and what the call "+
					"returned, arrive as your next prompt, and you submit your work once you "+
					"have finished it."), nil
			case found && run.AskedBy(launch) && run.WaitsOnOwnCalls():
				// A CALL ANSWERED STILL RUNNING before its harness gave it up
				// parks the job on it (internal/sandbox's CallWait).
				return refused(tools.RefusalNotRunning, callsParked(run)+" still running, so this run is "+
					"parked on it and takes no submission. END YOUR TURN NOW: you will be resumed with its "+
					"result, and you submit your work once you have finished it."), nil
			case found && run.AskedBy(launch) && run.WaitsFor != nil:
				// A WAIT ON ANOTHER RUN parks the job as a question does
				// (ADR-0176), and is said as the wait it is.
				return refused(tools.RefusalNotRunning, "You are waiting for run "+run.WaitsFor.Turn+
					" to leave its seat, so this run is parked and takes no submission. END YOUR TURN "+
					"NOW: how that run went arrives as your next prompt, and you submit your work once "+
					"you have finished it."), nil
			case found && run.AskedBy(launch) && run.MeetWait != nil:
				// A WAIT IN A MEET parks the job as a wait on a run does.
				return refused(tools.RefusalNotRunning, "You are waiting for the next message in a meet, "+
					"so this run is parked and takes no submission. END YOUR TURN NOW: that message, or "+
					"other mail for you, arrives as your next prompt, and you submit your work once you "+
					"have finished it."), nil
			case found && run.AskedBy(launch) && run.AwaitsHeldAnswer(launch):
				// WITH THEM WHILE THE RUN WORKS (ADR-0213), held open or carried on in
				// a meet: not parked, and the answer still comes before the work is done.
				return refused(tools.RefusalNotRunning, "The question you asked a person still waits for "+
					"their answer, so this run takes no submission yet. END YOUR TURN NOW: the answer arrives as "+
					"your next prompt, and you submit your work once you have finished it."+
					withdrawOffer(ctx, run, launch)), nil
			case found && run.AskedBy(launch):
				return refused(tools.RefusalNotRunning, "You asked a person a question in "+
					"this run, so it is parked on their answer and takes no submission. "+
					"END YOUR TURN NOW: their answer arrives as your next prompt, and you "+
					"submit your work once you have finished it."), nil
			}
		}
	}
	if seat, ok := g.submit.(tools.SeatCallable); ok {
		return seat.CallForTurn(ctx, turn, args)
	}
	return g.submit.Call(ctx, args)
}
