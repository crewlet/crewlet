package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue"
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
// the seat's runs in them, over a coordinator each of with has set what its case
// needs on. Every question is held to [findMakerTimeout].
func (r *routerRig) inBoxes(t *testing.T, limit int, says map[string]boxSays,
	with ...func(*sandbox.CoordinatorOptions)) (boxedRuns, map[string]*sandbox.FakeSandbox) {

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
	for _, set := range with {
		set(&opts)
	}
	coordinator, err := sandbox.NewCoordinator(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(coordinator.Stop)
	r.e.useSandbox(r.store, coordinator)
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

// failedOn is a check that failed on commit, in conversation, for swe.
func failedOn(commit, conversation string) *events.Event {
	ev := events.New(types.ExternalNotification{NotificationSource: "github", SourceEventType: "workflow_run.failed",
		Sender: "swe", Addressed: true, Writer: &types.NotificationWriter{Kind: iam.ActorAgent, Seat: "swe"},
		Happened: notify.HappeningAt(commit, "A workflow run you triggered has FAILED.",
			types.NotificationFact{Label: "Workflow", Value: "ci"})}, events.TraceContext{})
	ev.Payload = map[string]any{notify.ConversationField: conversation, notify.PartitionField: conversation}
	return ev
}

// checkFailed publishes to swe's inbox a check that failed on commit, in
// conversation.
func (r *routerRig) checkFailed(t *testing.T, commit, conversation string) *events.Event {
	t.Helper()
	ev := failedOn(commit, conversation)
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
				r.e.wakeRouters.asking.Wait()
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

// A MODULE'S FAILED CHECK COMES THE WHOLE WAY, from the delivery that names a commit to the
// run whose box made it. The seat's other run, which works on something else and is older,
// hears nothing.
//
// Mutation: leave the commit out of what a module's event says, and no box is asked.
func TestAModulesFailedCheckReachesTheRunThatMadeTheCommit(t *testing.T) {
	t.Parallel()
	const commit = "4a6357db00000000000000000000000000000000"
	ctx := t.Context()
	r := newChartRig(t)
	r.startRun(t, "run-2", "chat:C2")
	r.inBoxes(t, 0, map[string]boxSays{"run-1": saysMade(strings.Repeat("b", 40)), "run-2": saysMade(commit)})
	forge, err := module.Parse([]byte(moduletest.Forge))
	if err != nil {
		t.Fatal(err)
	}
	fleet := coordmem.NewFleet()
	parser, prompt, err := notify.NewModule(notify.ModuleOptions{
		Connection: "forge", Definition: forge, Follows: fleet, Counter: fleet, Claims: fleet, Org: r.e.Company().Org,
		Setting: func(context.Context, string) (string, bool, error) { return "", false, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	r.e.Registry().SetAccounts(notify.Accounts{"forge": {"swe": {IDs: []string{"u-swe"}, Name: "swe"}}})
	svc, err := notify.New(notify.Options{Queue: r.q, Registry: r.e.Registry, Parsers: []notify.Parser{parser},
		Prompts: notify.NewPrompts(prompt)})
	if err != nil {
		t.Fatal(err)
	}
	delivery := events.New(types.RawWebhook{BodyRaw: []byte(`{"id": "1", "type": "check", "result": "failed", "check": "ci",
		"pusher": "u-swe", "change": {"id": 41}, "commit": "` + commit + `"}`)}, events.NewTrace())
	delivery.Source = "forge"
	if result := svc.Handle(ctx, delivery); result.Outcome != queue.OutcomeAck {
		t.Fatalf("the delivery is answered %+v", result)
	}
	route := newSeatRoute()
	for range 2 {
		r.e.routeSeat(ctx, "swe", r.subject, r.group, route)
		r.e.wakeRouters.asking.Wait()
	}
	if first, second := r.heldBy(t, "run-1"), r.heldBy(t, "run-2"); first != 0 || second != 1 {
		t.Fatalf("run-1 holds %d messages and run-2 %d, want only the one that made the commit to hear", first, second)
	}
	told := r.wakesOn(t, "run-2")[0].Happened
	if told == nil || told.Did != "A check of what you pushed has failed" ||
		!slices.Contains(told.Facts, types.NotificationFact{Label: module.CommitFact, Value: commit[:12]}) {
		t.Errorf("the run is told %+v, want the check that failed and its commit", told)
	}
}

// hangingBox is a box that answers nothing until release is closed: hangs is told each
// question, and left says one ended.
func hangingBox(hangs chan<- string, release <-chan struct{}, left *atomic.Bool) boxSays {
	return func(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
		hangs <- cmd
		select {
		case <-release:
		case <-ctx.Done():
		}
		left.Store(true)
		return boxSilent(ctx, cmd, opts)
	}
}

// THE SEAT'S BOXES ARE ASKED ONE QUESTION AT A TIME, for every commit a read names,
// however often its mail comes round meanwhile: two checks on one commit and one on
// another are one question of each box, and the dispatcher sets a check aside behind
// it, routing what came with it at once. That a box could not say is no "did not": it
// is asked again for its run's next job, with all of a question's own time, and the
// box that said is not.
//
// Mutation: ask per event or per commit, start a second question beside the first, keep
// what came with a check waiting too, give two questions one clock, or remember a
// silence for the turn, and this goes red.
func TestTheSeatsBoxesAreAskedOneQuestionAtATime(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	one, two := strings.Repeat("a", 40), strings.Repeat("b", 40)
	r := newChartRig(t)
	r.startRun(t, "run-2", "chat:C2")
	hangs, release := make(chan string, 8), make(chan struct{})
	var left atomic.Bool
	ends, hanging := make(chan time.Time, 8), hangingBox(hangs, release, &left)
	listed, boxes := r.inBoxes(t, 3, map[string]boxSays{
		"run-1": func(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
			by, _ := ctx.Deadline()
			ends <- by
			return hanging(ctx, cmd, opts)
		},
		"run-2": saysMade(),
	})
	r.recount(t, "run-1")
	r.recount(t, "run-2")
	checks := []*events.Event{r.checkFailed(t, one, "github:run:1"), r.checkFailed(t, one, "github:run:2"),
		r.checkFailed(t, two, "github:run:3")}
	said := r.post(t, "lead", "chat:C1", "stop, do not push that", 7)
	route := r.e.seatRoute("swe")
	read := func() { r.e.routeSeat(ctx, "swe", r.subject, r.group, route) }
	read()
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
	if at, err := r.e.beside(ctx, "swe", []*events.Event{checks[0], other}); err != nil || at.Key != makerKey {
		t.Errorf("a check a box is asked about waits under %+v, %v, want %s", at, err, makerKey)
	}
	if ids := r.idsOn(t, "run-2"); !slices.Equal(ids, []string{other.ID.String()}) {
		t.Errorf("run-2 holds %v, want the message that came with the check", ids)
	}
	read()
	if left.Load() {
		t.Error("the inbox waited for the box")
	}
	close(release)
	r.e.wakeRouters.asking.Wait()
	read()
	r.e.wakeRouters.asking.Wait()
	asked := func() [2]int { return [2]int{len(boxes["run-1"].Execs()), len(boxes["run-2"].Execs())} }
	if got := asked(); got != [2]int{1, 1} {
		t.Errorf("the boxes were asked %v times for %d checks, want once each", got, len(checks))
	}
	listed.jobs["run-1"] = "job-next"
	read()
	r.e.wakeRouters.asking.Wait()
	if got := asked(); got != [2]int{2, 1} {
		t.Fatalf("on run-1's next job the boxes had been asked %v times, want its box again and no other", got)
	}
	if first, next := <-ends, <-ends; next.Equal(first) {
		t.Errorf("the next question ends with the first, at %v", first)
	}
}

// WHAT A BOX SAID ONCE STANDS: a later silence of it never hides the maker.
//
// Mutation: let the later answer overwrite, and the run whose box made the commit is
// told of no later check on it.
func TestALateSilenceHidesNoMaker(t *testing.T) {
	t.Parallel()
	memo := newRouteMemo()
	memo.answer("c1", "run-1", boxAnswer{job: "job-1", told: true, made: true})
	memo.answer("c1", "run-1", boxAnswer{job: "job-1"})
	if got := memo.makerOf("c1"); got != "run-1" {
		t.Errorf("after a later silence the maker is %q, want run-1", got)
	}
}

// live runs swe's own dispatcher and router on its one inbox as the engine joins them,
// run-1 (chat:C1) and run-2 (chat:C2) in boxes that say says, on a seat that takes limit
// runs, answering the wakes of each turn that started.
func (r *routerRig) live(t *testing.T, limit int, says map[string]boxSays) (map[string]*sandbox.FakeSandbox, func() []string) {
	t.Helper()
	r.startRun(t, "run-2", "chat:C2")
	_, boxes := r.inBoxes(t, limit, says, func(opts *sandbox.CoordinatorOptions) {
		opts.Hold, opts.Busy = attachedHold{seatHold{engine: r.e}}, r.e.seatRunsMoved
	})
	ran := subscribeBeside(t, r, func(r *routerRig, d *Dispatcher) {
		r.e.dispatch, d.Idle = d, r.e.nudgeRouter
	})
	t.Cleanup(r.e.stopRouters)
	r.recount(t, "run-1")
	r.recount(t, "run-2")
	return boxes, func() []string {
		started := slices.Concat(ran()...)
		slices.Sort(started)
		return started
	}
}

// A BOX THAT DOES NOT ANSWER HOLDS UP ONLY WHAT WAITS ON IT, with the seat's router and
// dispatcher both live on its inbox: a person's message written while a box is asked is on
// its run, or its turn has started, before the box lets go, below the cap and at it. Both
// checks then reach the run whose box made the commit, from one question of each box; one
// on another commit is asked about as the first question ends, whatever ended it.
//
// Mutation: ask in the dispatcher's handler or in the router's loop, and the message waits
// for the box; hand nothing back as the question ends, and a check waits for ever.
func TestABoxThatDoesNotAnswerHoldsUpNoOtherMail(t *testing.T) {
	t.Parallel()
	const commit, another = "4a6357db00000000000000000000000000000000", "77aa57db00000000000000000000000000000000"
	for name, c := range map[string]struct {
		limit  int
		room   string
		second string // the commit the second check failed on
		asked  int    // the questions of each box
	}{
		"below the cap":                    {3, "chat:C1", commit, 1},
		"below the cap, about no run":      {3, "chat:C9", commit, 1},
		"below the cap, on another commit": {3, "chat:C1", another, 2},
		"at the cap":                       {2, "chat:C1", commit, 1},
		"at the cap, on another commit":    {2, "chat:C1", another, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hangs, release := make(chan string, 8), make(chan struct{})
			var left atomic.Bool
			r := newChartRig(t)
			boxes, ran := r.live(t, c.limit, map[string]boxSays{
				"run-1": hangingBox(hangs, release, &left), "run-2": saysMade(commit, another)})
			r.checkFailed(t, commit, "github:run:1")
			<-hangs
			r.checkFailed(t, c.second, "github:run:2")
			said, turns := r.post(t, "lead", c.room, "stop, do not push that", 7).ID.String(), []string(nil)
			if c.room == "chat:C9" {
				turns = []string{said}
			}
			waitFor(t, "the person's message to be decided", func() bool {
				return slices.Contains(ran(), said) || slices.Contains(r.idsOn(t, "run-1"), said)
			})
			if left.Load() {
				t.Error("the person's message was decided only once the box let go")
			}
			close(release)
			waitFor(t, "both checks to reach their maker", func() bool { return r.heldBy(t, "run-2") == 2 })
			if got := ran(); !slices.Equal(got, turns) {
				t.Errorf("turns started on %v, want %v", got, turns)
			}
			if got := [2]int{len(boxes["run-1"].Execs()), len(boxes["run-2"].Execs())}; got != [2]int{c.asked, c.asked} {
				t.Errorf("the boxes were asked %v times, want %d each", got, c.asked)
			}
		})
	}
}

// EVERY CHECK ARRIVES ONCE, whoever made its commit and however its question and the
// checks after it fall, with router and dispatcher both live: on its maker, or as one turn
// where none made it or both did, and as one turn too once its maker has left without
// reading it. At the cap what is nobody's waits for a slot.
//
// Mutation: hand back what waited only where a box answered in time, drop the key a
// question's end hands back before the check is set aside, or decide a check while its
// boxes are still asked, and a check never runs, or runs on the wrong run.
func TestEveryCheckArrivesOnceBesideTheQuestion(t *testing.T) {
	t.Parallel()
	const commit = "4a6357db00000000000000000000000000000000"
	for _, limit := range []int{2, 3} {
		for who, made := range map[string][2]bool{"run-2": {false, true}, "nobody": {}, "both": {true, true}} {
			for before := range 4 {
				t.Run(fmt.Sprintf("%s made it, %d at once, %d checks before the answer", who, limit, before), func(t *testing.T) {
					t.Parallel()
					release := make(chan struct{})
					says := func(made bool) boxSays {
						answer := saysMade()
						if made {
							answer = saysMade(commit)
						}
						return func(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
							select {
							case <-release:
								return answer(ctx, cmd, opts)
							case <-ctx.Done():
								return boxSilent(ctx, cmd, opts)
							}
						}
					}
					r := newChartRig(t)
					_, ran := r.live(t, limit, map[string]boxSays{"run-1": says(made[0]), "run-2": says(made[1])})
					var checks []string
					for i := range 3 {
						if i == before {
							close(release)
						}
						checks = append(checks, r.checkFailed(t, commit, fmt.Sprintf("github:run:%d", i)).ID.String())
					}
					if before == 3 {
						close(release)
					}
					slices.Sort(checks)
					if who == "run-2" {
						waitFor(t, "every check to reach its maker", func() bool { return r.heldBy(t, "run-2") == 3 })
						if got := ran(); len(got) != 0 {
							t.Errorf("turns started on %v beside the maker", got)
						}
					} else if limit == 3 {
						waitFor(t, "every check to start its turn", func() bool { return slices.Equal(ran(), checks) })
					} else {
						// A parked run's box is asked nothing: run-2 leaves once both have said.
						waitFor(t, "both boxes to answer", func() bool {
							route := r.e.seatRoute("swe")
							route.mu.Lock()
							defer route.mu.Unlock()
							return len(route.memo.boxes[commit]) == 2
						})
					}
					if err := r.store.SetStatus(t.Context(), "run-2", sandbox.StatusAwaiting, sandbox.Fence{}); err != nil {
						t.Fatal(err)
					}
					r.recount(t, "run-2")
					waitFor(t, "every check to start its turn", func() bool { return len(ran()) >= 3 })
					r.e.stopRouters()
					if got := ran(); !slices.Equal(got, checks) {
						t.Errorf("turns started on %v, want each of %v once", got, checks)
					}
					if got := r.heldBy(t, "run-1"); got != 0 {
						t.Errorf("run-1, which is not the one maker, holds %d checks", got)
					}
				})
			}
		}
	}
}

// WHAT IS ASKED WHILE A QUESTION IS OUT IS ONE QUESTION MORE, however many commits it
// names: the last of six checks, each on its own commit, waits for two questions, below
// the cap and at it.
//
// Mutation: drop what is asked meanwhile, and each commit is a question of its own, ten
// seconds each where a box hangs.
func TestWhatIsAskedMeanwhileIsOneQuestionMore(t *testing.T) {
	t.Parallel()
	var commits []string
	for _, c := range "abcdef" {
		commits = append(commits, strings.Repeat(string(c), 40))
	}
	for _, limit := range []int{2, 3} {
		t.Run(fmt.Sprintf("two runs of %d", limit), func(t *testing.T) {
			t.Parallel()
			hangs, release := make(chan string, 8), make(chan struct{})
			var left atomic.Bool
			r := newChartRig(t)
			boxes, ran := r.live(t, limit, map[string]boxSays{
				"run-1": hangingBox(hangs, release, &left), "run-2": saysMade(commits...)})
			r.checkFailed(t, commits[0], "github:run:0")
			<-hangs
			for i, commit := range commits[1:] {
				r.checkFailed(t, commit, fmt.Sprintf("github:run:%d", i+1))
			}
			waitFor(t, "the other commits to be the next question", func() bool {
				routers := &r.e.wakeRouters
				routers.mu.Lock()
				defer routers.mu.Unlock()
				out := routers.asked["swe"]
				return out != nil && len(slices.DeleteFunc(slices.Clone(out.next["run-1"].commits),
					func(c string) bool { return c == commits[0] })) == len(commits)-1
			})
			close(release)
			waitFor(t, "every check to reach its maker", func() bool { return r.heldBy(t, "run-2") == len(commits) })
			if got := [2]int{len(boxes["run-1"].Execs()), len(boxes["run-2"].Execs())}; got != [2]int{2, 2} {
				t.Errorf("the boxes were asked %v times of %d commits, want twice each", got, len(commits))
			}
			if got := ran(); len(got) != 0 {
				t.Errorf("turns started on %v, want none", got)
			}
		})
	}
}

// A CHECK THAT WAITS FOR THE BOXES TAKES NONE OF THE NODE'S ROOM: with room for one run,
// a message that comes after it starts its turn while a box is asked, and the room is free
// again after. The check no box made then starts its own turn, as any message does, once
// the node has room for its run.
//
// Mutation: take a delivery's room before its boxes are asked, and keep it as the check is
// set aside, and the message waits for the room.
func TestACheckAwaitingTheBoxesTakesNoRoom(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		hangs, release := make(chan string, 1), make(chan struct{})
		var left atomic.Bool
		r := newRoomRigOn(t, 1, func(r *routerRig, opts *sandbox.CoordinatorOptions) {
			provider := sandbox.NewFakeProvider()
			manager, err := sandbox.NewManager(sandbox.ManagerOptions{
				Providers: map[sandbox.Placement]sandbox.Provider{sandbox.Direct: provider},
				Runners:   map[string]sandbox.Runner{"claude-code": sandbox.NewFakeRunner("claude-code")},
			})
			if err != nil {
				t.Fatal(err)
			}
			box, err := provider.Create(t.Context(), sandbox.Spec{})
			if err != nil {
				t.Fatal(err)
			}
			box.(*sandbox.FakeSandbox).ExecFunc = hangingBox(hangs, release, &left)
			opts.Manager, r.e.Company().catalogue = manager, manager
			r.runs.store = boxedRuns{PendingStore: r.store, boxes: map[string]string{"run-1": box.ID()}}
		})
		check := r.checkFailed(t, strings.Repeat("a", 40), "github:run:1").ID.String()
		<-hangs
		said := r.post(t, "lead", "chat:C2", "what is the build status", 7).ID.String()
		synctest.Wait()
		if ran := slices.Concat(r.ran()...); left.Load() || !slices.Equal(ran, []string{said}) {
			t.Fatalf("turns ran on %v while a box was asked, want the message %s alone", ran, said)
		}

		busy := r.another(t)
		close(release)
		synctest.Wait()
		if ran := slices.Concat(r.ran()...); len(ran) != 1 {
			t.Fatalf("turns ran on %v, want the check to wait for its run's room", ran)
		}
		busy.Release()
		synctest.Wait()
		if ran := slices.Concat(r.ran()...); !slices.Equal(ran, []string{said, check}) {
			t.Errorf("turns ran on %v, want the message and then the check %s", ran, check)
		}
	})
}

// A QUESTION ENDS WITH THE NODE'S ROUTERS, and with the seat's last run. The stop waits for
// it and hands nothing back: the check set aside is still the broker's, acknowledged to
// nobody, for the node that takes the seat next. With no run left there is no maker to
// find, so the check starts its turn at once.
//
// Mutation: leave the question to its own time, and either waits ten seconds for a box
// that is asked for nothing; drop the check as the question ends, and it is lost.
func TestAQuestionEndsWithWhatItIsFor(t *testing.T) {
	t.Parallel()
	const commit = "4a6357db00000000000000000000000000000000"
	for name, stops := range map[string]bool{"the node stops": true, "the last run leaves": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hangs, stopped := make(chan struct{}, 1), make(chan error, 1)
			r := newChartRig(t)
			_, ran := r.live(t, 3, map[string]boxSays{"run-1": func(ctx context.Context, cmd string,
				opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
				hangs <- struct{}{}
				<-ctx.Done()
				stopped <- ctx.Err()
				return boxSilent(ctx, cmd, opts)
			}})
			check := r.checkFailed(t, commit, "github:run:1")
			<-hangs
			if stops {
				r.e.stopRouters()
			} else {
				for _, turn := range []string{"run-1", "run-2"} {
					if err := r.store.SetStatus(t.Context(), turn, sandbox.StatusAwaiting, sandbox.Fence{}); err != nil {
						t.Fatal(err)
					}
					r.recount(t, turn)
				}
				waitFor(t, "the check to start its turn", func() bool { return len(ran()) == 1 })
			}
			if err := <-stopped; !errors.Is(err, context.Canceled) {
				t.Errorf("the question ended by %v, want it stopped", err)
			}
			waiting, err := r.q.Waiting(t.Context(), r.subject, r.group)
			if err != nil {
				t.Fatal(err)
			}
			if stops && (len(ran()) != 0 || waiting.Background+waiting.Priority != 1) {
				t.Errorf("after the stop %d turns had started and %+v waits, want the check %s still on the inbox",
					len(ran()), waiting, check.ID)
			}
		})
	}
}
