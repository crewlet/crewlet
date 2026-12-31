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
// whose title carries the sweep's words, one of its seat for another requester,
// and another seat's for another requester, on an item so titled.
type sweepRuns struct{}

func (sweepRuns) Around(context.Context, *turnctx.Turn) ([]prompts.RunAround, error) {
	return []prompts.RunAround{
		{Turn: "0190f3a8-0000-7000-8000-0000000000b1", Seat: "agent-cto", OwnSeat: true, Stage: "running",
			Item: "ENG-1", SameRequester: true, Conversation: "chatlet", Branch: "logout",
			Started: time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC), Title: sweepWords + " add the logout button",
			Label: provenance.ExecutorSession("agent-cto"), TakesMessages: true},
		{Turn: "0190f3a8-0000-7000-8000-0000000000b2", Seat: "agent-cto", OwnSeat: true, Stage: "running",
			Item: "ENG-2", ForKind: "seat", For: "bob", Label: provenance.ExecutorSession("agent-cto")},
		{Turn: "0190f3a8-0000-7000-8000-0000000000b3", Seat: "agent-qa", Stage: "running", Item: "ENG-1",
			ItemTitle: sweepWords, Relation: prompts.RelationSameTopLevelItem, Title: "qa's plan",
			Conversation: "chatlet", Branch: "plan", ForKind: "seat", For: "bob"},
	}, nil
}

// Sessions is a run of the seat asked for, for the caller's requester, and a session it ended
// for another's, each on a task whose title carries the sweep's words.
func (sweepRuns) Sessions(_ context.Context, _ *turnctx.Turn, seat string) ([]prompts.RunAround, error) {
	return []prompts.RunAround{
		{Turn: "0190f3a8-0000-7000-8000-0000000000c1", Seat: seat, Stage: "running", Item: "ENG-7",
			ItemTitle: sweepWords, SameRequester: true, Title: sweepWords, Label: provenance.ExecutorSession(seat),
			TakesMessages: true},
		{Turn: "0190f3a8-0000-7000-8000-0000000000c2", Seat: seat, Item: "ENG-8", ItemTitle: sweepWords,
			Ended: time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC), Title: "bob's plan", ForKind: "seat", For: "bob"},
	}, nil
}

func (sweepRuns) Wait(context.Context, string, string, string, string, string) error { return nil }

// runsDesk is a desk recording the last wait and the seat last listed, refusing as told.
type runsDesk struct {
	sweepRuns
	refuse error
	wait   []string
	listed string
}

func (d *runsDesk) Sessions(ctx context.Context, turn *turnctx.Turn, seat string) ([]prompts.RunAround, error) {
	d.listed = seat
	if d.refuse != nil {
		return nil, d.refuse
	}
	return d.sweepRuns.Sessions(ctx, turn, seat)
}

func (d *runsDesk) Wait(_ context.Context, turnID, job, target, reason, branch string) error {
	d.wait = []string{turnID, job, target, reason, branch}
	return d.refuse
}

// LIST_RUNS HANDS A TITLE OVER IN THE FENCE OF WHAT ITS TURN WAS ASKED. A run is
// answered with its title inside the label the engine gave it (what another
// run's turn was asked, at external trust, naming its seat) and an envelope
// saying so; one of the caller's seat says whom it works for, a title or none;
// another seat's for another requester carries neither.
//
// Mutations: answer the title bare (unfenced-title), withhold whom an own run
// works for, or hand over another seat's, and this goes red.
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
			WorksFor      string `json:"works_for"`
			Branch        string `json:"branch"`
		} `json:"runs"`
		Provenance json.RawMessage `json:"provenance"`
	}
	if err := json.Unmarshal([]byte(got.Output), &answer); err != nil || len(answer.Runs) != 3 ||
		answer.Runs[1].WorksFor != "bob" || len(answer.Provenance) == 0 {
		t.Fatalf("list_runs answered %s (%v)", got.Output, err)
	}
	if qa := answer.Runs[2]; qa.Title != "" || qa.WorksFor != "" || qa.Branch != "" {
		t.Errorf("another seat's run for another requester is answered as %+v", qa)
	}
}

// untitledRun is a desk whose one run around is the seat's own, for somebody else, with
// no title, and whose one session of a colleague is told by its task's title alone.
type untitledRun struct{ sweepRuns }

func (untitledRun) Sessions(_ context.Context, _ *turnctx.Turn, seat string) ([]prompts.RunAround, error) {
	return []prompts.RunAround{{Turn: "0190f3a8-0000-7000-8000-0000000000c2", Seat: seat, Item: "ENG-8",
		ItemTitle: "The rollout plan", ForKind: "seat", For: "bob"}}, nil
}

func (untitledRun) Around(context.Context, *turnctx.Turn) ([]prompts.RunAround, error) {
	return []prompts.RunAround{{Turn: "0190f3a8-0000-7000-8000-0000000000b2", Seat: "agent-cto", OwnSeat: true,
		Stage: "launching", ForKind: "seat", For: "bob", Label: provenance.ExecutorSession("agent-cto")}}, nil
}

// WHOM A RUN WORKS FOR IS ANSWERED UNDER ITS LABEL, A TITLE BESIDE IT OR NOT:
// the name is one somebody chose, so an answer whose runs carry no title still
// says whose words it holds. So is a colleague's session told by its task alone, whose
// title is somebody's.
//
// Mutations: label the answer by its titles alone, or leave a task's title unnamed, and
// list_runs refuses here.
func TestListRunsLabelsWhomARunWorksForWithNoTitle(t *testing.T) {
	t.Parallel()
	turn, _ := readerTurn(t)
	turn.RunID = "0190f3a8-0000-7000-8000-0000000000a1"
	for _, c := range []struct {
		name, holds string
		args        map[string]any
	}{
		{name: "whom a run works for", holds: `"works_for": "bob"`},
		{name: "a task's title", holds: `"work_item_title": "The rollout plan"`, args: map[string]any{"handle": "agent-ceo"}},
	} {
		got, err := builtin.NewRunTools(untitledRun{})[0].CallForTurn(t.Context(), turn, c.args)
		if err != nil || got.Failed || !strings.Contains(got.Output, c.holds) ||
			!strings.Contains(got.Output, `"provenance"`) {
			t.Errorf("%s: list_runs = %+v, %v; want %s under a label", c.name, got, err, c.holds)
		}
	}
}

// LIST_RUNS WITH A COLLEAGUE'S HANDLE ANSWERS THEIR SESSIONS: what each is on, and when one
// ended, with what was asked of it only where it works for the caller's requester, and a
// task's title as a name somebody wrote. A person keeps none, the caller's own seat is
// listed without a handle, and the engine's refusal is said as it words it.
//
// Mutations, each red: answer the runs around the caller whatever the handle; hand over
// another requester's words; or ask the engine about a person or the caller's own seat.
func TestListRunsWithAHandleAnswersAColleaguesSessions(t *testing.T) {
	t.Parallel()
	turn, b := readerTurn(t)
	turn.RunID = "0190f3a8-0000-7000-8000-0000000000a1"
	desk := &runsDesk{}
	list := builtin.NewRunTools(desk)[0]
	got, err := list.CallForTurn(t.Context(), turn, map[string]any{"handle": "agent-ceo"})
	var answer struct {
		Runs []struct {
			Turn          string `json:"turn_id"`
			Seat          string `json:"seat"`
			Stage         string `json:"stage"`
			WorkItemTitle string `json:"work_item_title"`
			WorksFor      string `json:"works_for"`
			Ended         string `json:"ended"`
			Title         string `json:"title"`
		} `json:"runs"`
		Provenance json.RawMessage `json:"provenance"`
	}
	if err != nil || got.Failed || json.Unmarshal([]byte(got.Output), &answer) != nil || len(answer.Runs) != 2 ||
		desk.listed != "agent-ceo" || len(answer.Provenance) == 0 {
		t.Fatalf("list_runs of agent-ceo answered %s (%v), asking for %q", got.Output, err, desk.listed)
	}
	running, ended := answer.Runs[0], answer.Runs[1]
	if fences := provenance.Fences(got.Output, b); len(fences) != 1 || running.Seat != "agent-ceo" ||
		running.Stage != "running" || running.Ended != "" || running.WorkItemTitle == "" {
		t.Errorf("their run is answered as %+v, its words in %d fences, want one", running, len(fences))
	}
	if ended.Stage != "ended" || ended.Ended != "2026-12-20T09:00:00Z" || ended.WorkItemTitle == "" ||
		ended.Title != "" || ended.WorksFor != "" {
		t.Errorf("their ended session for another requester is answered as %+v", ended)
	}

	desk.listed = ""
	for name, handle := range map[string]string{"a person": "founder", "the caller's own seat": "agent-cto",
		"nobody": "agent-nobody"} {
		if got, _ := list.CallForTurn(t.Context(), turn, map[string]any{"handle": handle}); !got.Failed || desk.listed != "" {
			t.Errorf("list_runs of %s answered %q, asking the engine for %q", name, got.Output, desk.listed)
		}
	}
	desk.refuse = &builtin.RunRefused{Reason: builtin.RunRefusedUnreachable, Said: "your seat may not call them"}
	got, _ = list.CallForTurn(t.Context(), turn, map[string]any{"handle": "agent-ceo"})
	if tools.RefusalOf(got) != tools.RefusalForbidden || got.Output != "your seat may not call them" {
		t.Errorf("the engine's refusal is said as %+v", got)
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
