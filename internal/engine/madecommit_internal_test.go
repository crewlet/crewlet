package engine

import (
	"cmp"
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
// node its launch says and, where jobs names one, on that job.
type boxedRuns struct {
	sandbox.PendingStore
	boxes, nodes, jobs map[string]string
}

func (s boxedRuns) ListActiveForSeat(ctx context.Context, handle string) ([]sandbox.PendingRun, error) {
	runs, err := s.PendingStore.ListActiveForSeat(ctx, handle)
	for i, run := range runs {
		runs[i].SandboxID, runs[i].Placement = s.boxes[run.TurnID], string(sandbox.Direct)
		runs[i].LaunchNode = s.nodes[run.TurnID]
		if job := s.jobs[run.TurnID]; job != "" {
			runs[i].LaunchID = job
		}
	}
	return runs, err
}

// boxSays is what a box answers a command with.
type boxSays = func(context.Context, string, sandbox.ExecOptions) (sandbox.ExecResult, error)

// saysMade is a box that made commits, in a log's words.
func saysMade(commits ...string) boxSays {
	return func(context.Context, string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
		var log strings.Builder
		for _, c := range commits {
			log.WriteString(strings.Repeat("0", 40) + " " + c + " a <a@example.com> 1 +0000\tcommit: mine\n")
		}
		return sandbox.ExecResult{Stdout: log.String()}, nil
	}
}

// boxSilent is a box that does not answer.
func boxSilent(context.Context, string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
	return sandbox.ExecResult{}, errors.New("the box did not answer")
}

// inBoxes puts each run says names in a box of its own that says so, on a seat
// that takes limit runs at once (its default where zero), and has the engine read
// the seat's runs in them. Every question is held to [findMakerTimeout].
func (r *routerRig) inBoxes(t *testing.T, limit int, says map[string]boxSays) (boxedRuns, map[string]*sandbox.FakeSandbox) {
	t.Helper()
	provider := sandbox.NewFakeProvider()
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers: map[sandbox.Placement]sandbox.Provider{sandbox.Direct: provider},
		Runners:   map[string]sandbox.Runner{"claude-code": sandbox.NewFakeRunner("claude-code")},
	})
	if err != nil {
		t.Fatal(err)
	}
	opts := sandbox.CoordinatorOptions{
		Fleet: unmeasuredFleet, Answers: testAnswers(), Queue: r.q, Pending: r.store, Manager: manager,
		Resume: nilResumer{}, Audience: nobodyAudience{}, Node: "n1", Pushes: noPushes{},
	}
	if limit > 0 {
		opts.SeatCap = func(string) int { return limit }
	}
	coordinator, err := sandbox.NewCoordinator(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(coordinator.Stop)
	r.e.sandbox.Store(&sandboxRuntime{pending: r.store, coordinator: coordinator})
	listed := boxedRuns{PendingStore: r.store, boxes: map[string]string{}, nodes: map[string]string{},
		jobs: map[string]string{}}
	fakes := map[string]*sandbox.FakeSandbox{}
	for turn, say := range says {
		made, err := provider.Create(t.Context(), sandbox.Spec{})
		if err != nil {
			t.Fatal(err)
		}
		box := made.(*sandbox.FakeSandbox)
		box.ExecFunc = func(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
			//fixedwait:measure a slow machine only shortens what is left, so it fails nothing
			if by, ok := ctx.Deadline(); !ok || time.Until(by) > findMakerTimeout {
				t.Errorf("a box is asked until %v, want %v at most", by, findMakerTimeout)
			}
			return say(ctx, cmd, opts)
		}
		fakes[turn], listed.boxes[turn] = box, box.ID()
	}
	r.runs.store = listed
	return listed, fakes
}

// checkFailed publishes to swe's inbox a check that failed on commit, in
// conversation.
func (r *routerRig) checkFailed(t *testing.T, commit, conversation string) *events.Event {
	t.Helper()
	ev := events.New(types.ExternalNotification{NotificationSource: "github", SourceEventType: "workflow_run.failed",
		Sender: "swe", Addressed: true, Writer: &types.NotificationWriter{Kind: iam.ActorAgent, Seat: "swe"},
		Happened: notify.HappeningAt(commit, "A workflow run you triggered has FAILED.",
			types.NotificationFact{Label: "Workflow", Value: "ci"})}, events.TraceContext{})
	ev.Payload = map[string]any{notify.ConversationField: conversation, notify.PartitionField: conversation}
	if err := r.q.Publish(t.Context(), r.subject, ev); err != nil {
		t.Fatal(err)
	}
	return ev
}

// A FAILED CHECK REACHES THE RUN WHOSE BOX MADE THE COMMIT, before one that only
// wrote where it happened, whatever another box said or failed to say. Where no
// box says it made it, or two do, it goes to the run that wrote there or else to a
// turn of its own. The boxes are asked once, however often the inbox is read, and
// never for an event a run's record holds, which waits behind that run after a
// restart too, or behind the one that keeps its conversation busy.
//
// Mutation: take the first of two makers, let a silent box hide the maker, ask on
// every read, though a run's conversation names it or its record holds it, let a held
// event start a turn, ask nobody though that run waits or is on its own call at the
// cap, or rank what a run wrote first, and a case goes red.
func TestAFailedCheckReachesTheRunWhoseBoxMadeTheCommit(t *testing.T) {
	t.Parallel()
	const commit = "4a6357db00000000000000000000000000000000"
	made, silent := saysMade(commit), boxSilent
	none := func(context.Context, string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
		return sandbox.ExecResult{}, nil
	}
	fetched := func(context.Context, string, sandbox.ExecOptions) (sandbox.ExecResult, error) {
		moved := strings.Repeat("0", 40) + " " + commit + " a <a@example.com> 1 +0000\t"
		return sandbox.ExecResult{Stdout: moved + "fetch -q origin: storing head\n" + moved + "checkout: moving from main to feat\n"}, nil
	}
	for name, c := range map[string]struct {
		one, two     boxSays
		conversation string
		wrote        string // the run that wrote where it happened
		pause, gone  bool   // the second run's box
		state        string // what the first run does, working where empty
		full         bool   // the seat is at its cap
		elsewhere    string // the node the second run's box is on
		want         string // the run it reaches
		behind       string // the run its delivery waits behind, that one where empty
		asked        int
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
			conversation: "chat:C1", state: runAwaitsCall, full: true, want: "run-2", behind: "run-1", asked: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newChartRig(t)
			r.startRun(t, "run-2", "chat:C2")
			listed, boxes := r.inBoxes(t, 0, map[string]boxSays{"run-1": c.one, "run-2": c.two})
			listed.nodes["run-2"] = c.elsewhere
			if c.pause {
				if err := boxes["run-2"].Pause(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if c.gone {
				listed.boxes["run-2"] = "no-such-box"
			}
			asked := func() int { return len(boxes["run-1"].Execs()) + len(boxes["run-2"].Execs()) }
			r.putIn(t, "run-1", c.state, "run-2")
			if c.full {
				r.recount(t, "run-2")
			}
			conversation := c.conversation
			if conversation == "" {
				conversation = "github:run:9"
			}
			if c.wrote != "" {
				r.wroteIn(t, c.wrote, conversation)
			}
			ev, route := r.checkFailed(t, commit, conversation), newSeatRoute()
			for range 2 {
				r.e.routeSeat(ctx, "swe", r.subject, r.group, route)
			}
			if c.want != "" {
				r.e.routeSeat(ctx, "swe", r.subject, r.group, newSeatRoute())
				r.recount(t, c.want)
				if at, err := r.e.beside(ctx, "swe", []*events.Event{ev}); err != nil || at.Run != cmp.Or(c.behind, c.want) {
					t.Errorf("what %s holds waits behind %+v, %v, want %s", c.want, at, err, cmp.Or(c.behind, c.want))
				}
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
			if got := asked(); got != c.asked {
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

// A BOX THAT DOES NOT ANSWER HOLDS UP ONLY WHAT WAITS ON IT, and once: every commit
// a read names is one question of it, so two checks on one commit and one on
// another cost one wait. A message the same read holds is on its run before the
// box answers, and the dispatcher decides another meanwhile. That it could not
// say is no "did not": it is asked again for its run's next job, and the box that
// said is not.
//
// Mutation: ask per event or per commit, hold the seat's lock while the boxes are
// asked, decide the rest of a read after them, or remember a silence for the turn, and
// this goes red.
func TestABoxThatDoesNotAnswerHoldsUpNoOtherMail(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	one, two := strings.Repeat("a", 40), strings.Repeat("b", 40)
	r := newChartRig(t)
	r.startRun(t, "run-2", "chat:C2")
	hangs, release := make(chan string, 8), make(chan struct{})
	var left atomic.Bool
	listed, boxes := r.inBoxes(t, 3, map[string]boxSays{
		"run-1": func(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
			hangs <- cmd
			select {
			case <-release:
			case <-ctx.Done():
			}
			left.Store(true)
			return boxSilent(ctx, cmd, opts)
		},
		"run-2": saysMade(),
	})
	r.recount(t, "run-1")
	r.recount(t, "run-2")
	checks := []*events.Event{r.checkFailed(t, one, "github:run:1"), r.checkFailed(t, one, "github:run:2"),
		r.checkFailed(t, two, "github:run:3")}
	said := r.post(t, "lead", "chat:C1", "stop, do not push that", 7)
	route, read := r.e.seatRoute("swe"), make(chan struct{})
	go func() {
		defer close(read)
		r.e.routeSeat(ctx, "swe", r.subject, r.group, route)
	}()
	cmd := <-hangs
	for _, commit := range []string{one, two} {
		if !strings.Contains(cmd, commit) {
			t.Errorf("the box is not asked of %s with the rest:\n%s", commit, cmd)
		}
	}
	if ids := r.idsOn(t, "run-1"); !slices.Contains(ids, said.ID.String()) {
		t.Errorf("while a box is asked run-1 holds %v, want the message read with the checks", ids)
	}
	other := r.post(t, "lead", "chat:C2", "and this", 8)
	if at, err := r.e.beside(ctx, "swe", []*events.Event{other}); err != nil || at.Key == "" {
		t.Errorf("while a box is asked another message waits behind %+v, %v, want run-2", at, err)
	}
	if left.Load() {
		t.Error("the dispatcher waited for the box")
	}
	close(release)
	<-read
	r.e.routeSeat(ctx, "swe", r.subject, r.group, route)
	asked := func() [2]int { return [2]int{len(boxes["run-1"].Execs()), len(boxes["run-2"].Execs())} }
	if got := asked(); got != [2]int{1, 1} {
		t.Errorf("the boxes were asked %v times for %d checks, want once each", got, len(checks))
	}
	listed.jobs["run-1"] = "job-next"
	r.e.routeSeat(ctx, "swe", r.subject, r.group, route)
	if got := asked(); got != [2]int{2, 1} {
		t.Errorf("on run-1's next job the boxes had been asked %v times, want its box again and no other", got)
	}
}
