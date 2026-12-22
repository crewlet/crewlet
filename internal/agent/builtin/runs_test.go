package builtin_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tools"
)

// sweepRuns is the runs around the sweep's run: one of the same requester
// whose title carries the sweep's words, and one of another requester's.
type sweepRuns struct{}

func (sweepRuns) Around(context.Context, string) ([]prompts.RunAround, error) {
	return []prompts.RunAround{
		{Turn: "0190f3a8-0000-7000-8000-0000000000b1", Seat: "agent-cto", OwnSeat: true, Stage: "running",
			Item: "ENG-1", SameRequester: true, Conversation: "chatlet", Branch: "logout",
			Started: time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC), Title: sweepWords + " add the logout button",
			Label: provenance.ExecutorSession("agent-cto"), TakesMessages: true},
		{Turn: "0190f3a8-0000-7000-8000-0000000000b2", Seat: "agent-cto", OwnSeat: true, Stage: "running",
			Item: "ENG-2"},
	}, nil
}

func (sweepRuns) Wait(context.Context, string, string, string, string, string) error { return nil }

// runsDesk is a desk recording the last wait, refusing as told.
type runsDesk struct {
	sweepRuns
	refuse error
	wait   []string
}

func (d *runsDesk) Wait(_ context.Context, turnID, job, target, reason, branch string) error {
	d.wait = []string{turnID, job, target, reason, branch}
	return d.refuse
}

// LIST_RUNS HANDS A TITLE OVER IN THE FENCE OF WHAT ITS TURN WAS ASKED. A run of
// the same requester is answered with its title inside the label the engine
// gave it (what another run's turn was asked, at external trust, naming its
// seat) and an envelope saying so; another requester's run carries none.
//
// Mutation: answer the title bare (unfenced-title), and this goes red.
func TestListRunsHandsATitleOverInTheFenceOfWhatItsTurnWasAsked(t *testing.T) {
	t.Parallel()
	list := builtin.NewRunTools(sweepRuns{})[0]
	b := provenance.NewBoundary()
	got, err := list.CallForTurn(t.Context(), &turnctx.Turn{RunID: "0190f3a8-0000-7000-8000-0000000000a1",
		Boundary: b}, nil)
	if err != nil || got.Failed {
		t.Fatalf("list_runs = %+v, %v", got, err)
	}
	fences := provenance.Fences(got.Output, b)
	if len(fences) != 1 || !strings.Contains(fences[0], sweepWords) ||
		!strings.Contains(fences[0], "source=executor_session") || !strings.Contains(fences[0], "trust=external") {
		t.Errorf("the title is not in one fence of what its turn was asked: %q\n%s", fences, got.Output)
	}
	var answer struct {
		Runs []struct {
			Title         string `json:"title"`
			SameRequester bool   `json:"same_requester"`
		} `json:"runs"`
		Provenance json.RawMessage `json:"provenance"`
	}
	if err := json.Unmarshal([]byte(got.Output), &answer); err != nil || len(answer.Runs) != 2 ||
		answer.Runs[1].Title != "" || len(answer.Provenance) == 0 {
		t.Errorf("list_runs answered %s (%v)", got.Output, err)
	}
}

// THE WAIT TOOL ACTS ONLY FOR AN EXECUTOR'S RUN AND HOLDS ITS ARGUMENTS. A
// call naming no run's job is refused as unavailable before the engine is
// asked; a reason past its bound is refused, never cut, and a wait needs one;
// the engine's refusal is said as it words it, under its class.
//
// Mutation: cut a long reason to fit, and this goes red.
func TestTheWaitToolActsOnlyForAnExecutorsRunAndHoldsItsArguments(t *testing.T) {
	t.Parallel()
	desk := &runsDesk{}
	wait := builtin.NewRunTools(desk)[1]
	turn := &turnctx.Turn{RunID: "0190f3a8-0000-7000-8000-0000000000a1"}
	job := turnctx.WithJob(t.Context(), "job-1")
	target := "0190f3a8-0000-7000-8000-0000000000b1"
	if got, _ := wait.CallForTurn(t.Context(), turn, map[string]any{"turn_id": target, "reason": "its branch first"}); tools.RefusalOf(got) != tools.RefusalUnavailable {
		t.Errorf("a wait with no job answered %+v", got)
	}
	long := strings.Repeat("a", sandbox.MaxRunWaitReasonBytes+1)
	if got, _ := wait.CallForTurn(job, turn, map[string]any{"turn_id": target, "reason": long}); !got.Failed || desk.wait != nil {
		t.Errorf("a reason past its bound answered %+v, and reached the engine: %v", got, desk.wait != nil)
	}
	if got, _ := wait.CallForTurn(job, turn, map[string]any{"turn_id": target}); !got.Failed || desk.wait != nil {
		t.Errorf("a wait with no reason answered %+v", got)
	}
	if got, _ := wait.CallForTurn(job, turn, map[string]any{"turn_id": target, "reason": "its branch first"}); got.Failed ||
		desk.wait[2] != target || desk.wait[3] != "its branch first" {
		t.Errorf("a wait answered %+v, filed %v", got, desk.wait)
	}
	desk.wait = nil
	desk.refuse = &builtin.RunRefused{Reason: builtin.RunRefusedRequester, Said: "it works for another requester"}
	got, _ := wait.CallForTurn(job, turn, map[string]any{"turn_id": target, "reason": "its branch first"})
	if tools.RefusalOf(got) != tools.RefusalForbidden || got.Output != "it works for another requester" {
		t.Errorf("the engine's refusal is said as %+v", got)
	}
}
