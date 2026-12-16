package runner_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/execstate"
	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
	"github.com/crewlet/crewlet/internal/tools"
)

// completedPhase is the durable record one phase published.
func completedPhase(t *testing.T, c *capture, ph string) *types.AgentPhaseCompleted {
	t.Helper()
	c.mu <- struct{}{}
	defer func() { <-c.mu }()
	for _, ev := range c.events {
		got, ok := events.DataAs[*types.AgentPhaseCompleted](ev)
		if ok && string(got.Phase) == ph {
			return got
		}
	}
	t.Fatalf("no %s phase was published", ph)
	return nil
}

// progressFrames is every live frame one phase published, in order.
func progressFrames(t *testing.T, c *capture, ph string) []*types.AgentTurnProgress {
	t.Helper()
	c.mu <- struct{}{}
	defer func() { <-c.mu }()
	var out []*types.AgentTurnProgress
	for _, ev := range c.events {
		got, ok := events.DataAs[*types.AgentTurnProgress](ev)
		if ok && string(got.Phase) == ph && got.RoundNum >= 0 {
			out = append(out, got)
		}
	}
	if len(out) == 0 {
		t.Fatalf("no %s frame was published", ph)
	}
	return out
}

// ceilingMeter records every charge it is handed and refuses one that does
// not fit its ceiling — recording it all the same, as the fleet's counter
// does, because the call it charges has already been made.
type ceilingMeter struct {
	countingMeter
	ceiling int
}

func (m *ceilingMeter) Spend(ctx context.Context, tokens int) (toolloop.SpendOutcome, error) {
	m.mu.Lock()
	before := 0
	for _, c := range m.seen {
		before += c
	}
	m.mu.Unlock()
	if _, err := m.countingMeter.Spend(ctx, tokens); err != nil {
		return toolloop.SpendOutcome{}, err
	}
	if before+tokens > m.ceiling {
		return toolloop.SpendOutcome{Scope: "agent", Used: before + tokens, Limit: m.ceiling}, nil
	}
	return toolloop.SpendOutcome{OK: true}, nil
}

// Refused holds what the meter has seen, as the engine's meter does: once
// nothing more fits under the ceiling, every later charge is refused, and the
// meter says so before the next call is made.
func (m *ceilingMeter) Refused(context.Context) (toolloop.SpendOutcome, bool) {
	used := 0
	for _, c := range m.charges() {
		used += c
	}
	if used < m.ceiling {
		return toolloop.SpendOutcome{}, false
	}
	return toolloop.SpendOutcome{Scope: "agent", Used: used, Limit: m.ceiling}, true
}

// Day is the day no charge names: this fake cuts none.
func (*ceilingMeter) Day() string { return "" }

// countingMeter records every charge the shared budget saw.
type countingMeter struct {
	mu   sync.Mutex
	seen []int
}

func (m *countingMeter) Spend(_ context.Context, tokens int) (toolloop.SpendOutcome, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seen = append(m.seen, tokens)
	return toolloop.SpendOutcome{OK: true}, nil
}

// Refused never holds a refusal: nothing caps this meter.
func (m *countingMeter) Refused(context.Context) (toolloop.SpendOutcome, bool) {
	return toolloop.SpendOutcome{}, false
}

// Day is the day no charge names: this fake cuts none.
func (*countingMeter) Day() string { return "" }

func (m *countingMeter) charges() []int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]int(nil), m.seen...)
}

// phasesOfKind is every phase of one kind the turn published.
func phasesOfKind(t *testing.T, c *capture, ph string) []*types.AgentPhaseCompleted {
	t.Helper()
	c.mu <- struct{}{}
	defer func() { <-c.mu }()
	var out []*types.AgentPhaseCompleted
	for _, ev := range c.events {
		if got, ok := events.DataAs[*types.AgentPhaseCompleted](ev); ok && string(got.Phase) == ph {
			out = append(out, got)
		}
	}
	return out
}

// A REVIEWER THAT ANSWERS IN PROSE AND STOPS IS ASKED AGAIN, not rescued: its
// loop finishes by `submit_review`, so the tool loop's FINISHING corrective,
// naming that tool, re-prompts it. A rescue would send the turn back for a
// whole executor run over a failure a model reliably fixes when asked again.
func TestAReviewerThatAnswersWithProseIsRePromptedRatherThanRescued(t *testing.T) {
	t.Parallel()
	prov := &scriptedProvider{review: []llmtest.Response{
		// Round 1: says something, calls nothing. Nothing forces a call
		// and some models answer-then-stop; this is that round.
		text("The work looks fine to me."),
		submitCall(t, runner.SubmitReviewTool,
			`{"decision":"done","notes":"the delivery matches the ask"}`),
	}}
	pub := newCapture()
	r, _ := buildWith(t, []phase.Entry{{Key: "default", Provider: prov}},
		buildOpts{reply: turn.NoReply(), pub: pub})

	got, err := r.Review(context.Background(), 1, turn.Work{
		Outcome: turn.OutcomeDelivered, Summary: "posted it",
	}, nil)
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	if got.Decision != phase.Done {
		t.Fatalf("decision = %q, want the one the second round submitted", got.Decision)
	}
	done := completedPhase(t, pub, "review")
	if done.RescueFired {
		t.Error("the reviewer was rescued, so the turn goes back for another executor round")
	}
	// The corrective is a round of the REVIEW phase, not a new turn.
	if done.RoundsUsed != 2 {
		t.Errorf("rounds_used = %d, want the prose round plus the corrected one", done.RoundsUsed)
	}
	// And told which tool, by name: a bare "no" sends it round the same loop.
	// The corrective opens the run after the prose one.
	var corrective string
	for _, msg := range prov.requestsFor("review")[1].Messages {
		if strings.Contains(msg.Content, runner.SubmitReviewTool) && msg.Role == llm.RoleUser {
			corrective = msg.Content
		}
	}
	if corrective == "" {
		t.Error("the reviewer was re-asked without being told which tool to call")
	}
}

// A LIVE FRAME DOES NOT RE-SEND THE PROMPT.
//
// The whole frame is republished five times a second for the length of the
// phase, so it carries no system prompt (the opening frame's alone). Past the
// queue's ceiling the publish is refused and the live row stops for the rest
// of the phase with nothing on screen saying why.
func TestALiveFrameDoesNotReSendThePrompt(t *testing.T) {
	t.Parallel()
	prov := &scriptedProvider{review: []llmtest.Response{
		text("The work looks fine to me."),
		submitCall(t, runner.SubmitReviewTool, `{"decision":"done","notes":"matches the ask"}`),
	}}
	pub := newCapture()
	r, _ := buildWith(t, []phase.Entry{{Key: "default", Provider: prov}},
		buildOpts{reply: turn.NoReply(), pub: pub})
	if _, err := r.Review(context.Background(), 1, workFor("posted it"), nil); err != nil {
		t.Fatalf("Review: %v", err)
	}

	for _, frame := range progressFrames(t, pub, "review") {
		// The prompt is sent ONCE, on the opening frame; the projection carries it.
		if frame.Prompt != "" || len(frame.PromptMessages) != 0 {
			t.Errorf("round %d re-sent the prompt", frame.RoundNum)
		}
	}
	opening := openingFrame(t, pub, "review")
	if opening.Prompt == "" || len(opening.PromptMessages) == 0 {
		t.Error("the opening frame carries no prompt, so the live row never gets one")
	}
}

// openingFrame is the update a phase publishes before its first provider call.
func openingFrame(t *testing.T, c *capture, ph string) *types.AgentTurnProgress {
	t.Helper()
	c.mu <- struct{}{}
	defer func() { <-c.mu }()
	for _, ev := range c.events {
		got, ok := events.DataAs[*types.AgentTurnProgress](ev)
		if ok && string(got.Phase) == ph && got.RoundNum < 0 {
			return got
		}
	}
	t.Fatalf("no opening frame for %s", ph)
	return nil
}

// A RESUMED RUN COUNTS THE CALLS THE TURN MADE BEFORE IT PARKED.
//
// A resume is the same turn in a fresh process with a fresh call log, and a
// write derives its operation id's repeat count from that log. Unseeded, a call
// made again after a different one would take its first copy's id and be
// answered as that copy's retry, so the resume seeds the log with the closed
// rounds and the run's bridged calls.
func TestAResumedRunCountsTheCallsItMadeBeforeItParked(t *testing.T) {
	t.Parallel()
	first := map[string]any{"summary": "first"}
	closed := []ledger.Iteration{{Iteration: 1, Calls: []ledger.Call{
		{Name: "jira_create", Args: first},
	}}}
	calls := turnctx.NewCallLog()
	r, _ := buildWith(t, []phase.Entry{{Key: "default", Provider: &scriptedProvider{}}},
		buildOpts{calls: calls, resume: &runner.Resume{
			State:  execstate.State{Version: execstate.Version, Round: 2},
			Answer: "done",
			Bridged: []runner.BridgedCall{
				{Call: ledger.Call{Name: "jira_create", Args: map[string]any{"summary": "bridged"}}},
			},
		}})
	if _, _, err := r.Resume(context.Background(), closed); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if got := calls.Ordinal("jira_create", first); got != 1 {
		t.Fatalf("after the resume the first create counts %d different creates "+
			"before it, want the bridged call's 1 — made again, it would take "+
			"the first copy's id", got)
	}
	if got := calls.Ordinal("jira_create", map[string]any{"summary": "new"}); got != 2 {
		t.Fatalf("a new create counts %d, want both the closed round's and the "+
			"bridged call's", got)
	}
}

// A COLLECTED RUN MAY CITE A DELIVERY A CLOSED ROUND MADE.
//
// The citation check reads the TURN's record ([turn.Record]): the rounds closed
// before the park, then the run's own calls. Reading only the run would refuse
// this true citation, since the prior-work ledger told the run not to make that
// delivery again.
func TestAResumedRunMayCiteADeliveryAClosedRoundMade(t *testing.T) {
	t.Parallel()
	tracker := func(t *testing.T, reg *tools.Registry) {
		t.Helper()
		if err := reg.RegisterWith(stubTool{name: "comment_on_work_item", out: "commented"},
			tools.OriginBuiltin, tools.Annotations{}, tools.DeliversTo("work")); err != nil {
			t.Fatalf("Register: %v", err)
		}
	}
	const citation = `{"outcome":"delivered","summary":"collected the run",` +
		`"deliveries":["comment_on_work_item"]}`
	closed := []ledger.Iteration{{Iteration: 1, Calls: []ledger.Call{
		{Name: "comment_on_work_item", Result: "commented"},
	}}}
	collect := func(t *testing.T, history []ledger.Iteration) turn.Work {
		t.Helper()
		var args map[string]any
		if err := json.Unmarshal([]byte(citation), &args); err != nil {
			t.Fatal(err)
		}
		r, _ := buildWith(t, []phase.Entry{{Key: "default", Provider: &scriptedProvider{}}},
			buildOpts{reply: turn.ToolReply("work"), register: tracker,
				resume: &runner.Resume{
					State:   execstate.State{Version: execstate.Version, Round: 2},
					Answer:  "done",
					Bridged: []runner.BridgedCall{{Call: ledger.Call{Name: runner.SubmitWorkTool, Args: args}}},
				}})
		w, _, err := r.Resume(context.Background(), history)
		if err != nil {
			t.Fatalf("Resume: %v", err)
		}
		return w
	}

	if w := collect(t, closed); w.Rescued || w.Outcome != turn.OutcomeDelivered {
		t.Errorf("outcome = %s (rescued %v), want the citation of the closed "+
			"round's comment accepted", w.Outcome, w.Rescued)
	}
	// The counterfactual: with no closed round behind it the same citation
	// names a comment nobody made, and is refused.
	if w := collect(t, nil); !w.Rescued {
		t.Errorf("outcome = %s, want a citation of a comment nobody made refused", w.Outcome)
	}
}

// A COLLECTED RUN MAY CITE A DELIVERY A LATE CALL MADE. The citation check reads
// the turn's record, a late call included (ledger.Call.Late): its delivery is
// the turn's, as a closed round's is, and turn.Check counts it after the
// review, so a check narrowed to the round's own calls would refuse here what
// that one accepts. Only the reviewer's reading tells the late call apart.
//
// Mutation: skip late calls in citations, and the submission is refused.
func TestAResumedRunMayCiteADeliveryALateCallMade(t *testing.T) {
	t.Parallel()
	tracker := func(t *testing.T, reg *tools.Registry) {
		t.Helper()
		if err := reg.RegisterWith(stubTool{name: "comment_on_work_item", out: "commented"},
			tools.OriginBuiltin, tools.Annotations{}, tools.DeliversTo("work")); err != nil {
			t.Fatalf("Register: %v", err)
		}
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(`{"outcome":"delivered","summary":"collected the run",`+
		`"deliveries":["comment_on_work_item"]}`), &args); err != nil {
		t.Fatal(err)
	}
	submission := runner.BridgedCall{Call: ledger.Call{Name: runner.SubmitWorkTool, Args: args}, Seq: 2, Appended: 2}
	collect := func(t *testing.T, bridged ...runner.BridgedCall) turn.Work {
		t.Helper()
		r, _ := buildWith(t, []phase.Entry{{Key: "default", Provider: &scriptedProvider{}}},
			buildOpts{reply: turn.ToolReply("work"), register: tracker,
				resume: &runner.Resume{
					State:   execstate.State{Version: execstate.Version, Round: 2},
					Answer:  "done",
					Bridged: bridged,
				}})
		w, _, err := r.Resume(context.Background(), nil)
		if err != nil {
			t.Fatalf("Resume: %v", err)
		}
		return w
	}

	late := runner.BridgedCall{Call: ledger.Call{Name: "comment_on_work_item", Result: "commented", Late: true},
		Seq: 1, Appended: 1}
	if w := collect(t, late, submission); w.Rescued || w.Outcome != turn.OutcomeDelivered {
		t.Errorf("outcome = %s (rescued %v), want the citation of the late call's comment accepted",
			w.Outcome, w.Rescued)
	}
	// The counterfactual: with no late call the same citation names a comment
	// nobody made, and is refused.
	if w := collect(t, submission); !w.Rescued {
		t.Errorf("outcome = %s, want a citation of a comment nobody made refused", w.Outcome)
	}
}
