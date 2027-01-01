package runner_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/prefetch"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// playLauncher is the engine's launch seam with no box behind it: it records
// every request it is handed and starts nothing. What a run then does is the
// test's to say, with [play], against the surface the launch was handed.
type playLauncher struct {
	mu   sync.Mutex
	reqs []runner.AgentRunRequest
	err  error
	// took is how long each launch takes before it returns, as a real one
	// provisions a box and starts its job.
	took time.Duration
	// decides is how each launch decides its run takes up a session, told to
	// the runner before the run starts ([runner.AgentRunRequest.Decided]); nil
	// decides as asked ([decidedAsAsked]).
	decides func(runner.AgentRunRequest) runner.SessionDecision
	// says is what each launch's box says it started, told to the runner after
	// the launch decides, as a box's first bridge request does
	// ([runner.AgentRunRequest.Started]): that it continued the chosen session,
	// or started its own in that one's place. Nil says nothing, as a box whose
	// harness has not reached its bridge yet.
	says *bool
	// during is what each launch's run does after its launch decides and before
	// it returns, as a harness reaching its bridge at once does; nil does nothing.
	during func(runner.AgentRunRequest)
}

func (l *playLauncher) LaunchExecutor(_ context.Context, req runner.AgentRunRequest) (runner.Launched, error) {
	time.Sleep(l.took)
	l.mu.Lock()
	l.reqs = append(l.reqs, req)
	err, decides, says, during, n := l.err, l.decides, l.says, l.during, len(l.reqs)
	l.mu.Unlock()
	if err != nil {
		return runner.Launched{}, err
	}
	if req.Decided != nil {
		decided := decidedAsAsked(req)
		if decides != nil {
			decided = decides(req)
		}
		req.Decided(decided)
	}
	if says != nil && req.Started != nil {
		req.Started(*says)
	}
	if during != nil {
		during(req)
	}
	// EACH LAUNCH A JOB OF ITS OWN, named as a store names one.
	return runner.Launched{LaunchID: fmt.Sprintf("job-%d", n)}, nil
}

// boxPoint is where the harness in every relaunch's box says it compacts a
// continued session: 167,000 tokens, 40,000 bytes handed over beside the brief,
// two bytes a token, as Claude Code's does on a 200,000-token model.
var boxPoint = sandbox.BoxPoint{Tokens: 167_000, BoxBytes: 40_000, Charge: 2}

// telling is one telling of a continued session as its launch hands it: its
// brief for the box the session was last worked in, the one for any other, what
// it told, and whether the launch says it handed the summarized one.
type telling struct {
	brief, replaced string
	told            sandbox.BriefTold
	summarized      bool
}

// keptHanded is the telling its launch hands of the kept session s at
// [boxPoint]: the summarized one where s carries it and the point does not
// prove the held one whole, as the sandbox's launch judges the two in its box.
func keptHanded(s *runner.SessionContinuation) telling {
	if x := s.Summarized; x != nil && !boxPoint.SendsWhole(s.Count, s.CountAnchor, s.Replaced) {
		return telling{brief: x.Brief, replaced: x.Replaced, told: x.Told, summarized: true}
	}
	return telling{brief: s.Brief, replaced: s.Replaced, told: s.Told}
}

// inPlaceHanded is [keptHanded] of the copy c continues in its job's own box.
func inPlaceHanded(c *runner.Continuation) telling {
	if c.Summarized != "" && !boxPoint.SendsWhole(c.Count, c.CountAnchor, c.Brief) {
		return telling{brief: c.Summarized, told: c.SummarizedTold, summarized: true}
	}
	return telling{brief: c.Brief, told: c.Told}
}

// decidedAsAsked decides as a launch whose box takes up what it was asked to
// continue: the conversation's last-turn session where handed one, in a new
// box; else the turn's kept session, in a new box as a relaunch after a
// collection gets; else the job before's own session in its box; else none.
// Which telling it hands is its box's to judge ([keptHanded], [inPlaceHanded]).
func decidedAsAsked(req runner.AgentRunRequest) runner.SessionDecision {
	switch {
	case req.Session != nil && req.Session.Basis.ContinuesBase():
		return runner.SessionDecision{Continues: true, Kept: true, NewBox: true, Base: true}
	case req.Session != nil:
		return runner.SessionDecision{Continues: true, Kept: true, NewBox: true,
			Summarized: keptHanded(req.Session).summarized}
	case req.Continue != nil && req.Continue.SessionID != "":
		return runner.SessionDecision{Continues: true, Summarized: inPlaceHanded(req.Continue).summarized}
	}
	return runner.SessionDecision{}
}

// launched is how many launches the runner asked for, refused ones included.
func (l *playLauncher) launched() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.reqs)
}

// last is the most recent launch request; it fails the test when there is none.
func (l *playLauncher) last(t *testing.T) runner.AgentRunRequest {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.reqs) == 0 {
		t.Fatal("no run was launched")
	}
	return l.reqs[len(l.reqs)-1]
}

// run is what a fake executor run does: the calls its harness makes over the
// bridge, in order, and the closing text it ends on.
type run struct {
	calls []llm.ToolCall
	text  string
}

// call is one bridged call, for a [run]'s script.
func call(t *testing.T, name, argsJSON string) llm.ToolCall {
	t.Helper()
	var args map[string]any
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		t.Fatalf("fixture is not JSON: %v", err)
	}
	return llm.ToolCall{Name: name, Arguments: args}
}

// play performs r against the surface a launch was handed, as the bridge
// dispatches each call (admitted to its place in the run's call log by
// [tools.Surface.Admit], then run), and returns what the bridge's durable log
// holds: each call's outcome, its place in admission and log order, and the
// bridge's measurement (start, duration, who answered).
func play(t *testing.T, req runner.AgentRunRequest, r run) []runner.BridgedCall {
	t.Helper()
	out := make([]runner.BridgedCall, 0, len(r.calls))
	for i, c := range r.calls {
		began := time.Now()
		res, err := req.Surface.Admit(c.Name, c.Arguments)(context.Background(), c)
		if err != nil {
			t.Fatalf("bridged %s: %v", c.Name, err)
		}
		// ONE AT A TIME, so the log takes each in the order the bridge
		// admitted it: its place in both orders is the same.
		out = append(out, runner.BridgedCall{
			Call: ledger.Call{Name: c.Name, Args: c.Arguments, Result: res.Output, Failed: res.Failed,
				StartedAt: began.UTC()},
			Seq: i + 1, Appended: i + 1, Duration: time.Since(began),
			Origin: res.Origin, Server: res.Server,
		})
	}
	return out
}

// collected is one executor round, launched and collected.
type collected struct {
	work    turn.Work
	surface turn.Surface
	// launch is what the run was launched with; collector the runner that
	// collected it, which a case drives its reviewer on as the engine does.
	launch    runner.AgentRunRequest
	collector *runner.Runner
}

// launch builds a runner on entries and opts, runs its Execute, and returns it
// with the request its run was launched with — for the cases about what a run
// is handed, and what its surface does with the calls it makes.
func launch(t *testing.T, entries []phase.Entry, opts buildOpts, round int, notes string,
	history []ledger.Iteration,
) (*runner.Runner, runner.AgentRunRequest) {
	t.Helper()
	launcher := &playLauncher{}
	opts.launcher = launcher
	r, _ := buildWith(t, entries, opts)
	w, _, err := r.Execute(context.Background(), round, notes, history)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !w.Suspended {
		t.Fatal("the executor did not park on its run")
	}
	return r, launcher.last(t)
}

// collect resumes the turn a launched runner parked, as the process that
// collects the run does: a FRESH runner, built from the parked state, the
// bridge's log of what the run called, the run's closing text, and record as
// the run's own account of where it ran.
func collect(t *testing.T, entries []phase.Entry, opts buildOpts, launched *runner.Runner,
	history []ledger.Iteration, bridged []runner.BridgedCall, text string, record runner.RunRecord,
) (*runner.Runner, turn.Work, turn.Surface) {
	t.Helper()
	parked, ok := launched.Suspended()
	if !ok {
		t.Fatal("the launch recorded no state, so nothing could collect the run")
	}
	if opts.launcher == nil {
		opts.launcher = &playLauncher{}
	}
	// THE PARK'S CONTEXT, not the fixture's: a collecting runner is handed
	// none, as the engine's is, and builds its prompts from what the turn
	// froze at its start.
	opts.context, opts.endings = prefetch.Blocks{}, ""
	opts.resume = &runner.Resume{State: parked.State, Answer: text, Bridged: bridged, Run: record}
	collector, _ := buildWith(t, entries, opts)
	work, surface, err := collector.Resume(context.Background(), history)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	return collector, work, surface
}

// executeRound runs one executor round the way the engine runs it across two
// segments of a turn: Execute launches the run and parks; the run plays r
// against the surface it was launched with; and a fresh runner collects it
// ([collect]).
func executeRound(t *testing.T, entries []phase.Entry, opts buildOpts, round int, notes string,
	history []ledger.Iteration, r run, record runner.RunRecord,
) collected {
	t.Helper()
	launching, req := launch(t, entries, opts, round, notes, history)
	bridged := play(t, req, r)
	opts.launcher = nil
	collector, work, surface := collect(t, entries, opts, launching, history, bridged, r.text, record)
	return collected{work: work, surface: surface, launch: req, collector: collector}
}

// A PERSON'S ANSWER CARRIES THE RUN ON; IT IS NEVER THE RUN'S REPORT. A run
// asks only when it cannot go on without the answer, so its round is not over.
// Filed as the report, the answer reaches the turn as a run that ended without
// submitting, rescued as incomplete and judged on a reply rather than work, and
// the asking run never sees it. So the resume relaunches the executor in the
// same round: the asking run's session continued with the answer, a fresh
// run's brief carrying question and answer, and the turn parked on it again.
//
// Mutation: collect the answer as the run's report and the work is the rescued
// report; drop the continuation and the run starts a conversation that knows
// nothing.
func TestAnAnswerCarriesTheRunOnRatherThanReportingIt(t *testing.T) {
	t.Parallel()
	entries := []phase.Entry{{Key: "default", Provider: &scriptedProvider{}}}
	launched, req := launch(t, entries, buildOpts{}, 1, "", nil)
	before := play(t, req, run{calls: []llm.ToolCall{call(t, "slack_post", `{"text":"looking into it"}`)}})
	parked, ok := launched.Suspended()
	if !ok {
		t.Fatal("the launch recorded no state")
	}
	parked.State.ActiveTools = req.Surface.Active()

	relauncher := &playLauncher{}
	asked := &runner.Asked{Question: "which branch?", Answer: "use main", By: "founder",
		Branch: "wip/t1", SessionID: "sess-ask", BoxKept: true}
	collector, _ := buildWith(t, entries, buildOpts{
		calls: turnctx.NewCallLog(), launcher: relauncher,
		resume: &runner.Resume{State: parked.State, Asked: asked, Bridged: before},
	})
	work, _, err := collector.Resume(context.Background(), nil)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if !work.Suspended || work.Rescued || strings.Contains(work.Text, "use main") {
		t.Fatalf("work = %+v, want the turn parked on the carried-on run and nothing filed "+
			"as its report", work)
	}
	again := relauncher.last(t)
	if again.Continue == nil || again.Continue.SessionID != "sess-ask" ||
		!strings.Contains(again.Continue.Brief, "use main") {
		t.Fatalf("the relaunch continues %+v, want the asking run's session with the answer",
			again.Continue)
	}
	for _, want := range []string{"which branch?", "use main", "wip/t1"} {
		if !strings.Contains(again.Brief, want) {
			t.Errorf("a fresh run's brief does not carry %q:\n%s", want, again.Brief)
		}
	}
	if again.Round != parked.State.Round {
		t.Errorf("the relaunch is round %d, want the round it carries on, %d", again.Round, parked.State.Round)
	}
	if !slices.Contains(again.Surface.Active(), "slack_post") {
		t.Errorf("the carried-on run is offered %v, want the tool it had active", again.Surface.Active())
	}
	if got := again.Surface.Turn().CallLog().Ordinal("slack_post",
		map[string]any{"text": "the fix is on main"}); got != 1 {
		t.Errorf("a post after the answer counts %d earlier posts, want the one before the question", got)
	}
}

// A CARRIED-ON RUN IS SERVED THE SURFACE THE ASKING RUN HELD, and may cite
// what it delivered. The asking run delivered over the bridge after its launch
// recorded the park, and the run carrying it on (same round, often the same
// harness session) keeps calling those tools and reports those deliveries;
// judged against the relaunch's own calls alone, a submission citing them
// would be refused though the collection accepts it.
//
// Mutation: leave the asking run's calls out of the submission's record, or
// rebuild the relaunch's surface without the tools its launch held, and this
// goes red.
func TestACarriedOnRunKeepsWhatTheAskingRunDid(t *testing.T) {
	t.Parallel()
	entries := []phase.Entry{{Key: "default", Provider: &scriptedProvider{}}}
	launched, req := launch(t, entries, buildOpts{}, 1, "", nil)
	before := play(t, req, run{calls: []llm.ToolCall{call(t, "slack_post", `{"text":"posted the summary"}`)}})
	// THE PARK AS THE LAUNCH WROTE IT, before the run's delivery.
	parked, ok := launched.Suspended()
	if !ok {
		t.Fatal("the launch recorded no state")
	}

	relauncher := &playLauncher{}
	collector, _ := buildWith(t, entries, buildOpts{
		calls: turnctx.NewCallLog(), launcher: relauncher,
		resume: &runner.Resume{State: parked.State, Bridged: before,
			Asked: &runner.Asked{Question: "which channel?", Answer: "#eng", BoxKept: true,
				SessionID: "sess-ask"}},
	})
	if _, _, err := collector.Resume(context.Background(), nil); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	again := relauncher.last(t)
	if !slices.Contains(again.Surface.Active(), "slack_post") {
		t.Errorf("the carried-on run is offered %v, want the tool the asking run held",
			again.Surface.Active())
	}
	cited := play(t, again, run{calls: []llm.ToolCall{call(t, runner.SubmitWorkTool,
		`{"outcome":"delivered","summary":"posted to #eng","deliveries":["slack_post"]}`)}})
	if cited[0].Failed {
		t.Errorf("a submission citing the asking run's delivery was refused: %s", cited[0].Result)
	}
}

// A FRESH RUN IS NEVER PROMISED A WORKING TREE THAT IS GONE. Where the asking
// run's box was reclaimed while its question waited, the run carrying it on is
// on a fresh machine and must be told so, and pointed at the branch — git is
// the durable state — or it starts by looking for files that are not there.
func TestAFreshRunIsToldWhereTheWorkIs(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		asked     runner.Asked
		want, not []string
	}{
		"its box was reclaimed, and it pushed a branch": {
			runner.Asked{Question: "q", Answer: "a", Branch: "wip/t1"},
			[]string{"FRESH machine", `check out the branch "wip/t1" it pushed`}, nil,
		},
		"its box was reclaimed, and it named no branch": {
			runner.Asked{Question: "q", Answer: "a"},
			[]string{"FRESH machine", "check out any work-in-progress branch it pushed"}, nil,
		},
		"its box is kept": {
			runner.Asked{Question: "q", Answer: "a", Branch: "wip/t1", BoxKept: true},
			[]string{`check out the branch "wip/t1" it pushed`}, []string{"FRESH machine"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			text := tc.asked.Reseed(provenance.NewBoundary())
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Errorf("the brief does not say %q:\n%s", want, text)
				}
			}
			for _, not := range tc.not {
				if strings.Contains(text, not) {
					t.Errorf("the brief says %q:\n%s", not, text)
				}
			}
		})
	}
}
