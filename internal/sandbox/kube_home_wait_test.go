package sandbox_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	k8stesting "k8s.io/client-go/testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// homeWait is how long a start asks a cluster that does not answer for its
// conversation's home, in all.
const homeWait = 8 * time.Minute

// silentCluster is a cluster holding the home turn t1 left, whose lists of its
// homes go unanswered while away, and how many it was asked for.
type silentCluster struct {
	f     *kubeFixture
	homes *sandbox.KubeHomes
	node  *sandbox.KeptHomesNode
	away  atomic.Bool
	asked atomic.Int64
}

// newSilentCluster is one away from now on, in the caller's synctest bubble:
// its waits run on the bubble's clock.
func newSilentCluster(t *testing.T) *silentCluster {
	t.Helper()
	c := &silentCluster{f: newKeptKube(t)}
	c.homes = c.f.homes(t, "f1eet/node-1")
	keepOneFor(t, c.f, c.homes, "swe")
	c.node = sandbox.NewKeptHomesNode(t, c.homes, c.f.cluster.Now())
	c.away.Store(true)
	onClaims(c.f, "list", func(k8stesting.Action) (bool, error) {
		if !c.away.Load() {
			return true, nil
		}
		c.asked.Add(1)
		return true, errors.New("the API server is away")
	})
	return c
}

// ended fails t unless a launch ended for want, "" for one its caller ended, the
// home left waiting and no pod made, and the next, the cluster back, has the home.
func (c *silentCluster) ended(t *testing.T, want sandbox.Why, has bool, reason executorkeep.BoxLoss, err error) {
	t.Helper()
	if why, _ := sandbox.WhyOf(err); has || err == nil || why != want {
		t.Fatalf("the launch = %v (%q, %v), classed %q; want it ended, classed %q", has, reason, err, why, want)
	}
	c.away.Store(false)
	if left := leftHome(t, c.f, c.homes); left.Turn != "t1" || left.TakenBy != "" || len(c.f.cluster.Pods()) != 0 {
		t.Errorf("the home is kept for the turn after %q, taken by %q, pods %v; want t1's, waiting, no pod",
			left.Turn, left.TakenBy, c.f.cluster.Pods())
	}
	if err := c.node.LeadRead(t, "t1", ""); err != nil {
		t.Fatalf("the next lead's read = %v, want the home", err)
	}
	if has, reason, err := c.node.TakeUnder(t.Context(), "t1", "t9", conversing("t9")); err != nil || !has {
		t.Errorf("the next launch has the home: %v (%q, %v); want it", has, reason, err)
	}
}

// inContainer is turn's spec on the node's own containers.
func inContainer(turn string) sandbox.Spec {
	spec := conversing(turn)
	spec.Placement = sandbox.Container
	return spec
}

// A SEAT NEVER WAITS FOR A CLUSTER ITS LAUNCH DOES NOT RUN IN: one whose chain
// has no member there never asks it, and one whose launch would land elsewhere
// asks it once. Either starts in a new box, its last one counted as no longer
// fitting: nobody could ask whether it is there, so it is never said gone, nor
// not kept.
//
// Mutation: ask every cell the node has, wait for one the launch would not take,
// or read a home left elsewhere as none, or as gone, and a case goes red.
func TestASeatDoesNotWaitForAClusterItsLaunchDoesNotRunIn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cells []sandbox.Placement
		asked int64
	}{
		"a chain of containers":                {cells: []sandbox.Placement{sandbox.Container}},
		"a chain that begins with a container": {cells: []sandbox.Placement{sandbox.Container, sandbox.Kubernetes}, asked: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := newSilentCluster(t)
				c.node.BesideContainers(t)
				c.node.Cells = tc.cells
				began := time.Now()
				if err := c.node.LeadRead(t, "t1", ""); (err != nil) != (tc.asked != 0) {
					t.Errorf("the lead's read = %v, want an error only where the cluster was asked", err)
				}
				loss, counted := c.node.Take(t, "t1", "t2", inContainer("t2"))
				if loss != executorkeep.BoxMismatch || counted != "fresh/mismatch" {
					t.Errorf("the launch = %q, counted %q; want mismatch", loss, counted)
				}
				if n, waited := c.asked.Load(), time.Since(began); n != tc.asked || waited != 0 {
					t.Errorf("the cluster was asked %d times over %s, want %d and no wait", n, waited, tc.asked)
				}
			})
		})
	}
}

// WHAT A HOME LEFT ELSEWHERE BECAME IS TOLD BY WHAT THE STORE SAYS: the reason
// it went where one was recorded, that it no longer fits where none was, and
// neither where the store does not answer, the launch then counted as one whose
// record was not read. The cluster is asked by neither.
//
// Mutation: read a home left in a cell outside the chain as none, answer the
// placeholder its record holds while it waits, say every home left elsewhere no
// longer fits, or read a store that did not answer as none, and a case goes red.
func TestAHomeLeftInACellTheSeatLeftIsToldByItsRecord(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		taken, down bool
		want        executorkeep.BoxLoss
	}{
		"nothing said of it since": {want: executorkeep.BoxMismatch},
		"another turn took it":     {taken: true, want: executorkeep.BoxTaken},
		"the store away":           {down: true, want: executorkeep.BoxFailed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newKeptKube(t)
			uses := &lossUses{KubeUses: f.uses}
			homes := f.homesOver(t, "f1eet/node-1", time.Time{}, uses)
			_, read := keepOneFor(t, f, homes, "swe")
			node := sandbox.NewKeptHomesNode(t, homes, f.cluster.Now())
			node.BesideContainers(t)
			node.Cells = []sandbox.Placement{sandbox.Container}
			if tc.taken {
				if lost, err := homes.KeptRecords().Take(t.Context(), sandbox.KeptBox{Box: read.Box, Turn: "t1"}, "t7", ""); err != nil || lost != "" {
					t.Fatalf("Take = %q, %v", lost, err)
				}
			}
			var asked atomic.Int64
			onClaims(f, "list", func(k8stesting.Action) (bool, error) {
				asked.Add(1)
				return true, errors.New("the API server is away")
			})
			uses.down.Store(tc.down)
			if tc.down {
				if err := node.LeadRead(t, "t1", ""); err == nil {
					t.Error("the lead's read = nil with the store away, want its error")
				}
			} else if r, found := node.Left(t, "t1"); !found || r.Gone != tc.want {
				t.Errorf("the lead reads %+v, %v; want %q", r, found, tc.want)
			}
			if loss, counted := node.Take(t, "t1", "t2", inContainer("t2")); loss != tc.want ||
				counted != "fresh/"+string(tc.want) {
				t.Errorf("the launch = %q, counted %q; want %q", loss, counted, tc.want)
			}
			if n := asked.Load(); n != 0 {
				t.Errorf("the cluster was asked %d times, want never", n)
			}
			uses.down.Store(false)
			if r, found := node.Left(t, "t-kept-nothing"); found {
				t.Errorf("the lead reads %+v of a turn that left no home, want none", r)
			}
		})
	}
}

// A START WAITS FOR A SILENT CLUSTER ONCE, eight minutes in all, and then ends
// for a later one to take the home, whenever the cluster came back: still away
// when the launch looked, back between the lead's read and the launch, or back
// for a launch whose lead asked once.
//
// Mutation: wait again at the launch after its lead waited, or go on in a new
// box where the home waits and the lead could not be read, and a case goes red.
func TestAStartWaitsForASilentClusterOnce(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cells  []sandbox.Placement
		back   bool
		waited time.Duration
	}{
		"away throughout":                      {waited: homeWait},
		"back between the lead and the launch": {back: true, waited: homeWait},
		"back for a launch whose lead asked once": {
			cells: []sandbox.Placement{sandbox.Container, sandbox.Kubernetes}, back: true},
		"away for a launch whose lead asked once": {
			cells: []sandbox.Placement{sandbox.Container, sandbox.Kubernetes}, waited: homeWait},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := newSilentCluster(t)
				c.node.Cells = tc.cells
				began := time.Now()
				var unread *sandbox.HomeUnread
				if err := c.node.LeadRead(t, "t1", ""); !errors.As(err, &unread) || unread.Waited != (tc.cells == nil) {
					t.Fatalf("the lead's read = %v, want the home unread, waited for %v", err, tc.cells == nil)
				}
				c.away.Store(!tc.back)
				has, reason, err := c.node.TakeUnder(t.Context(), "t1", "t2", conversing("t2"))
				if waited := time.Since(began); waited != tc.waited {
					t.Errorf("the start waited %s, want %s", waited, tc.waited)
				}
				if tc.waited != 0 && c.asked.Load() < 2 {
					t.Errorf("the cluster was asked %d times, want it asked again", c.asked.Load())
				}
				c.ended(t, sandbox.WhyProviderUnavailable, has, reason, err)
			})
		})
	}
}

// A STOP ENDS THE WAIT, at the lead and at the launch: a person's, a seat that
// moved or a drain, none of which ends the turn's context. The launch then ends
// by it, never as a provider that did not answer, and the home waits for a later
// one. A stop decided on the run ends it with the fence open: a person may have
// resumed the seat since.
//
// Mutation: ask nothing while either waits, lose why the wait ended or class it
// as the cluster's, or ask the fence alone, and a case goes red.
func TestAStopEndsTheWaitForASilentCluster(t *testing.T) {
	t.Parallel()
	errStopped := errors.New("a person stopped the seat")
	for name, tc := range map[string]struct{ atLaunch, drain, ofRun bool }{
		"a closed fence, at the lead":     {},
		"a closed fence, at the launch":   {atLaunch: true},
		"a drain, at the lead":            {drain: true},
		"a drain, at the launch":          {atLaunch: true, drain: true},
		"a stopped run, its seat resumed": {atLaunch: true, ofRun: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := newSilentCluster(t)
				// STOPPED ONCE THE CLUSTER WAS ASKED TWICE, so the wait is under way.
				stopped := func() error {
					if c.asked.Load() < 2 {
						return nil
					}
					return errStopped
				}
				want := errStopped
				switch {
				case tc.drain:
					c.node.Draining = stopped
				case tc.ofRun:
					want = sandbox.ErrRunEnding
					c.node.Fence = func() error {
						if stopped() != nil {
							c.node.StopRun("t2")
						}
						return nil
					}
				default:
					c.node.Fence = stopped
				}
				began := time.Now()
				if !tc.atLaunch {
					if err := c.node.LeadRead(t, "t1", ""); !errors.Is(err, errStopped) {
						t.Errorf("the lead's read = %v, want it ended by the stop", err)
					}
				}
				has, reason, err := c.node.TakeUnder(t.Context(), "t1", "t2", conversing("t2"))
				if !errors.Is(err, want) || !errors.Is(err, context.Canceled) {
					t.Errorf("the launch = %v (%q, %v), want it ended by the stop", has, reason, err)
				}
				if waited := time.Since(began); waited >= homeWait {
					t.Errorf("the start waited %s, want it ended by the stop", waited)
				}
				c.node.Fence, c.node.Draining = nil, nil
				c.ended(t, "", has, reason, err)
			})
		})
	}
}
