package engine

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/queue"
	queuememory "github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// clusterHomes is a cell every node reaches, which keeps its homes' records
// itself and answers a list of them where answers says so, else with unasked, or
// never where that is nil.
type clusterHomes struct {
	*sandbox.FakeProvider
	// answers is asked by each list whether the cell answers it.
	answers func() bool
	// kept is what it answers.
	kept []sandbox.KeptBox
	// unasked is what a list of a cluster that stayed away answers once its wait
	// ran out: at once here, no case waiting that long.
	unasked error
}

var _ sandbox.SelfRecording = clusterHomes{}

func (c clusterHomes) KeptRecords() sandbox.KeptBoxes { return c }
func (c clusterHomes) TakeRecords() sandbox.KeptBoxes { return c }
func (clusterHomes) Activated() time.Time             { return time.Time{} }

func (clusterHomes) KeptLoss(context.Context, string) (executorkeep.BoxLoss, error) { return "", nil }

func (clusterHomes) GiveBack(context.Context, sandbox.KeptBox, sandbox.KeptBox, string) error {
	return errors.New("no case here gives a home back")
}

func (clusterHomes) KeepBox(context.Context, string, []string, sandbox.Handing) (sandbox.KeptFacts, error) {
	return sandbox.KeptFacts{}, errors.New("no case here keeps a home")
}

func (clusterHomes) TakeBox(context.Context, sandbox.KeptBox, sandbox.Spec) (sandbox.Sandbox, executorkeep.BoxOutcome, error) {
	return nil, "", errors.New("no case here takes a home")
}

func (clusterHomes) SetupKey(context.Context, sandbox.Spec, []sandbox.SetupStep) (string, int, error) {
	return "setup-1", 0, nil
}

// List answers once the cell does, or ctx's end, as a cluster asked again until
// then.
func (c clusterHomes) List(ctx context.Context) ([]sandbox.KeptBox, error) {
	if c.answers() {
		return c.kept, nil
	}
	if c.unasked != nil {
		return nil, c.unasked
	}
	<-ctx.Done()
	return nil, sandbox.Because(sandbox.WhyProviderUnavailable, ctx.Err())
}

func (clusterHomes) Keep(context.Context, sandbox.KeptBox) error { return nil }

func (clusterHomes) Hand(context.Context, string, string, string) error {
	return errors.New("no case here hands a home anything")
}

func (clusterHomes) Change(context.Context, sandbox.KeptBox, func(*sandbox.KeptBox)) error {
	return errors.New("no case here changes a home's record")
}

func (clusterHomes) Return(context.Context, sandbox.KeptBox, sandbox.KeptBox) error {
	return errors.New("no case here gives a home back")
}

func (clusterHomes) Take(context.Context, sandbox.KeptBox, string, string) (executorkeep.BoxLoss, error) {
	return executorkeep.BoxTaken, nil
}

func (clusterHomes) Forget(context.Context, sandbox.KeptBox) error { return nil }

// A START THAT WAITS FOR A SILENT CLUSTER ENDS WITH ITS TURN: a person's stop
// and the node's drain, neither of which ends the turn's context, end the wait
// where the turn's lead is read and where its launch looks, and no job starts.
// Its mail is settled as the end's, never as an outage's: a stopped turn's is
// spent, a drained node's handed on with no failure of the seat counted.
//
// Mutation: hand the wait no word of either, have the launch wait unasked, class
// the end as the cluster's, or fail a drained turn's delivery, and a case goes
// red.
func TestAStartWaitingForASilentClusterEndsWithItsTurn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		// answered is how many lists the cluster answers before it falls silent.
		answered int
		stop     func(k conversingLaunch)
		ended    func(error) bool
		// kind is what the record of its failed phase says, and mail how its
		// message is settled.
		kind string
		mail queue.Result
	}{
		"a drain, at the lead": {stop: drains, ended: byDrain, kind: llm.KindCancelled.String(),
			mail: queue.Result{Outcome: queue.OutcomeDefer, Cause: queue.DeferDraining}},
		"a drain, at the launch": {answered: 1, stop: drains, ended: byDrain, kind: llm.KindCancelled.String(),
			mail: queue.Result{Outcome: queue.OutcomeDefer, Cause: queue.DeferDraining}},
		"a person's stop, at the lead":   {stop: stops, ended: turn.Stopped, kind: runner.StoppedKind},
		"a person's stop, at the launch": {answered: 1, stop: stops, ended: turn.Stopped, kind: runner.StoppedKind},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			k := newConversingLaunch(t, 0, 0)
			k.log.endedTurn("t1", "s-t1", "t1's", 1000)
			asked := 0
			homes := clusterHomes{FakeProvider: sandbox.NewFakeProvider(), answers: func() bool {
				if asked++; asked <= tc.answered {
					return true
				}
				tc.stop(k)
				return false
			}}
			k.over(t, homes)
			// A BOUND FOR A WAIT NOTHING ENDS, which the case then fails by.
			ctx, cancel := context.WithTimeout(k.ctx, 20*time.Second)
			defer cancel()
			k.ctx = ctx

			l := k.launcher("t2", k.read("t2"))
			l.fence, l.messages = k.e.seatFence(k.seat.Handle()), launchMessages{goBack: true, wait: true}
			basis := l.ProbeSession(k.ctx)
			if !basis.ContinuesBase() {
				t.Fatalf("the launch continues %+v, want the conversation's last turn", basis)
			}
			unread := basis.Base.HomeUnread
			if atLead := tc.answered == 0; (unread != nil) != atLead || atLead && !tc.ended(unread) {
				t.Errorf("the lead's home unread = %v, want it ended by the stop where the lead waited", unread)
			}
			_, err := k.launch(t, l, basis, "")
			if kind := runner.ErrorKind(err); !tc.ended(err) || kind != tc.kind {
				t.Errorf("the launch = %v, recorded as %q; want it ended by the stop, as %q", err, kind, tc.kind)
			}
			k.settles(t, err, tc.mail)
			if jobs := k.jobs.Started(); len(jobs) != 0 {
				t.Errorf("%d jobs started, want none", len(jobs))
			}
		})
	}
}

// A DRAIN ENDS A LAUNCH'S WAIT FOR ROOM ONLY WHERE ITS TURN'S MESSAGES CAN GO BACK, for
// the seat's next node to start the turn on. Any other waits on and starts once there is
// room, since ended it would lose the turn: a relaunch, made as the turn resumes, with
// what its runs did; a meet's turn, whose message was settled before it ran; and one with
// a message on its last delivery.
//
// Mutations, each red: hand no launch word of the drain, or every one; judge by whether
// the turn resumed; or leave out the last delivery.
func TestADrainEndsAWaitForRoomOnlyWhereTheTurnsMessagesCanGoBack(t *testing.T) {
	t.Parallel()
	ev := events.New(types.TaskAssigned{TaskID: "task-1"}, events.TraceContext{})
	for name, tc := range map[string]struct {
		req     Request
		left    int
		resumed *sandbox.BudgetWindow
		goes    bool
	}{
		"a message's turn":      {req: Request{HandsBack: true}, left: 7, goes: true},
		"on its last delivery":  {req: Request{HandsBack: true}},
		"a meet's turn":         {left: 7},
		"a resumed turn's next": {left: 7, resumed: &sandbox.BudgetWindow{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				room := sandbox.BoxRoom{Memory: 8 << 30, CPU: 8000}
				budget := sandbox.NewBoxBudget(room, nil)
				k := newConversingLaunch(t, 0, 0, func(o *sandbox.CoordinatorOptions) { o.BoxBudget = budget })
				k.e.boxMemory.Store(&boxMemory{room: room})
				held, err := budget.Admit(t.Context(), room, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				l := k.launcher("t1", nil)
				tc.req.Events = []*events.Event{ev}
				l.messages = launchMessagesOf(queue.WithHeadroom(t.Context(),
					[]queue.Headroom{{ID: ev.ID, Left: tc.left}}), tc.req)
				l.relaunchRefusedIn = tc.resumed
				// A BOUND FOR A WAIT NOTHING ENDS, which the case then fails by.
				ctx, cancel := context.WithTimeout(k.ctx, time.Hour)
				defer cancel()
				k.ctx = ctx
				ended := make(chan error, 1)
				go func() {
					_, err := k.launch(t, l, runner.SessionBasis{}, "")
					ended <- err
				}()
				synctest.Wait()
				coordinator := k.e.sandbox.Load().coordinator
				if waits := coordinator.RoomWaits(); waits.Launches != 1 {
					t.Fatalf("the premise: the launch waits for room, read %+v", waits)
				}
				drains(k)
				time.Sleep(time.Minute)
				waits := coordinator.RoomWaits().Launches
				held.Release()
				err = <-ended
				if jobs := len(k.jobs.Started()); !tc.goes && (waits != 1 || err != nil || jobs != 1) {
					t.Errorf("a minute into the drain %d launches waited, and the launch ended %v with %d jobs "+
						"started; want it waiting, then started", waits, err, jobs)
				} else if tc.goes && (waits != 0 || !byDrain(err) || jobs != 0) {
					t.Errorf("a minute into the drain %d launches waited, and the launch ended %v with %d jobs "+
						"started; want it ended by the drain", waits, err, jobs)
				}
				if tc.goes {
					k.settles(t, err, queue.Result{Outcome: queue.OutcomeDefer, Cause: queue.DeferDraining})
				}
			})
		})
	}
}

// settles asserts that the mail of a turn whose launch ended with err is answered as
// want, with no failure of the seat's counted.
func (k conversingLaunch) settles(t *testing.T, err error, want queue.Result) {
	t.Helper()
	d := &Dispatcher{
		Turn: func(context.Context, Request) (turn.Result, error) { return turn.Result{}, err },
		Failure: func(context.Context, string, error) (string, bool, error) {
			t.Error("the seat was counted a failure")
			return "", false, nil
		}}
	got := d.Dispatch(t.Context(), k.seat.Handle(), []*events.Event{
		events.New(types.TaskAssigned{TaskID: "task-1"}, events.TraceContext{})})
	if got.Outcome != want.Outcome || got.Cause != want.Cause {
		t.Errorf("its mail was answered %s (%q), want %s (%q)", got.Outcome, got.Cause, want.Outcome, want.Cause)
	}
}

// over has k's node run its boxes in homes alone.
func (k conversingLaunch) over(t *testing.T, homes sandbox.Provider) {
	t.Helper()
	// AS [buildSandbox] MAKES EVERY NODE'S: one with no records of its own looks
	// for no kept box at all.
	files, err := sandbox.NewKeptFiles(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("NewKeptFiles: %v", err)
	}
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers:        map[sandbox.Placement]sandbox.Provider{sandbox.Direct: homes},
		DefaultPlacement: sandbox.Direct, Runners: map[string]sandbox.Runner{"claude-code": k.jobs},
		KeptBoxes: files,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	k.c.catalogue = manager
	k.e.sandbox.Load().coordinator.SetManager(manager)
}

// A START WHOSE LEAD WAITED FOR A SILENT CLUSTER ENDS ON WHAT THE LEAD HEARD: its
// launch asks the cluster nothing more, which would hold the turn as long again,
// and one that answers by then does not have the run start past the home, which
// it would have no lead for.
//
// Mutation: drop the lead's unread home on its way to the launch, and both cases
// go red.
func TestALaunchEndsOnTheHomeItsLeadCouldNotAskFor(t *testing.T) {
	t.Parallel()
	for name, back := range map[string]bool{"away throughout": false, "back for the launch": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			k := newConversingLaunch(t, 0, 0)
			k.log.endedTurn("t1", "s-t1", "t1's", 1000)
			asked := 0
			k.over(t, clusterHomes{FakeProvider: sandbox.NewFakeProvider(),
				answers: func() bool { asked++; return back && asked > 1 },
				kept: []sandbox.KeptBox{{Box: "box-1", Turn: "t1", Handle: k.seat.Handle(),
					Harness: "claude-code", Placement: sandbox.Direct}},
				unasked: sandbox.Because(sandbox.WhyProviderUnavailable, errors.New("the API server is away"))})

			l := k.launcher("t2", k.read("t2"))
			l.fence, l.messages = k.e.seatFence(k.seat.Handle()), launchMessages{goBack: true, wait: true}
			basis := l.ProbeSession(k.ctx)
			if !basis.ContinuesBase() || basis.Base.HomeUnread == nil || !basis.Base.HomeUnread.Waited || asked != 1 {
				t.Fatalf("the premise: the lead read %+v after asking %d times, want its home unread after one wait",
					basis.Base, asked)
			}
			_, err := k.launch(t, l, basis, "")
			if why, _ := sandbox.WhyOf(err); why != sandbox.WhyProviderUnavailable {
				t.Errorf("the launch = %v, want it ended, its provider unavailable", err)
			}
			if asked != 1 {
				t.Errorf("the start asked the cluster %d times, want its lead's one wait alone", asked)
			}
			if jobs := k.jobs.Started(); len(jobs) != 0 {
				t.Errorf("%d jobs started, want none", len(jobs))
			}
		})
	}
}

func byDrain(err error) bool { return errors.Is(err, node.ErrDraining) }

func drains(k conversingLaunch) { k.e.shuttingDown.Store(true) }

// stops has a person stop the seat's running work.
func stops(k conversingLaunch) {
	id, _ := k.c.Org.AgentIDFor(k.seat)
	k.e.pauses.mu.Lock()
	defer k.e.pauses.mu.Unlock()
	k.e.pauses.known = true
	k.e.pauses.pauses = map[uuid.UUID]coord.SeatPause{id: {
		Seat: id, By: "jane", ByKind: iam.ActorHuman, StopRunning: true, At: time.Now()}}
}

// A LAUNCH LOOKS FOR ITS CONVERSATION'S HOME WHERE IT WOULD LAND: in the cell of
// the first member of its chain that can take a run now, then in those of the
// rest, never in a cell the chain does not reach.
//
// Mutation: name the cells in the chain's own order, or every cell the node has,
// and this goes red.
func TestALaunchLooksForItsHomeWhereItWouldLand(t *testing.T) {
	t.Parallel()
	c, seat := chainCompany(t,
		chainMember{key: "plan", agent: "claude-code", model: "opus", runIn: config.PlacementKubernetes, spent: true},
		chainMember{key: "spare", agent: "claude-code", model: "haiku", runIn: config.PlacementContainer},
	)
	e, _ := launchRig(t, c, bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
		Material: runtoken.OneKey("k", "test-key"), BaseURL: "https://engine.example.com",
	}))
	got := launcherOn(e, c, seat, "t1").boxesLeft(nil, c.catalogue).by.Cells
	if want := []sandbox.Placement{sandbox.Container, sandbox.Kubernetes}; !slices.Equal(got, want) {
		t.Errorf("the launch looks in %v, want %v", got, want)
	}
}

// THE CELL A LAUNCH TAKES IS ASKED FIRST, whatever order the node lists its
// cells in: another's silence, asked before it, would hide the home that waits
// where the launch runs, and end that launch each time it is made again.
//
// Mutation: ask the cells in the node's own order, and this goes red.
func TestTheCellALaunchTakesIsAskedForItsHomeFirst(t *testing.T) {
	t.Parallel()
	k := newConversingLaunch(t, 0, 0)
	silent := clusterHomes{FakeProvider: sandbox.NewFakeProvider(), answers: func() bool {
		t.Error("the other cell was asked, though the launch's own holds the home")
		return true
	}}
	lands := clusterHomes{FakeProvider: sandbox.NewFakeProvider(), answers: func() bool { return true },
		kept: []sandbox.KeptBox{{Box: "box-1", Turn: "t1", Handle: k.seat.Handle(), Placement: sandbox.Container}}}
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers:        map[sandbox.Placement]sandbox.Provider{sandbox.Direct: silent, sandbox.Container: lands},
		DefaultPlacement: sandbox.Direct, Runners: map[string]sandbox.Runner{"claude-code": k.jobs},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	coordinator := k.e.sandbox.Load().coordinator
	coordinator.SetManager(manager)
	r, found, err := coordinator.KeptBoxOf(k.ctx, "t1", "",
		sandbox.HomeReader{Cells: []sandbox.Placement{sandbox.Container, sandbox.Direct}})
	if err != nil || !found || !r.WaitsFor("t2") {
		t.Errorf("the lead reads %+v, %v, %v; want the home that waits where the launch runs", r, found, err)
	}
}

// A BOX WHOSE KEEPER STOPS OR CRASHES AS IT IS ASKED COSTS ITS CONVERSATION NOTHING, from the
// lead to the inbox: the launch ends with no job started, and its message waits aside, with no
// delivery spent and no failure of the seat counted, rather than start without the work left
// in that box.
//
// Mutations, each red: start in a new box where the keeper withdraws, or where nobody serves
// the ask; drop the unread keeper on its way to the launch; fail the delivery; leave off what
// the wait says of the box, for the look to ask by.
func TestAMessageWaitsWhereItsBoxsKeeperStopsOrCrashes(t *testing.T) {
	t.Parallel()
	for name, serves := range map[string]bool{"it stops as it is asked": true, "it crashed, its lease standing": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			k, keeper := newLaunchPastKeeper(t, serves, "")
			l := k.launcher("t2", k.read("t2"))
			l.fence, l.messages = k.e.seatFence(k.seat.Handle()), launchMessages{goBack: true, wait: true}
			_, err := k.launch(t, l, l.ProbeSession(k.ctx), "")
			if !errors.Is(err, sandbox.ErrSealedWaits) {
				t.Fatalf("the launch = %v, want it to end for its message to wait", err)
			}
			box, _ := errors.AsType[*sandbox.SealedWaitError](err)
			if ended := k.log.rows["t1"].EndedAt; box == nil || box.Turn != "t1" || box.KeptOn != "node-a" ||
				box.By != "t2" || ended.IsZero() || !box.Ended.Equal(ended) {
				t.Errorf("the wait is for %+v, want t1's box on node-a, t1 ended at %v, for t2", box, ended)
			}
			if asked := len(keeper.handed) > 0; asked != serves {
				t.Errorf("the keeper was asked: %v, want %v", asked, serves)
			}
			if jobs := k.jobs.Started(); len(jobs) != 0 {
				t.Errorf("%d jobs started, want none", len(jobs))
			}
			t.Cleanup(k.e.stopSealedWaits)
			d := &Dispatcher{SealedWaits: k.e.waitForSealed,
				Turn: func(context.Context, Request) (turn.Result, error) { return turn.Result{}, err },
				Failure: func(context.Context, string, error) (string, bool, error) {
					t.Error("the seat was counted a failure")
					return "", false, nil
				}}
			got := d.Dispatch(t.Context(), k.seat.Handle(), []*events.Event{
				events.New(types.TaskAssigned{TaskID: "task-1"}, events.TraceContext{})})
			if got.Outcome != queue.OutcomeAside {
				t.Errorf("its message was answered %s, want it set aside", got.Outcome)
			}
		})
	}
}

// newLaunchPastKeeper is a conversation whose turn t1 left its box on node-a, whose keeper
// withdraws at each ask, or serves none; or whose box is sealed already, what silent names
// ([silentArchives]) not answering.
func newLaunchPastKeeper(t *testing.T, serves bool, silent string) (conversingLaunch, cannedKeeper) {
	t.Helper()
	var says atomic.Value
	says.Store(silent)
	k := newConversingLaunch(t, 0, 0, func(opts *sandbox.CoordinatorOptions) {
		if opts.BoxArchives = (unsealedYet{silentArchives{silent: &says}}); silent != "" {
			opts.BoxArchives = silentArchives{silent: &says}
		}
	})
	k.log.endedTurn("t1", "s-t1", "t1's", 1000)
	k.log.mu.Lock()
	k.log.rows["t1"].Ending.KeptOn = "node-a"
	k.log.mu.Unlock()
	k.over(t, sealingHomes{clusterHomes{FakeProvider: sandbox.NewFakeProvider(), answers: func() bool { return true }}})

	q := startedQueue(t, queuememory.NewBroker())
	asker := archiveAsker(t, q, "node-a:1")
	k.e.id, k.e.incarnation, k.e.archiveAsks = asker.id, asker.incarnation, asker.archiveAsks
	k.e.backends.Queue, k.e.backends.Coord = q, asker.backends.Coord
	keeper := cannedKeeper{reply: sandbox.BoxArchiveReply{Code: sandbox.BoxArchiveWithdrawn},
		handed: make(chan sandbox.ArchiveAsk, 256)}
	if serves {
		keeps(t, q, "node-a:1", keeper)
	}
	return k, keeper
}

// A TURN WHOSE MESSAGES CANNOT WAIT IS NOT LOST FOR ITS BOX: a meet's start, or a resumed turn,
// whose messages are settled, asks the box's keeper for a quarter of an hour and then starts its
// job in a new box, told that the last one could not be reached.
//
// Mutations, each red: end the launch as one whose message can wait; start at the first ask that
// fails; or start with no word of the box.
func TestATurnWhoseMessagesCannotWaitStartsWithoutItsBox(t *testing.T) {
	t.Parallel()
	for name, silent := range map[string]string{"its keeper stopped": "", "its keeper withdraws": "",
		"whether sealed boxes are restored is unread": "sealing"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				serves := name == "its keeper withdraws"
				k, keeper := newLaunchPastKeeper(t, serves, silent)
				l := k.launcher("t2", k.read("t2"))
				l.fence = k.e.seatFence(k.seat.Handle())
				l.messages = launchMessagesOf(t.Context(), Request{})
				began := time.Now()
				if _, err := k.launch(t, l, l.ProbeSession(k.ctx), ""); err != nil {
					t.Fatalf("the launch = %v, want its job started", err)
				}
				if waited := time.Since(began); waited < 15*time.Minute || waited > 16*time.Minute {
					t.Errorf("the turn asked for its box for %v, want 15 minutes", waited)
				}
				if serves && len(keeper.handed) < 10 {
					t.Errorf("the keeper was asked %d times, want again and again", len(keeper.handed))
				}
				jobs := k.jobs.Started()
				if len(jobs) != 1 || !strings.Contains(jobs[0].Brief, "could not be reached") {
					t.Errorf("the jobs started are %+v, want one, told that its last box could not be reached", jobs)
				}
			})
		})
	}
}

// WHAT A TURN'S MESSAGES CAN DO AS ITS LAUNCH ENDS: a message on its last delivery does not go
// back, which would retire it, and still waits aside for its box, which spends none; one that is
// settled, a meet's start, does neither.
//
// Mutations, each red: have the last delivery not wait; have a settled message wait.
func TestAMessageOnItsLastDeliveryStillWaitsForItsBox(t *testing.T) {
	t.Parallel()
	ev := events.New(types.TaskAssigned{TaskID: "task-1"}, events.TraceContext{})
	last := queue.WithHeadroom(t.Context(), []queue.Headroom{{ID: ev.ID, Left: 0}})
	if got := launchMessagesOf(last, Request{HandsBack: true, Events: []*events.Event{ev}}); got !=
		(launchMessages{wait: true}) {
		t.Errorf("on its last delivery a message %+v, want it to wait and not go back", got)
	}
	if got := launchMessagesOf(t.Context(), Request{Events: []*events.Event{ev}}); got != (launchMessages{}) {
		t.Errorf("a settled message %+v, want neither", got)
	}
}

// sealingHomes is a cell that seals and restores boxes, no case coming to one.
type sealingHomes struct{ clusterHomes }

func (sealingHomes) SealBox(context.Context, string, io.Writer) (sandbox.SealedHome, error) {
	return sandbox.SealedHome{}, errors.New("no case here seals a box")
}

func (sealingHomes) RestoreBox(context.Context, sandbox.Spec, []sandbox.SetupStep, executorkeep.BoxArchiveRow,
	io.Reader) (sandbox.Sandbox, error) {

	return nil, errors.New("no case here restores a box")
}

// unsealedYet is a log that names no box sealed yet.
type unsealedYet struct{ silentArchives }

func (unsealedYet) Read(context.Context, string, string) (executorkeep.BoxArchiveRow, error) {
	return executorkeep.BoxArchiveRow{}, sandbox.ErrNoBoxArchive
}
