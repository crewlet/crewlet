package engine

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/node"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// clusterHomes is a cell every node reaches, which keeps its homes' records
// itself and answers a list of them as answers says: that nothing is kept, or
// never.
type clusterHomes struct {
	*sandbox.FakeProvider
	// answers is asked by each list whether the cell answers it.
	answers func() bool
}

func (c clusterHomes) KeptRecords() sandbox.KeptBoxes { return c }
func (c clusterHomes) TakeRecords() sandbox.KeptBoxes { return c }
func (clusterHomes) Activated() time.Time             { return time.Time{} }

func (clusterHomes) KeptLoss(context.Context, string) (executorkeep.BoxLoss, error) { return "", nil }

func (clusterHomes) GiveBack(context.Context, sandbox.KeptBox, string) error {
	return errors.New("no case here gives a home back")
}

func (clusterHomes) KeepBox(context.Context, string, []string) (sandbox.KeptFacts, error) {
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
		return nil, nil
	}
	<-ctx.Done()
	return nil, sandbox.Because(sandbox.WhyProviderUnavailable, ctx.Err())
}

func (clusterHomes) Keep(context.Context, sandbox.KeptBox) error { return nil }

func (clusterHomes) Take(context.Context, string, string, string) (executorkeep.BoxLoss, error) {
	return executorkeep.BoxTaken, nil
}

func (clusterHomes) Forget(context.Context, sandbox.KeptBox) error { return nil }

// A START THAT WAITS FOR A SILENT CLUSTER ENDS WITH ITS TURN: a person's stop
// and the node's drain, neither of which ends the turn's context, end the wait
// where the turn's lead is read and where its launch looks, and no job starts.
//
// Mutation: hand the wait no word of either, drop the lead's unread home on its
// way to the launch, or have the launch wait unasked, and a case goes red.
func TestAStartWaitingForASilentClusterEndsWithItsTurn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		// answered is how many lists the cluster answers before it falls silent.
		answered int
		stop     func(k conversingLaunch)
		ended    func(error) bool
	}{
		"a drain, at the lead":           {stop: drains, ended: byDrain},
		"a drain, at the launch":         {answered: 1, stop: drains, ended: byDrain},
		"a person's stop, at the lead":   {stop: stops, ended: turn.Stopped},
		"a person's stop, at the launch": {answered: 1, stop: stops, ended: turn.Stopped},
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
			manager, err := sandbox.NewManager(sandbox.ManagerOptions{
				Providers:        map[sandbox.Placement]sandbox.Provider{sandbox.Direct: homes},
				DefaultPlacement: sandbox.Direct, Runners: map[string]sandbox.Runner{"claude-code": k.jobs},
			})
			if err != nil {
				t.Fatalf("NewManager: %v", err)
			}
			k.c.catalogue = manager
			k.e.sandbox.Load().coordinator.SetManager(manager)
			// A BOUND FOR A WAIT NOTHING ENDS, which the case then fails by.
			ctx, cancel := context.WithTimeout(k.ctx, 20*time.Second)
			defer cancel()
			k.ctx = ctx

			l := k.launcher("t2", k.read("t2"))
			l.fence = k.e.seatFence(k.seat.Handle())
			basis := l.ProbeSession(k.ctx)
			if !basis.ContinuesBase() {
				t.Fatalf("the launch continues %+v, want the conversation's last turn", basis)
			}
			unread := basis.Base.HomeUnread
			if atLead := tc.answered == 0; (unread != nil) != atLead || atLead && !tc.ended(unread) {
				t.Errorf("the lead's home unread = %v, want it ended by the stop where the lead waited", unread)
			}
			if _, err := k.launch(t, l, basis, ""); !tc.ended(err) {
				t.Errorf("the launch = %v, want it ended by the stop", err)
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
