package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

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

// A FAILED CHECK THAT NAMES NOTHING OF A RUN'S REACHES THE RUN WHOSE BOX MADE THE
// COMMIT, before one that only wrote where it happened, and where the maker cannot
// be told (two made it, none did, or one asked did not answer) that one or a turn
// of its own. A box that is paused or gone is no run's working on, and is passed
// over. The boxes are asked once, however often the inbox is read.
//
// Mutation: take the first box that made it, read a failed answer as a no, ask
// on every read, ask though a run's own conversation names it, or rank what a run
// wrote before what its box made, and a case goes red.
func TestAFailedCheckReachesTheRunWhoseBoxMadeTheCommit(t *testing.T) {
	t.Parallel()
	const commit, did = "4a6357db00000000000000000000000000000000", "A workflow run you triggered has FAILED."
	made := func(context.Context, string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
		return sandbox.ExecResult{Stdout: strings.Repeat("0", 40) + " " + commit + " a <a@example.com> 1 +0000\tcommit: mine\n"}, nil
	}
	none := func(context.Context, string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
		return sandbox.ExecResult{Stdout: strings.Repeat("0", 40) + " " + commit + " a <a@example.com> 1 +0000\tcheckout: moving from main to feat\n"}, nil
	}
	silent := func(context.Context, string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
		return sandbox.ExecResult{}, errors.New("the box did not answer")
	}
	type answer = func(context.Context, string, sandbox.ExecOptions) (sandbox.ExecResult, error)
	for name, c := range map[string]struct {
		one, two     answer
		conversation string
		wrote        string // the run that wrote where it happened
		pause        bool   // the second run's box
		elsewhere    string // the node the second run's box is on
		want         string // the run it reaches
		asked        int32
	}{
		"the first made it":                 {one: made, two: none, want: "run-1", asked: 2},
		"the second made it":                {one: none, two: made, want: "run-2", asked: 2},
		"both made it":                      {one: made, two: made, asked: 2},
		"neither made it":                   {one: none, two: none, asked: 2},
		"the other did not answer":          {one: made, two: silent, asked: 2},
		"the other's box is paused":         {one: made, two: made, pause: true, want: "run-1", asked: 1},
		"the other's is on another node":    {one: made, two: none, elsewhere: "node-b", asked: 1},
		"the other wrote where it happened": {one: none, two: made, wrote: "run-1", want: "run-2", asked: 2},
		"none made it and one wrote there":  {one: none, two: none, wrote: "run-1", want: "run-1", asked: 2},
		"a run's conversation names it":     {one: none, two: made, conversation: "chat:C1", want: "run-1"},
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
					return says(ctx, cmd, opts)
				}
				if boxes[turn] = box.ID(); turn == "run-2" && c.pause {
					if err := box.Pause(ctx); err != nil {
						t.Fatal(err)
					}
				}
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
