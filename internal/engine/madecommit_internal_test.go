package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// boxedRuns is a run store that lists each run in the box named for it, on the
// node its launch says.
type boxedRuns struct {
	sandbox.PendingStore
	boxes, nodes map[string]string
}

func (s boxedRuns) ListActiveForSeat(ctx context.Context, handle string) ([]sandbox.PendingRun, error) {
	runs, err := s.PendingStore.ListActiveForSeat(ctx, handle)
	for i, run := range runs {
		runs[i].SandboxID, runs[i].Placement = s.boxes[run.TurnID], string(sandbox.Direct)
		runs[i].LaunchNode = s.nodes[run.TurnID]
	}
	return runs, err
}

// A FAILED CHECK REACHES THE RUN WHOSE BOX MADE THE COMMIT, before one that only
// wrote where it happened, whatever another box said or failed to say. Where no
// box says it made it, or two do, it goes to the run that wrote there or else to a
// turn of its own: never dropped, and held up no longer than the boxes are given.
// They are asked once, however often the inbox is read.
//
// Mutation: take the first of two makers, let a box that did not answer hide the
// maker, ask on every read or without a bound, ask though a run's own conversation
// names it, or not though that run waits on a person, for another run or, at the cap,
// on its own call, or rank what a run wrote first, and a case goes red.
func TestAFailedCheckReachesTheRunWhoseBoxMadeTheCommit(t *testing.T) {
	t.Parallel()
	const commit, did = "4a6357db00000000000000000000000000000000", "A workflow run you triggered has FAILED."
	made := func(context.Context, string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
		return sandbox.ExecResult{Stdout: strings.Repeat("0", 40) + " " + commit + " a <a@example.com> 1 +0000\tcommit: mine\n"}, nil
	}
	none := func(context.Context, string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
		return sandbox.ExecResult{}, nil
	}
	fetched := func(context.Context, string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
		moved := strings.Repeat("0", 40) + " " + commit + " a <a@example.com> 1 +0000\t"
		return sandbox.ExecResult{Stdout: moved + "fetch -q origin: storing head\n" + moved + "checkout: moving from main to feat\n"}, nil
	}
	silent := func(context.Context, string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
		return sandbox.ExecResult{}, errors.New("the box did not answer")
	}
	type answer = func(context.Context, string, sandbox.ExecOptions) (sandbox.ExecResult, error)
	for name, c := range map[string]struct {
		one, two     answer
		conversation string
		wrote        string // the run that wrote where it happened
		pause, gone  bool   // the second run's box
		state        string // what the first run does, working where empty
		full         bool   // the seat is at its cap
		elsewhere    string // the node the second run's box is on
		want         string // the run it reaches
		asked        int32
	}{
		"the first made it":                             {one: made, two: none, want: "run-1", asked: 2},
		"the second made it, the first fetched it":      {one: fetched, two: made, want: "run-2", asked: 2},
		"the second made it, the first wrote there":     {one: fetched, two: made, wrote: "run-1", want: "run-2", asked: 2},
		"the first made it, the second did not answer":  {one: made, two: silent, want: "run-1", asked: 2},
		"the first made it, the second's box is paused": {one: made, two: made, pause: true, want: "run-1", asked: 1},
		"the first made it, the second's box is gone":   {one: made, two: made, gone: true, want: "run-1", asked: 1},
		"the first made it, the second on another node": {one: made, two: made, elsewhere: "node-b", want: "run-1", asked: 1},
		"both made it":                            {one: made, two: made, asked: 2},
		"both made it, the second wrote there":    {one: made, two: made, wrote: "run-2", want: "run-2", asked: 2},
		"neither made it":                         {one: none, two: fetched, asked: 2},
		"neither made it, the first wrote there":  {one: none, two: none, wrote: "run-1", want: "run-1", asked: 2},
		"no box answered":                         {one: silent, two: silent, asked: 2},
		"no box answered, the second wrote there": {one: silent, two: silent, wrote: "run-2", want: "run-2", asked: 2},
		"a box is gone and the first wrote there": {one: none, two: made, gone: true, wrote: "run-1", want: "run-1", asked: 1},
		"it is in a run's own conversation":       {one: none, two: made, conversation: "chat:C1", want: "run-1"},
		"it is in the conversation of a run that asks": {one: none, two: made, conversation: "chat:C1",
			state: runAsksPerson, want: "run-2", asked: 1},
		"it is in the conversation of a run that waits for another": {one: none, two: made, conversation: "chat:C1",
			state: runAwaitsRun, want: "run-2", asked: 1},
		"it is in the conversation of a run that asked to wait for another": {one: none, two: made,
			conversation: "chat:C1", state: runAskedForRun, want: "run-2", asked: 2},
		"it is in the conversation of a run on its own call": {one: none, two: made, conversation: "chat:C1",
			state: runAwaitsCall},
		"it is in the conversation of a run on its own call, at the cap": {one: none, two: made,
			conversation: "chat:C1", state: runAwaitsCall, full: true, want: "run-2", asked: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newChartRig(t)
			r.startRun(t, "run-2", "chat:C2")
			provider := sandbox.NewFakeProvider()
			manager, err := sandbox.NewManager(sandbox.ManagerOptions{
				Providers: map[sandbox.Placement]sandbox.Provider{sandbox.Direct: provider},
				Runners:   map[string]sandbox.Runner{"claude-code": sandbox.NewFakeRunner("claude-code")},
			})
			if err != nil {
				t.Fatal(err)
			}
			coordinator, err := sandbox.NewCoordinator(sandbox.CoordinatorOptions{
				Fleet: unmeasuredFleet, Answers: testAnswers(), Queue: r.q, Pending: r.store, Manager: manager,
				Resume: nilResumer{}, Audience: nobodyAudience{}, Node: "n1", Pushes: noPushes{},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(coordinator.Stop)
			r.e.sandbox.Store(&sandboxRuntime{pending: r.store, coordinator: coordinator})
			var asked atomic.Int32
			boxes := map[string]string{}
			for turn, says := range map[string]answer{"run-1": c.one, "run-2": c.two} {
				made, err := provider.Create(ctx, sandbox.Spec{})
				if err != nil {
					t.Fatal(err)
				}
				box := made.(*sandbox.FakeSandbox)
				box.ExecFunc = func(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
					asked.Add(1)
					//fixedwait:measure a slow machine only shortens what is left, so it fails nothing
					if by, ok := ctx.Deadline(); !ok || time.Until(by) > findMakerTimeout {
						t.Errorf("a box is asked until %v, want %v at most", by, findMakerTimeout)
					}
					return says(ctx, cmd, opts)
				}
				if boxes[turn] = box.ID(); turn == "run-2" && c.pause {
					if err := box.Pause(ctx); err != nil {
						t.Fatal(err)
					}
				}
			}
			if c.gone {
				boxes["run-2"] = "no-such-box"
			}
			r.putIn(t, "run-1", c.state, "run-2")
			if c.full {
				r.recount(t, "run-2")
			}
			r.runs.store = boxedRuns{PendingStore: r.store, boxes: boxes, nodes: map[string]string{"run-2": c.elsewhere}}
			conversation := c.conversation
			if conversation == "" {
				conversation = "github:run:9"
			}
			if c.wrote != "" {
				r.wroteIn(t, c.wrote, conversation)
			}
			ev := events.New(types.ExternalNotification{NotificationSource: "github", SourceEventType: "workflow_run.failed",
				Sender: "swe", Addressed: true, Writer: &types.NotificationWriter{Kind: iam.ActorAgent, Seat: "swe"},
				Happened: notify.HappeningAt(commit, did, types.NotificationFact{Label: "Workflow", Value: "ci"})},
				events.TraceContext{})
			ev.Payload = map[string]any{notify.ConversationField: conversation, notify.PartitionField: conversation}
			if err := r.q.Publish(ctx, r.subject, ev); err != nil {
				t.Fatal(err)
			}
			memo := newRouteMemo()
			for range 2 {
				r.e.routeSeat(ctx, "swe", r.subject, r.group, memo)
			}
			for _, turn := range []string{"run-1", "run-2"} {
				want := 0
				if turn == c.want {
					want = 1
				}
				if got := r.heldBy(t, turn); got != want {
					t.Errorf("%s holds %d messages, want %d", turn, got, want)
				}
			}
			if got := asked.Load(); got != c.asked {
				t.Errorf("the boxes were asked %d times, want %d", got, c.asked)
			}
			if c.want == "run-1" {
				facts := r.wakesFiled(t)[0].Happened.Facts
				if !slices.Contains(facts, types.NotificationFact{Label: "Commit", Value: commit[:12]}) {
					t.Errorf("the run is told %+v, want the commit the check failed on", facts)
				}
			}
		})
	}
}
