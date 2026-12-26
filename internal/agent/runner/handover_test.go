package runner_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/execstate"
	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/providers/llm"
)

// A HAND-OVER IS HELD TO A RUN THAT CAN TAKE THE WORK WHILE THE RUN CAN STILL CARRY ON,
// whatever the turn owes: a pickup with nothing typed on its item too. The engine is
// asked of the run named, by its turn id or as the seat's run goes by in a meet, and
// its refusal is the run's to read. Naming nobody, or naming a run beside an outcome
// that keeps the work, asks nothing and is refused.
//
// Mutations: take a hand-over unasked, ask by the name as it was spelled, hold a
// pickup's to a typed answer, or drop either of readWork's two refusals, and a case
// goes red.
func TestAHandOverIsHeldToARunThatCanTakeTheWork(t *testing.T) {
	t.Parallel()
	pickup := turn.ToolReply("")
	pickup.Item = "w-1"
	for name, tc := range map[string]struct {
		reply turn.Reply
		args  map[string]any
		says  error
		none  bool
		asked []string
		want  string
	}{
		"by its turn id": {args: map[string]any{"outcome": "handed_over", "handed_to": " run-2 "},
			asked: []string{"run-2"}},
		"by its name in a meet": {args: map[string]any{"outcome": "handed_over", "handed_to": "cto/run-2"},
			asked: []string{"run-2"}},
		"of a pickup, with nothing typed on its item": {reply: pickup,
			args: map[string]any{"outcome": "handed_over", "handed_to": "run-2"}, asked: []string{"run-2"}},
		"another seat's run": {args: map[string]any{"outcome": "handed_over", "handed_to": "cmo/run-2"},
			says: errors.New("cmo/run-2 cannot take this work over"), asked: []string{"cmo/run-2"},
			want: "cmo/run-2 cannot take this work over"},
		"a run that cannot": {args: map[string]any{"outcome": "handed_over", "handed_to": "run-2"},
			says: errors.New("run-2 waits for a person's answer"), asked: []string{"run-2"},
			want: "run-2 waits for a person's answer"},
		"of a run that hands nothing over": {none: true,
			args: map[string]any{"outcome": "handed_over", "handed_to": "run-2"}, want: "stays with it"},
		"naming nobody": {args: map[string]any{"outcome": "handed_over"}, want: "handed_over needs handed_to"},
		"naming a run beside an outcome that keeps the work": {
			args: map[string]any{"outcome": "blocked", "evidence": "run-2 is on it", "handed_to": "run-2"},
			want: "submit handed_over to give it away"},
		"another outcome": {args: map[string]any{"outcome": "blocked", "evidence": "the repo is down"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var asked []string
			opts := buildOpts{reply: tc.reply, handOver: func(_ context.Context, to string) error {
				asked = append(asked, to)
				return tc.says
			}, answer: func(context.Context, turn.Reply) (types.PickupAnswer, error) {
				return types.PickupUnanswered, nil
			}}
			if tc.none {
				opts.handOver = nil
			}
			r, _ := buildWith(t, []phase.Entry{{Key: "default", Provider: &scriptedProvider{}}}, opts)
			reopened, err := r.ReopenAgentRun(t.Context(), execstate.State{Version: execstate.Version, Round: 1,
				ActiveTools: []string{"slack_post"}}, nil, nil, nil, false)
			if err != nil {
				t.Fatalf("ReopenAgentRun: %v", err)
			}
			tc.args["summary"] = "the other run is on the same page"
			res, err := reopened.Surface.Execute(t.Context(), llm.ToolCall{Name: runner.SubmitWorkTool, Arguments: tc.args})
			if err != nil {
				t.Fatalf("submit_work: %v", err)
			}
			if res.Failed != (tc.want != "") || !strings.Contains(res.Output, tc.want) {
				t.Errorf("failed = %v, output = %q; want a refusal saying %q, or none where that is empty",
					res.Failed, res.Output, tc.want)
			}
			if !slices.Equal(asked, tc.asked) {
				t.Errorf("the engine was asked of %q, want %q", asked, tc.asked)
			}
		})
	}
}

// A HAND-OVER IS COLLECTED AS THE RUN MADE IT, naming the run the engine was asked of
// then: that run may have ended since, and its work given back, which the ending sees
// to. Asked again here, the round would collect as one that submitted nothing, and the
// turn go on with work another run was given.
//
// Mutation: hold the replay to the live check too, or keep the name as it was spelled,
// and this goes red.
func TestAHandOverIsCollectedAsTheRunMadeIt(t *testing.T) {
	t.Parallel()
	r, _ := buildWith(t, []phase.Entry{{Key: "default", Provider: &scriptedProvider{}}}, buildOpts{
		handOver: func(context.Context, string) error { return errors.New("run-2 is over") },
		resume: &runner.Resume{State: execstate.State{Version: execstate.Version, Round: 1}, Answer: "handed it over",
			Bridged: []runner.BridgedCall{{Call: ledger.Call{Name: runner.SubmitWorkTool, Args: map[string]any{
				"outcome": "handed_over", "handed_to": "cto/run-2", "summary": "the other run is on the same page"}}}}},
	})
	w, _, err := r.Resume(t.Context(), nil)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if w.Outcome != turn.OutcomeHandedOver || w.HandedTo != "run-2" || w.Rescued {
		t.Errorf("the round is collected as %q to %q, rescued %v; want the hand-over to run-2", w.Outcome, w.HandedTo,
			w.Rescued)
	}
}
