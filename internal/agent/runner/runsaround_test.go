package runner_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/execstate"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/toolname"
	"github.com/crewlet/crewlet/internal/tools"
)

// aroundRuns is runs in flight around a run, as the engine would read them.
type aroundRuns struct {
	around []prompts.RunAround

	// meanwhile is what [aroundRuns.Meanwhile] answers, for the mark it is asked
	// after; nil for no turn ended.
	meanwhile func(briefed int64) (prompts.Meanwhile, error)
}

func (a aroundRuns) Around(context.Context, *turnctx.Turn) ([]prompts.RunAround, error) {
	return a.around, nil
}

func (a aroundRuns) Meanwhile(_ context.Context, _ string, briefed int64) (prompts.Meanwhile, error) {
	if a.meanwhile == nil {
		return prompts.Meanwhile{}, nil
	}
	return a.meanwhile(briefed)
}

func (aroundRuns) Tools() []tools.Callable {
	return []tools.Callable{stubTool{name: toolname.ListRuns}, stubTool{name: toolname.WaitForRun}}
}

// A LAUNCH LISTS THE RUNS AROUND IT, AND OFFERS THEIR TOOLS, ONLY WHEN THERE ARE
// SOME. A run launched beside its seat's other runs reads them in its brief,
// one line each, and is offered list_runs and wait_for_run on its surface; a
// run alone is told nothing of other runs and offered neither, though its
// surface holds them for a rebuild to find. One that may call a colleague into a
// meet is offered list_runs alone, which lists that colleague's sessions.
//
// Mutation: offer the two whatever the read found (always-offered), list an empty
// section, offer a wait with nothing to wait for, or leave a run that may call a
// colleague without list_runs, and this goes red.
func TestALaunchListsTheRunsAroundItAndOffersTheirToolsOnlyWhenThereAreSome(t *testing.T) {
	t.Parallel()
	entries := []phase.Entry{{Key: "default", Provider: &scriptedProvider{}}}
	beside := []prompts.RunAround{{Turn: "t-2", Seat: "cto", OwnSeat: true, Stage: "running", SameRequester: true,
		Title: "add the logout button", Label: provenance.ExecutorSession("cto"), TakesMessages: true}}
	for name, tc := range map[string]struct {
		around      []prompts.RunAround
		calls       bool
		lists, wait bool
	}{
		"alone":                        {},
		"alone, free to call":          {calls: true, lists: true},
		"beside another":               {around: beside, lists: true, wait: true},
		"beside another, free to call": {around: beside, calls: true, lists: true, wait: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, req := launch(t, entries, buildOpts{runs: aroundRuns{around: tc.around}, meets: meetsDesk{may: tc.calls}},
				1, "", nil)
			listed, some := strings.Contains(req.Brief, "## Other runs in flight around this one"), tc.around != nil
			if listed != some || some && !strings.Contains(req.Brief, "add the logout button") {
				t.Errorf("the brief lists the runs around it %v, want %v:\n%s", listed, some, req.Brief)
			}
			active := req.Surface.Active()
			for tool, offered := range map[string]bool{toolname.ListRuns: tc.lists, toolname.WaitForRun: tc.wait} {
				if slices.Contains(active, tool) != offered {
					t.Errorf("%s is offered %v, want %v: %v", tool, !offered, offered, active)
				}
				if _, held := req.Surface.Universe().Lookup(tool); !held {
					t.Errorf("the surface holds no %s for a rebuild to find", tool)
				}
			}
		})
	}
}

// A WAITED RUN'S ACCOUNT IS TOLD IN ITS FENCE. A run the engine answers once
// the run it waited for left is told, in its own session and on a fresh
// machine alike, what it stopped to wait for, how that run left and what it
// pushed in the engine's words, and its reviewer's account only inside the
// fence of what a kept session holds, never as a person's answer.
//
// Mutation: hand the reviewer's account unfenced (bare-report), or tell the
// wait as an answered question, and this goes red.
func TestAWaitedRunsAccountIsToldInItsFence(t *testing.T) {
	t.Parallel()
	b := provenance.NewBoundary()
	asked := runner.Asked{Question: "Waiting for another run: it pushes the branch first", Branch: "login",
		BoxKept: true, Answer: "The run you waited for left its seat: ended.",
		Waited: &types.RunWaited{Turn: "run-t", Seat: "swe", Left: types.RunLeftEnded, Outcome: "completed",
			Report: "landed the logout button", Pushed: types.RunPushedSome, Refs: []string{"acme/app refs/heads/logout"}}}
	for name, said := range map[string]string{"continued": asked.Continuation(b), "reseeded": asked.Reseed(b)} {
		for _, want := range []string{"it pushes the branch first", "Run `run-t` of swe ended: completed.",
			`It pushed "acme/app refs/heads/logout".`} {
			if !strings.Contains(said, want) {
				t.Errorf("%s: the account does not say %q:\n%s", name, want, said)
			}
		}
		if strings.Contains(said, "answered") {
			t.Errorf("%s: the wait is told as an answered question:\n%s", name, said)
		}
		fences := provenance.Fences(said, b)
		if len(fences) != 1 || !strings.Contains(fences[0], "landed the logout button") ||
			!strings.Contains(fences[0], "source=executor_session") {
			t.Errorf("%s: the reviewer's account is not one fence of a kept session's: %q", name, fences)
		}
	}
}

// A CARRIED-ON RUN IS TOLD WHAT ITS SEAT DID MEANWHILE, ONCE. A session that holds
// the run's last brief is told only the turns ended after it; one restored from an
// earlier job's capture never read that brief and is told every one since the turn
// began; and the run parks with the position its brief told through, so the next
// begins there. A read that failed tells nothing and leaves the position.
//
// Mutation: tell every session the turns since the last brief alone, or every one
// all of them, or move the position on a failed read, and a case goes red.
func TestACarriedOnRunIsToldWhatItsSeatDidMeanwhileOnce(t *testing.T) {
	t.Parallel()
	turn := func(position int64, ask string) prompts.SeatTurn {
		return prompts.SeatTurn{TurnEnding: prompts.TurnEnding{Turn: ask, Outcome: "completed", Ask: ask},
			ForKind: "seat", For: "bob", SameConversation: true, Position: position}
	}
	read := func(briefed int64) (prompts.Meanwhile, error) {
		return prompts.Meanwhile{Turns: []prompts.SeatTurn{turn(5, "told before"), turn(15, "ended since")},
			Total: 2, Unbriefed: 1, Briefed: briefed, Through: 20}, nil
	}
	failed := func(int64) (prompts.Meanwhile, error) { return prompts.Meanwhile{}, errors.New("no log") }
	for path, carry := range paths {
		for name, tc := range map[string]struct {
			last          int64
			read          func(int64) (prompts.Meanwhile, error)
			before, since bool
			through       int64
		}{
			"the last job's session": {last: 1, read: read, since: true, through: 20},
			"an older capture":       {last: 2, read: read, before: true, since: true, through: 20},
			"an unread log":          {last: 1, read: failed, through: 10},
		} {
			t.Run(path+"/"+name, func(t *testing.T) {
				t.Parallel()
				r, req := guarded{basis: keptBasis, state: execstate.State{EndedThrough: 10}, carry: carry,
					prep: func(r *runner.Resume) { r.Run.LaunchSeq = tc.last },
					runs: aroundRuns{meanwhile: tc.read}}.relaunched(t)
				if req.Session == nil {
					t.Fatal("the relaunch continues no kept session")
				}
				told := keptHanded(req.Session).brief
				if strings.Contains(told, "told before") != tc.before || strings.Contains(told, "ended since") != tc.since {
					t.Errorf("the session is told the turn before its last brief %v and the one since %v, want %v and %v:\n%s",
						strings.Contains(told, "told before"), strings.Contains(told, "ended since"), tc.before, tc.since, told)
				}
				if tc.since != strings.Contains(req.Brief, "told before") {
					t.Errorf("a session of the round's own is told every turn %v, want %v", !tc.since, tc.since)
				}
				if parked, _ := r.Suspended(); parked.State.EndedThrough != tc.through {
					t.Errorf("the run parks told through %d, want %d", parked.State.EndedThrough, tc.through)
				}
			})
		}
	}
}

// A CARRIED-ON RUN REACHES THE RUNS AROUND IT NOW: its brief lists them and it is
// offered their tools, though it was launched alone.
//
// Mutation: offer a relaunch only what its launch was offered, and this goes red.
func TestACarriedOnRunReachesTheRunsAroundItNow(t *testing.T) {
	t.Parallel()
	_, req := guarded{basis: keptBasis, prep: noRestart, carry: func(r *runner.Resume) {
		r.Asked = &runner.Asked{Question: "Waiting for another run: it pushes first", BoxKept: true,
			Answer: "The run you waited for left its seat: ended.",
			Waited: &types.RunWaited{Turn: "run-t", Seat: "cto", Left: types.RunLeftEnded, Outcome: "completed"}}
	}, runs: aroundRuns{around: []prompts.RunAround{{Turn: "t-2", Seat: "cto", OwnSeat: true, Stage: "running",
		SameRequester: true, Title: "add the logout button", Label: provenance.ExecutorSession("cto")}}}}.relaunched(t)
	if req.Session == nil || !strings.Contains(keptHanded(req.Session).brief, "add the logout button") {
		t.Error("the carried-on session is not told of the run beside it")
	}
	for _, tool := range []string{toolname.ListRuns, toolname.WaitForRun} {
		if !slices.Contains(req.Surface.Active(), tool) {
			t.Errorf("a run carried on beside another is not offered %s", tool)
		}
	}
}

// EVERY RECORD OF A RUN THAT GOES ON SAYS WHAT IT HOLDS OF ITS AGENT'S EMAILS BY WHAT IT IS TOLD AS IT DOES, the one with
// that brief first: told of a turn that read an email it has that turn's words, and whoever may not read the email is shown
// every such record without its own.
//
// Mutations, each red: leave the turns' emails off what the run holds; or publish its brief by what it held before.
func TestARunToldOfATurnThatReadAnEmailSaysSoFromItsBriefOn(t *testing.T) {
	t.Parallel()
	const thread = executorkeep.EmailHeld("email:018f3a3a-0000-7000-8000-000000000001")
	for path, carry := range paths {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			pub := newCapture()
			r, _ := guarded{basis: keptBasis, state: execstate.State{EndedThrough: 10}, carry: carry, pub: pub,
				prep: func(r *runner.Resume) { r.Run.LaunchSeq = 1 },
				runs: aroundRuns{meanwhile: func(briefed int64) (prompts.Meanwhile, error) {
					return prompts.Meanwhile{Turns: []prompts.SeatTurn{{TurnEnding: prompts.TurnEnding{Turn: "t-2",
						Outcome: "completed", Ask: "answered her offer"}, SameConversation: true, Position: 15}},
						Total: 1, Unbriefed: 1, Briefed: briefed, Through: 20, Emails: thread}, nil
				}}}.relaunched(t)
			if got := r.EmailsHeld(); got != thread {
				t.Errorf("the run says that it holds %q, want %q", got, thread)
			}
			pub.mu.Lock()
			defer pub.mu.Unlock()
			told := false
			for _, ev := range pub.events {
				raw, err := json.Marshal(ev)
				if err != nil {
					t.Fatal(err)
				}
				if told = told || strings.Contains(string(raw), "answered her offer"); told && ev.Emails != thread {
					t.Errorf("%s says that its turn held %q of its agent's emails, want %q", ev.Type, ev.Emails, thread)
				}
			}
			if !told {
				t.Errorf("no record of %d has the brief that tells of the turn, so this proves nothing", len(pub.events))
			}
		})
	}
}
