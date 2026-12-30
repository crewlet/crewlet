package builtin_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tools"
)

// askDesk is the run record `ask_and_wait` writes to: what it was asked to
// record, under which run and job, and the outcome it answers with.
type askDesk struct {
	outcome  sandbox.AskOutcome
	err      error
	recorded []sandbox.Ask
	runs     []string
	launches []string

	// mu guards every field: two turns of one seat ask at once.
	mu sync.Mutex
	// seat, where set, keeps each recorded ask as a running row of that
	// seat's, which ListActiveForSeat answers from; listErr fails that read,
	// and onList runs inside it, once the rows are read, as onRecord runs
	// inside RecordAsk before anything is written.
	seat     string
	rows     []sandbox.PendingRun
	listErr  error
	onList   func()
	onRecord func()
}

func (d *askDesk) RecordAsk(_ context.Context, turnID, launch string, ask sandbox.Ask,
) (sandbox.AskOutcome, error) {
	if d.onRecord != nil {
		d.onRecord()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.recorded = append(d.recorded, ask)
	d.runs = append(d.runs, turnID)
	d.launches = append(d.launches, launch)
	if d.err != nil {
		return "", d.err
	}
	if d.seat != "" && d.outcome == sandbox.AskRecorded {
		row := sandbox.PendingRun{TurnID: turnID, LaunchID: launch, AgentHandle: d.seat,
			Status: sandbox.StatusRunning, Question: ask.Question}
		if ask.Held != nil {
			held := *ask.Held
			row.HeldCall = &held
		}
		d.rows = append(d.rows, row)
	}
	return d.outcome, nil
}

// Get reads no row: the desk records asks and holds none of the run.
func (d *askDesk) Get(context.Context, string) (sandbox.PendingRun, bool, error) {
	return sandbox.PendingRun{}, false, d.err
}

// ListActiveForSeat is the rows the desk kept for handle.
func (d *askDesk) ListActiveForSeat(_ context.Context, handle string) ([]sandbox.PendingRun, error) {
	d.mu.Lock()
	err := d.listErr
	var out []sandbox.PendingRun
	for _, r := range d.rows {
		if r.AgentHandle == handle {
			out = append(out, r)
		}
	}
	d.mu.Unlock()
	if d.onList != nil {
		d.onList()
	}
	return out, err
}

// askCall calls `ask_and_wait` as the job "launch-1" of the run "run-1" makes
// it over its bridge.
func askCall(t *testing.T, desk *askDesk, args map[string]any) tools.Result {
	t.Helper()
	tool := builtin.NewAskAndWait(builtin.RunAskDeps{Desk: desk,
		Work: builtin.WorkDeps{Reader: newFakeTracker()}, Pages: newFakeKB()})
	ctx := turnctx.WithJob(t.Context(), "launch-1")
	got, err := tool.CallForTurn(ctx, &turnctx.Turn{RunID: "run-1"}, args)
	if err != nil {
		t.Fatalf("ask_and_wait: %v", err)
	}
	return got
}

// askArgs is a well-formed structured ask, as a model sends it: the owner's
// GP-71 question, with its options as options.
func askArgs() map[string]any {
	return map[string]any{
		"question": "How should the sanitizer test treat style attributes?",
		"context":  "The **sanitizer** rewrites `style` attributes. WIP is pushed on `wip/gp-71`.",
		"to":       "team",
		"branch":   "wip/gp-71",
		"options": []any{
			map[string]any{"id": "expected", "label": "Keep EXPECTED_DIFFERENCES",
				"detail": "Document the rewrite as expected."},
			map[string]any{"id": "exact", "label": "Keep style attributes byte for byte"},
		},
		"recommended": "expected",
		"rationale":   "The rewrite is harmless and already reviewed.",
		"role":        "approver",
		"evidence": []any{
			map[string]any{"kind": "task", "ref": "ENG-2", "label": "the audit"},
			map[string]any{"kind": "url", "ref": "https://git.example.com/acme/web/pull/71"},
		},
	}
}

// A RUN ASKS A PERSON IN THE SHAPE A DECISION IS ASKED, and parks on it. The
// ask is recorded on the job the call was made from, with its question as the
// decision's own, its options, its recommendation and its evidence resolved
// as a work item's decision is (a task to its id); and the run is told to end
// its turn, because its answer resumes it.
//
// Mutation: record the ask under the run alone, without its job, and the case
// fails on the launch.
func TestARunsAskIsRecordedAsADecisionOnItsJob(t *testing.T) {
	t.Parallel()
	desk := &askDesk{outcome: sandbox.AskRecorded}
	got := askCall(t, desk, askArgs())
	if got.Failed {
		t.Fatalf("ask_and_wait refused a well-formed ask: %s", got.Output)
	}
	if !strings.Contains(got.Output, "END YOUR TURN") {
		t.Errorf("the run is not told to end its turn: %s", got.Output)
	}
	if len(desk.recorded) != 1 || desk.runs[0] != "run-1" || desk.launches[0] != "launch-1" {
		t.Fatalf("recorded %d asks under %v / %v, want one under run-1 / launch-1",
			len(desk.recorded), desk.runs, desk.launches)
	}
	ask := desk.recorded[0]
	if ask.To != "team" || ask.Branch != "wip/gp-71" || !strings.Contains(ask.Context, "**sanitizer**") {
		t.Errorf("the ask is %+v", ask)
	}
	d := ask.Decision
	if d == nil || d.Question != ask.Question || len(d.Options) != 2 ||
		d.Recommended != "expected" || d.Role != decision.RoleApprover {
		t.Fatalf("the decision is %+v, want the question's own with its options", d)
	}
	if d.Evidence[0].Ref != "id-2" || d.Evidence[1].Kind != decision.EvidenceURL {
		t.Errorf("the evidence is %+v, want the task resolved to its id", d.Evidence)
	}
}

// EVERY QUESTION A RUN ASKS IS A CHOICE (ADR-0100): one with no options, or
// with options and no recommendation or no reason for it, is refused before
// anything is recorded, naming every part it lacks, so the person is never
// handed a question with nothing to press. "Something else" is how they
// answer in words.
//
// Mutation: build the decision only when options are given, and the question
// in words is recorded.
func TestARunsAskAlwaysOffersOptions(t *testing.T) {
	t.Parallel()
	unrecommended := askArgs()
	delete(unrecommended, "recommended")
	delete(unrecommended, "rationale")
	for _, c := range []struct {
		name string
		args map[string]any
		want []string
	}{
		{"a question in words", map[string]any{
			"question": "Which staging account should the migration run against?",
			"context":  "Both `stg-a` and `stg-b` hold a copy.", "to": "requester",
		}, []string{"options is empty", "recommended is empty", "rationale is empty", "role is"}},
		{"options with no recommendation", unrecommended,
			[]string{"recommended is empty", "rationale is empty"}},
	} {
		desk := &askDesk{outcome: sandbox.AskRecorded}
		got := askCall(t, desk, c.args)
		if !got.Failed || tools.RefusalOf(got) != tools.RefusalInvalid || len(desk.recorded) != 0 {
			t.Fatalf("%s: ask_and_wait = %+v, recorded %d; want an invalid refusal",
				c.name, got, len(desk.recorded))
		}
		for _, want := range c.want {
			if !strings.Contains(got.Output, want) {
				t.Errorf("%s: the refusal does not say %q:\n%s", c.name, want, got.Output)
			}
		}
	}
}

// branchAsk is a well-formed ask that cites nothing, for a case about where an
// ask lands rather than what it says.
func branchAsk() map[string]any {
	return map[string]any{
		"question": "Which branch should I target?", "to": "requester",
		"options": []any{
			map[string]any{"id": "main", "label": "main"},
			map[string]any{"id": "release", "label": "release/1.2"},
		},
		"recommended": "main", "rationale": "The fix does not block the release.",
		"role": "contributor",
	}
}

// EVERY FAULT OF AN ASK COMES BACK AT ONCE (ADR-0059), and nothing is recorded:
// a run asks again once it is refused, and a refusal naming one fault of
// several spends that attempt on the next. A recommendation names one of the
// options; an `inform` is no argument of a run's ask; a key the schema does
// not know is refused by name rather than dropped.
//
// Mutation: return at the first fault, and only the question is named.
func TestEveryFaultOfARunsAskIsNamedAtOnce(t *testing.T) {
	t.Parallel()
	desk := &askDesk{outcome: sandbox.AskRecorded}
	got := askCall(t, desk, map[string]any{
		"question": strings.Repeat("q", decision.MaxQuestion+1), "to": "",
		"branch": "has space", "recommended": "a", "rationale": "because",
	})
	if !got.Failed {
		t.Fatalf("a malformed ask was recorded: %s", got.Output)
	}
	for _, want := range []string{"question is", "to is empty", "branch is",
		"options is empty", `recommended is "a"`, "role is"} {
		if !strings.Contains(got.Output, want) {
			t.Errorf("the refusal does not name %q:\n%s", want, got.Output)
		}
	}
	for name, args := range map[string]map[string]any{
		"an inform": func() map[string]any {
			a := askArgs()
			a["inform"] = map[string]any{"channel": "eng"}
			return a
		}(),
		"a misspelled key": func() map[string]any {
			a := askArgs()
			a["recommendation"] = a["recommended"]
			return a
		}(),
		"one option": func() map[string]any {
			a := askArgs()
			a["options"] = a["options"].([]any)[:1]
			return a
		}(),
	} {
		if got := askCall(t, desk, args); !got.Failed {
			t.Errorf("an ask with %s was recorded: %s", name, got.Output)
		}
	}
	if len(desk.recorded) != 0 {
		t.Fatalf("%d refused asks were recorded", len(desk.recorded))
	}
}

// WHAT THE RECORD ANSWERS IS WHAT THE RUN IS TOLD: a second question in one job
// stands behind the first, a job that is over parks nothing, a store that
// failed asked nothing, and a call no run's job made is no ask at all.
func TestARunIsToldWhatBecameOfItsAsk(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		desk  *askDesk
		want  string
		class tools.Refusal
	}{
		// NOT A CONFLICT: a conflict tells the run to try again, and a
		// second question is refused for as long as the first stands.
		{"already asked", &askDesk{outcome: sandbox.AskAlreadyAsked}, "already asked",
			tools.RefusalNotRunning},
		{"not running", &askDesk{outcome: sandbox.AskNotRunning}, "no longer running",
			tools.RefusalNotRunning},
		{"a failed store", &askDesk{err: errors.New("coord: unreachable")}, "Nothing was asked",
			tools.RefusalInternalError},
	} {
		got := askCall(t, tc.desk, askArgs())
		if !got.Failed || !strings.Contains(got.Output, tc.want) || tools.RefusalOf(got) != tc.class {
			t.Errorf("%s: ask_and_wait = %+v (%s), want a %s refusal saying %q", tc.name, got,
				tools.RefusalOf(got), tc.class, tc.want)
		}
	}
	tool := builtin.NewAskAndWait(builtin.RunAskDeps{Desk: &askDesk{outcome: sandbox.AskRecorded}})
	got, err := tool.CallForTurn(t.Context(), &turnctx.Turn{RunID: "run-1"}, askArgs())
	if err != nil || !got.Failed || !strings.Contains(got.Output, "was not made by one") {
		t.Errorf("a call with no job = %+v, %v; want it refused as no run's", got, err)
	}
}

// AN ASK THAT DID NOT LAND IS NEVER A SILENT STOP. Against the run record
// itself: the job the call was made from has been replaced (the compare-and-
// set the record writes by finds another job), so nothing is recorded, the run
// is told in words that nothing waits on its question, and the call fails,
// which the bridge records as failed and wakes no waiter over; the job that
// does hold the row records its question and is told to end its turn. And a
// record that cannot be written at all is said as such: nothing was asked, ask
// again.
//
// Mutation: answer AskNotRunning as recorded, and the replaced job is told to
// stop on a question nobody was asked.
func TestAnAskThatDidNotLandIsSaidToTheRun(t *testing.T) {
	t.Parallel()
	store := sandbox.NewCoordStore(memory.NewFleet(), unmeasuredFleet)
	run, err := store.BeginLaunch(t.Context(), sandbox.PendingRun{TurnID: "run-1",
		AgentHandle: "swe", Status: sandbox.StatusLaunching}, sandbox.Fence{})
	if err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	tool := builtin.NewAskAndWait(builtin.RunAskDeps{Desk: store})
	call := func(job string) tools.Result {
		got, err := tool.CallForTurn(turnctx.WithJob(t.Context(), job),
			&turnctx.Turn{RunID: "run-1"}, branchAsk())
		if err != nil {
			t.Fatalf("ask_and_wait: %v", err)
		}
		return got
	}

	stale := call("an-earlier-job")
	if !stale.Failed || tools.RefusalOf(stale) != tools.RefusalNotRunning ||
		!strings.Contains(stale.Output, "no longer running") {
		t.Fatalf("an ask from a replaced job answered %+v; want a not-running refusal in words", stale)
	}
	if got, _, _ := store.Get(t.Context(), "run-1"); got.Question != "" {
		t.Fatalf("a replaced job's ask was recorded on the row: %q", got.Question)
	}

	held := call(run.LaunchID)
	if held.Failed || !strings.Contains(held.Output, "END YOUR TURN") {
		t.Fatalf("the job holding the row answered %+v; want its question recorded", held)
	}
	if got, _, _ := store.Get(t.Context(), "run-1"); got.Question != "Which branch should I target?" {
		t.Fatalf("the row holds %q, want the job's question", got.Question)
	}

	down := builtin.NewAskAndWait(builtin.RunAskDeps{Desk: &askDesk{err: errors.New("coord: unreachable")}})
	got, err := down.CallForTurn(turnctx.WithJob(t.Context(), "l"), &turnctx.Turn{RunID: "run-1"},
		branchAsk())
	if err != nil || !got.Failed || !strings.Contains(got.Output, "Nothing was asked: call it again") {
		t.Fatalf("an unreachable record answered %+v, %v; want the run told to ask again", got, err)
	}
}

// A RUN'S ASK IS REFUSED IN ITS OWN ARGUMENTS' NAMES, EVERY FAULT IN ONE PASS.
// The choice's fields sit at the top of the run's arguments, so a fault is
// named `options[0].label` or `recommended`, never under a `decision.` the run
// never sent; and evidence that names nothing is checked in the same pass as
// the shape, so a run that fixes what it was told is not refused again for
// what it was not (ADR-0059, ADR-0068).
//
// Mutation: check the evidence only once the shape passes, or name the
// fields under `decision.`, and this fails.
func TestARunsAskIsRefusedInItsOwnNamesInOnePass(t *testing.T) {
	t.Parallel()
	args := askArgs()
	args["options"].([]any)[0].(map[string]any)["label"] = ""
	args["recommended"] = "neither"
	args["evidence"] = []any{map[string]any{"kind": "task", "ref": "ENG-404"}}
	desk := &askDesk{outcome: sandbox.AskRecorded}
	got := askCall(t, desk, args)
	if !got.Failed || len(desk.recorded) != 0 {
		t.Fatalf("a malformed ask was recorded: %+v", got)
	}
	for _, want := range []string{"options[0].label is empty", `recommended is "neither"`,
		`evidence[0].ref names the work item "ENG-404"`} {
		if !strings.Contains(got.Output, want) {
			t.Errorf("the refusal does not say %q:\n%s", want, got.Output)
		}
	}
	if strings.Contains(got.Output, "decision.") {
		t.Errorf("the refusal names a field the run never sent:\n%s", got.Output)
	}
}

// gatedTool is a submission that records whether it was called.
type gatedTool struct{ called int }

func (g *gatedTool) Name() string               { return "submit_work" }
func (g *gatedTool) Description() string        { return "Submit your work." }
func (g *gatedTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (g *gatedTool) Call(context.Context, map[string]any) (tools.Result, error) {
	g.called++
	return tools.Result{Output: "submitted"}, nil
}

// A JOB THAT ASKED IS PARKED, AND ITS RUN IS TOLD SO IF IT SUBMITS. Once the
// job's question is on its row, its `submit_work` is refused with the
// instruction to end its turn and never reaches the submission: accepted, the
// harness would end believing it delivered while the turn waits on a person
// (ADR-0068). One whose person has the question while the run works on is told how to
// withdraw it, where it is offered the tool. A job that has not asked, and a call no job
// makes, submit as usual; a row that cannot be read refuses the call as the node's
// fault, so the run calls again.
//
// Mutations, each red: drop the gate's row read, and the asking job's submission lands;
// offer the withdrawal of a question no person has yet, or by a tool the run is not
// offered; or offer none of one it cannot ask beside.
func TestAJobThatAskedCannotSubmit(t *testing.T) {
	t.Parallel()
	store := sandbox.NewCoordStore(memory.NewFleet(), unmeasuredFleet)
	run, err := store.BeginLaunch(t.Context(), sandbox.PendingRun{TurnID: "run-1",
		AgentHandle: "swe", Status: sandbox.StatusLaunching}, sandbox.Fence{})
	if err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	ask := builtin.NewAskAndWait(builtin.RunAskDeps{Desk: store})
	inner := &gatedTool{}
	submit := ask.Gate(inner)
	if submit.Name() != "submit_work" {
		t.Fatalf("the gated submission is named %q", submit.Name())
	}
	turn := &turnctx.Turn{RunID: "run-1"}
	job := turnctx.WithJob(t.Context(), run.LaunchID)
	call := func(ctx context.Context, turn *turnctx.Turn) tools.Result {
		t.Helper()
		got, err := submit.(tools.SeatCallable).CallForTurn(ctx, turn, map[string]any{})
		if err != nil {
			t.Fatalf("submit_work: %v", err)
		}
		return got
	}

	if got := call(job, turn); got.Failed || inner.called != 1 {
		t.Fatalf("a job that has not asked submitted %+v (called %d); want it through", got, inner.called)
	}
	if got, err := ask.CallForTurn(job, turn, branchAsk()); err != nil || got.Failed {
		t.Fatalf("ask_and_wait: %+v, %v", got, err)
	}
	offered := tools.WithOffered(job, []string{builtin.WithdrawAskTool})
	parked := call(offered, turn)
	if !parked.Failed || tools.RefusalOf(parked) != tools.RefusalNotRunning ||
		!strings.Contains(parked.Output, "END YOUR TURN") || strings.Contains(parked.Output, builtin.WithdrawAskTool) ||
		inner.called != 1 {
		t.Fatalf("the asking job's submission answered %+v (called %d); want a not-running "+
			"refusal telling it to end its turn", parked, inner.called)
	}
	if again, err := ask.CallForTurn(offered, turn, branchAsk()); err != nil || !again.Failed ||
		strings.Contains(again.Output, builtin.WithdrawAskTool) {
		t.Fatalf("a second question before a person has the first answered %+v, %v; want it refused, with nothing to "+
			"withdraw", again, err)
	}
	// PUT WHILE THE RUN HOLDS (ADR-0213), it is refused as not parked yet.
	if got, err := store.ClaimPut(t.Context(), "run-1", run.LaunchID); err != nil || got != sandbox.HeldPutClaimed {
		t.Fatalf("ClaimPut = %q, %v", got, err)
	}
	if ok, err := store.MarkPut(t.Context(), "run-1", run.LaunchID, sandbox.Audience{}, time.Now()); err != nil || !ok {
		t.Fatalf("MarkPut = %v, %v", ok, err)
	}
	if held := call(job, turn); !held.Failed || !strings.Contains(held.Output, "still waits for their answer") ||
		strings.Contains(held.Output, "parked") || strings.Contains(held.Output, builtin.WithdrawAskTool) ||
		inner.called != 1 {
		t.Fatalf("the held job's submission answered %+v (called %d); want it refused as not parked yet",
			held, inner.called)
	}
	const withdraw = "withdraw it with `" + builtin.WithdrawAskTool + "` (`run`: `run-1`)"
	second, err := ask.CallForTurn(offered, turn, branchAsk())
	if held := call(offered, turn); err != nil || !second.Failed || !strings.Contains(second.Output, withdraw) ||
		!strings.Contains(held.Output, withdraw) {
		t.Fatalf("a second question answered %+v, %v, and the submission %+v; want each told how to withdraw the first",
			second, err, held)
	}
	// ANSWERED WHILE HELD, the answer not yet said: the submission and a new
	// question are refused, the answer named as the agent's next prompt.
	if _, ok, err := store.RecordAnswer(t.Context(), "run-1", run.LaunchID, sandbox.RecordedAnswer{
		Sealed: []byte("sealed: use main"), Via: types.AnswerViaChat, EventIDs: []string{"r1"},
		RecordedAt: time.Now().UTC()}, sandbox.Fence{}); err != nil || !ok {
		t.Fatalf("RecordAnswer = %v, %v", ok, err)
	}
	if answered := call(job, turn); !answered.Failed || !strings.Contains(answered.Output,
		"was answered, or withdrawn, and your next prompt says which") || inner.called != 1 {
		t.Fatalf("the answered job's submission answered %+v (called %d); want it told its answer comes next",
			answered, inner.called)
	}
	if got, err := ask.CallForTurn(job, turn, branchAsk()); err != nil || !got.Failed ||
		!strings.Contains(got.Output, "was answered, or withdrawn, and your next prompt says which") {
		t.Fatalf("a question before the answer was said answered %+v, %v; want it told its answer comes next",
			got, err)
	}
	// SAID: the turn it gives the agent submits, and asks afresh.
	if _, ok, err := store.StepHold(t.Context(), "run-1", run.LaunchID,
		func(h sandbox.RunHold, _ coord.StoreNow[coord.InRuns]) sandbox.RunHold {
			h.Said, h.AnswerSaid = 1, 1
			return h
		}); err != nil || !ok {
		t.Fatalf("StepHold = %v, %v", ok, err)
	}
	if got := call(job, turn); got.Failed || inner.called != 2 {
		t.Fatalf("the submission in the answer's turn answered %+v (called %d); want it through", got, inner.called)
	}
	if got, err := ask.CallForTurn(job, turn, branchAsk()); err != nil || got.Failed {
		t.Fatalf("a question in the answer's turn answered %+v, %v; want it recorded", got, err)
	}
	if got := call(turnctx.WithJob(t.Context(), "an-earlier-job"), turn); got.Failed || inner.called != 3 {
		t.Fatalf("a job the row no longer holds was refused for the next job's question: %+v", got)
	}
	if got := call(t.Context(), nil); got.Failed || inner.called != 4 {
		t.Fatalf("a call no run made was refused: %+v", got)
	}

	down := builtin.NewAskAndWait(builtin.RunAskDeps{Desk: &askDesk{err: errors.New("coord: unreachable")}})
	got, err := down.Gate(inner).(tools.SeatCallable).CallForTurn(job, turn, map[string]any{})
	if err != nil || !got.Failed || !strings.Contains(got.Output, "Nothing was submitted") || inner.called != 4 {
		t.Fatalf("an unreadable row answered %+v, %v; want the run told to submit again", got, err)
	}
}

// A JOB PARKED ON ITS OWN CALL IS TOLD SO IF IT SUBMITS. A call answered still
// running before its harness's ceiling parks its job on it; a model that works
// on and submits is refused, told the call it waits on and to end its turn,
// since it is resumed with that call's result, never told it asked a person.
//
// Mutation: drop the call wait's own refusal, and the run is told it asked a
// person a question it never asked.
func TestAJobParkedOnItsOwnCallIsToldSoIfItSubmits(t *testing.T) {
	t.Parallel()
	store := sandbox.NewCoordStore(memory.NewFleet(), unmeasuredFleet)
	run, err := store.BeginLaunch(t.Context(), sandbox.PendingRun{TurnID: "run-1",
		AgentHandle: "swe", Status: sandbox.StatusLaunching}, sandbox.Fence{})
	if err != nil {
		t.Fatalf("BeginLaunch: %v", err)
	}
	call := sandbox.CallWait{Tool: "run_report", Seq: 2}
	if outcome, err := store.RecordAsk(t.Context(), "run-1", run.LaunchID, sandbox.Ask{Call: &call}); err != nil ||
		outcome != sandbox.AskRecorded {
		t.Fatalf("parking the job on its call: %v, %v", outcome, err)
	}
	inner := &gatedTool{}
	submit := builtin.NewAskAndWait(builtin.RunAskDeps{Desk: store}).Gate(inner)
	got, err := submit.(tools.SeatCallable).CallForTurn(turnctx.WithJob(t.Context(), run.LaunchID),
		&turnctx.Turn{RunID: "run-1"}, map[string]any{})
	if err != nil || !got.Failed || tools.RefusalOf(got) != tools.RefusalNotRunning || inner.called != 0 ||
		!strings.Contains(got.Output, "call to `run_report` is still running") ||
		!strings.Contains(got.Output, "END YOUR TURN NOW") || strings.Contains(got.Output, "question") {
		t.Fatalf("the parked job's submission answered %+v, %v (called %d); want refused, naming its call",
			got, err, inner.called)
	}
}
