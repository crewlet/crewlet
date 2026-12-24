package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/gitlet/host"
	"github.com/crewlet/crewlet/internal/queue"
	queuemem "github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// repairedHost is one Gitlet node's host as a repair asks it: the copies it
// knows are damaged, or why it takes nothing up, and how often it was asked.
type repairedHost struct {
	damaged []cache.DamagedCopy
	err     error
	asked   atomic.Int64
}

func (h *repairedHost) RepairDamaged() ([]cache.DamagedCopy, error) {
	h.asked.Add(1)
	return h.damaged, h.err
}

func repairKeys(t *testing.T, material string) *codeRepairWireT {
	t.Helper()
	wire, err := newCodeRepairWire(recordseal.OneKey("k1", material))
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

// repairFleet is the node that asks, of a fleet whose live nodes hold roles and
// whose Gitlet nodes answer as hosts does. A node of roles that hosts does not
// name is alive and answers nobody. Beside them stands a server no case names,
// stuck over every asking that reaches it: one that waits for whoever it did not
// ask runs its budget out.
func repairFleet(t *testing.T, roles map[string][]string, hosts map[string]*repairedHost) *Engine {
	t.Helper()
	broker, wire := queuemem.NewBroker(), repairKeys(t, "the fleet's own key material")
	start := func() queue.EventQueue {
		q := broker.Client()
		if err := q.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = q.Stop(context.Background()) })
		return q
	}
	for node, h := range hosts {
		answering := &Engine{codeRepairWire: wire, backends: &Backends{Queue: start()}}
		stop, err := answering.serveCodeRepair(t.Context(), node, h)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = stop(context.Background()) })
	}
	stuck, err := start().Serve(t.Context(), topics.CodeRepair, 1, func(ctx context.Context, _ []byte) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stuck(context.Background()) })
	leases := coordmem.New()
	claimPresences(t, leases, roles)
	return &Engine{codeRepairWire: wire, backends: &Backends{Queue: start(), Coord: leases}}
}

// ONE ASKING HAS EVERY LIVE GITLET NODE REPAIR ITS OWN COPIES, once each, and
// ends as soon as they have all answered: how many copies, each by its
// repository, its node and what had stopped its repair. A node that answers
// nothing, whether it is stuck or its Gitlet is stopping, is named as not
// having answered once the budget has ended, and the answer is not whole; what
// the others began stands. Nobody is asked where no Gitlet node is live, which
// is not "none is damaged" either, and a roster that cannot be read is an error.
// Each case runs in a synctest bubble, so what it waited is exact.
//
// Mutation: wait out the budget whoever answered; call the answer whole with a
// node silent, or with none to ask; or count the copies of one node alone.
func TestOneAskingHasEveryGitletNodeRepairItsCopies(t *testing.T) {
	t.Parallel()
	gitlet, data := []string{"data", "gitlet"}, []string{"data", "seats"}
	web := cache.DamagedCopy{Repo: "id-web", Name: "web", Why: cache.UnrepairedStoreUnread, Repairing: true}
	api := cache.DamagedCopy{Repo: "id-api", Name: "api", Why: cache.UnrepairedRebuilt, Repairing: true}
	silent := fmt.Sprintf("did not answer inside %s", codeRepairBudget)
	for name, c := range map[string]struct {
		roles   map[string][]string
		hosts   map[string]*repairedHost
		copies  int
		named   []CodeCopy
		covered []eventfan.NodeCoverage
		whole   bool
		waits   time.Duration
	}{
		"two nodes with damaged copies": {
			roles: map[string][]string{"git-b": gitlet, "git-a": gitlet, "data-c": data},
			hosts: map[string]*repairedHost{"git-a": {damaged: []cache.DamagedCopy{web}},
				"git-b": {damaged: []cache.DamagedCopy{api, web}}},
			copies: 3, named: []CodeCopy{{"api", "git-b", cache.UnrepairedRebuilt},
				{"web", "git-a", cache.UnrepairedStoreUnread}, {"web", "git-b", cache.UnrepairedStoreUnread}},
			covered: []eventfan.NodeCoverage{{ID: "git-a", Answered: true}, {ID: "git-b", Answered: true}}, whole: true},
		"none damaged": {roles: map[string][]string{"git-a": gitlet}, hosts: map[string]*repairedHost{"git-a": {}},
			named: []CodeCopy{}, covered: []eventfan.NodeCoverage{{ID: "git-a", Answered: true}}, whole: true},
		"a node that is stuck, and one stopping": {
			roles:  map[string][]string{"git-a": gitlet, "git-b": gitlet, "git-c": gitlet},
			hosts:  map[string]*repairedHost{"git-a": {damaged: []cache.DamagedCopy{web}}, "git-c": {err: host.ErrStopping}},
			copies: 1, named: []CodeCopy{{"web", "git-a", cache.UnrepairedStoreUnread}},
			covered: []eventfan.NodeCoverage{{ID: "git-a", Answered: true}, {ID: "git-b", Error: silent},
				{ID: "git-c", Error: silent}}, waits: codeRepairBudget},
		"no Gitlet node is live": {roles: map[string][]string{"data-c": data}, named: []CodeCopy{},
			covered: []eventfan.NodeCoverage{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := repairFleet(t, c.roles, c.hosts)
				began := time.Now()
				got, err := e.RepairCode(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if took := time.Since(began); took != c.waits {
					t.Errorf("the asking took %s, want %s", took, c.waits)
				}
				if got.Copies != c.copies || !slices.Equal(got.Named, c.named) || got.Named == nil {
					t.Errorf("%d copies are being repaired, %+v; want %d, %+v", got.Copies, got.Named, c.copies, c.named)
				}
				if !slices.Equal(got.Coverage.Nodes, c.covered) || got.Coverage.Nodes == nil || got.Coverage.Complete != c.whole {
					t.Errorf("the asking covered %+v, want %+v, whole: %t", got.Coverage, c.covered, c.whole)
				}
				for node, h := range c.hosts {
					if n := h.asked.Load(); n != 1 {
						t.Errorf("%s was asked %d times, want once", node, n)
					}
				}
			})
		})
	}
	unread := repairFleet(t, nil, nil)
	unread.backends.Coord = nil
	if got, err := unread.RepairCode(t.Context()); err == nil {
		t.Errorf("a roster nobody can read is answered %+v, want an error", got)
	}
}

// A GITLET NODE CARRIES OUT ONLY A REPAIR THE FLEET SIGNED, NAMED IT IN AND SENT
// ONCE: one signed by nobody or under another key, one for other nodes, one at a
// version this build does not speak, one past its deadline and a copy of one
// taken already are answered with nothing, and nothing is repaired.
//
// Mutation: take one whatever its signature, its nodes or its version, or serve
// with no guard on its id, and a row goes red.
func TestAGitletNodeTakesOnlyARepairTheFleetSentIt(t *testing.T) {
	t.Parallel()
	ours, theirs := repairKeys(t, "the fleet's own key material"), repairKeys(t, "somebody else's key material")
	ask := func(wire *codeRepairWireT, change func(*codeRepairAsk)) []byte {
		t.Helper()
		a := codeRepairAsk{Version: codeRepairVersion, ID: signedask.NewID(), Deadline: time.Now().Add(time.Minute),
			Nodes: []string{"git-a", "git-b"}}
		change(&a)
		sealed, err := wire.SealRequest(a)
		if err != nil {
			t.Fatal(err)
		}
		return sealed
	}
	asIs := func(*codeRepairAsk) {}
	h := &repairedHost{damaged: []cache.DamagedCopy{{Repo: "id-web", Name: "web", Why: cache.UnrepairedFailed}}}
	taken := ours.Guard(signedasktest.Uncounted)
	t.Cleanup(taken.Close)
	answer := answerCodeRepair(ours, taken, "git-a", h)
	good := ask(ours, asIs)
	reply, err := answer(t.Context(), good)
	if err != nil || h.asked.Load() != 1 {
		t.Fatalf("premise: the fleet's own repair is taken once: %v, asked %d times", err, h.asked.Load())
	}
	if got, why, err := ours.OpenReply(reply, "another asking"); err == nil && why == "" {
		t.Errorf("an answer to one asking opens as another's: %+v", got)
	}
	for name, raw := range map[string][]byte{
		"signed by nobody":         []byte(`{"v":1,"id":"x","nodes":["git-a"]}`),
		"signed under another key": ask(theirs, asIs),
		"for other nodes":          ask(ours, func(a *codeRepairAsk) { a.Nodes = []string{"git-b"} }),
		"at another version":       ask(ours, func(a *codeRepairAsk) { a.Version++ }),
		"past its deadline":        ask(ours, func(a *codeRepairAsk) { a.Deadline = time.Now().Add(-2 * codeRepairClockAllowance) }),
		"taken already":            good,
	} {
		if reply, err := answer(t.Context(), raw); !errors.Is(err, errCodeRepairNotTaken) || reply != nil {
			t.Errorf("a repair %s was answered %q (%v), want nothing", name, reply, err)
		}
	}
	if n := h.asked.Load(); n != 1 {
		t.Errorf("the node's copies were repaired %d times, want once", n)
	}
}

// AN ANSWER NAMES FIFTY COPIES AND COUNTS THEM ALL, whatever one node or all of
// them hold: a disk that failed under a thousand repositories is one answer of a
// few kilobytes. Mutation: count what is named, or name them all.
func TestAnAskingNamesFiftyCopiesAndCountsTheRest(t *testing.T) {
	t.Parallel()
	const each = codeCopiesNamed + 10
	damaged := func() *repairedHost {
		h := &repairedHost{}
		for i := range each {
			h.damaged = append(h.damaged, cache.DamagedCopy{Name: fmt.Sprintf("repo-%03d", i), Why: cache.UnrepairedFailed})
		}
		return h
	}
	roles := []string{"data", "gitlet"}
	e := repairFleet(t, map[string][]string{"git-a": roles, "git-b": roles},
		map[string]*repairedHost{"git-a": damaged(), "git-b": damaged()})
	got, err := e.RepairCode(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got.Copies != 2*each || len(got.Named) != codeCopiesNamed || got.Named[1] != (CodeCopy{"repo-000", "git-b",
		cache.UnrepairedFailed}) {
		t.Errorf("%d copies and %d of them named, the second %+v; want %d, %d, the first repository's on git-b",
			got.Copies, len(got.Named), got.Named[min(1, len(got.Named))], 2*each, codeCopiesNamed)
	}
}

// A WITHDRAWN ANSWERER'S IDS LEAVE THE GAUGE, as a code search's do
// ([TestAWithdrawnCodeSearchAnswerersIDsLeaveTheGauge]), and a node with no
// broker serves nobody and withdraws nothing.
//
// Mutation: withdraw the answerer and keep its guard, and the gauge reads its
// one id for the life of the process.
func TestAWithdrawnCodeRepairAnswerersIDsLeaveTheGauge(t *testing.T) {
	t.Parallel()
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	e := repairFleet(t, map[string][]string{"git-a": {"data", "gitlet"}}, nil)
	e.metrics = rec
	withdraw, err := e.serveCodeRepair(t.Context(), "git-a", &repairedHost{})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := e.RepairCode(t.Context()); err != nil || !got.Coverage.Complete {
		t.Fatalf("premise: the node answers itself over the broker: %+v, %v", got, err)
	}
	if n := idsHeldOf(rec, codeRepairChannel); n != 1 {
		t.Errorf("after one repair the answerer holds %v ids, want 1", n)
	}
	if err := withdraw(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := idsHeldOf(rec, codeRepairChannel); n != 0 {
		t.Errorf("a withdrawn answerer still holds %v ids", n)
	}
	alone, err := (&Engine{}).serveCodeRepair(t.Context(), "git-a", &repairedHost{})
	if err != nil || alone(t.Context()) != nil {
		t.Errorf("a node with no broker serves nobody: %v", err)
	}
	if got, err := (&Engine{}).RepairCode(t.Context()); err != nil || got.Copies != 0 || got.Coverage.Complete {
		t.Errorf("a node with no broker and no Gitlet answers %+v (%v), want nobody asked", got, err)
	}
}
