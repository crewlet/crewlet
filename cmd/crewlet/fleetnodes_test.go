package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/iam"
)

// fakeFleet is a node that tells node-b what to do and says how the fleet stands, with
// the ENGINE'S OWN shapes: what a node says of itself is an [engine.AwayNode], and a
// refusal is api.RenderNodeRefusal's.
type fakeFleet struct {
	server *httptest.Server
	refuse error
	// stands is each GET /fleet's answer in turn, the last one kept.
	stands []fleetStands

	mu    sync.Mutex
	asked []string // each order, as it was posted
}

// fleetStands is one answer of GET /fleet: the nodes that run and the one that is away,
// no answer, or that of what stands in for a node whose engine failed. A command hears of
// no answer from the second in a row: its connection asks once more by itself.
type fleetStands struct {
	runs   []string
	away   *engine.AwayNode
	silent bool
	failed http.Handler
}

func newFakeFleet(t *testing.T, stands ...fleetStands) *fakeFleet {
	t.Helper()
	f := &fakeFleet{stands: stands}
	f.server = httptest.NewServer(asEngine(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Method == http.MethodPost {
			f.asked = append(f.asked, r.URL.RequestURI())
			if refusal, refused := api.RenderNodeRefusal("node-b", f.refuse); refused {
				refusal.Write(w)
				return
			}
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(engine.AwayNode{Node: "node-b", Reason: coord.AwayRestart,
				State: coord.AwayDraining, InFlight: 2})
			return
		}
		now := f.stands[0]
		if len(f.stands) > 1 {
			f.stands = f.stands[1:]
		}
		if now.silent {
			// AS A NODE THAT GOES DOWN LEAVES IT: the connection ends with no answer.
			panic(http.ErrAbortHandler)
		}
		if now.failed != nil {
			now.failed.ServeHTTP(w, r)
			return
		}
		answer := struct {
			Nodes []map[string]string `json:"nodes"`
			Away  []engine.AwayNode   `json:"away"`
		}{Away: []engine.AwayNode{}}
		for _, id := range now.runs {
			answer.Nodes = append(answer.Nodes, map[string]string{"id": id})
		}
		if now.away != nil {
			answer.Away = append(answer.Away, *now.away)
		}
		_ = json.NewEncoder(w).Encode(answer)
	})))
	t.Cleanup(f.server.Close)
	return f
}

// AN ORDER IS SENT AS IT WAS TYPED, the node named twice in the request and once at the
// terminal, and what the node says of itself is what is printed. A drain and a stop have no mode
// to start in, a start has nothing to hurry or to force, and an order that names nobody reaches
// no node.
//
// Mutation: swap the verbs; drop -now or -force; send a drain or a stop a mode, or a start either.
func TestAFleetOrderIsSentAsItWasTyped(t *testing.T) {
	t.Parallel()
	node := newFakeFleet(t)
	conf := bootstrapForURL(t, node.server.URL)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"restart", "node-b", conf}, "/fleet/restart/node-b?confirm=node-b"},
		{[]string{"restart", "node-b", "-mode", "maintenance", "-now", conf},
			"/fleet/restart/node-b?confirm=node-b&mode=maintenance&now=true"},
		{[]string{"drain", "node-b", conf, "-force"}, "/fleet/drain/node-b?confirm=node-b&force=true"},
		{[]string{"start", "node-b", conf, "-mode", "normal"}, "/fleet/start/node-b?confirm=node-b&mode=normal"},
		{[]string{"stop", "node-b", conf}, "/fleet/stop/node-b?confirm=node-b"},
		{[]string{"stop", "node-b", "-now", "-force", conf}, "/fleet/stop/node-b?confirm=node-b&force=true&now=true"},
	} {
		out, stderr, err := cli(t, append([]string{"fleet"}, tc.args...)...)
		if err != nil || out != "node-b is restarting (2 still running).\n" {
			t.Errorf("fleet %v: %v, printed %q\n%s", tc.args, err, out, stderr)
		}
		if got := node.asked[len(node.asked)-1]; got != tc.want {
			t.Errorf("fleet %v asked %s, want %s", tc.args, got, tc.want)
		}
	}
	asked := len(node.asked)
	for _, args := range [][]string{
		{"drain", "node-b", conf, "-mode", "maintenance"},
		{"stop", "node-b", conf, "-mode", "normal"},
		{"start", "node-b", conf, "-now"},
		{"start", "node-b", conf, "-force"},
		{"restart", "-config", conf},
	} {
		if _, stderr, err := cli(t, append([]string{"fleet"}, args...)...); err == nil || len(node.asked) != asked {
			t.Errorf("fleet %v = %v, and asked %v\n%s", args, err, node.asked[asked:], stderr)
		}
	}
}

// A REFUSED ORDER SAYS WHY AND WHAT TO DO, in the node's words. One that got no answer
// may have been taken, and says so.
//
// Mutation: say an unanswered order was refused.
func TestARefusedFleetOrderSaysWhatToDo(t *testing.T) {
	t.Parallel()
	node := newFakeFleet(t)
	conf := bootstrapForURL(t, node.server.URL)
	node.refuse = &engine.OthersAway{Nodes: []coord.NodeAway{{Node: "node-c", Reason: coord.AwayRestart}}}
	_, _, err := cli(t, "fleet", "restart", "node-b", conf)
	if refused, _ := errors.AsType[*nodeRefusal](err); refused == nil || refused.Code != string(httpjson.CodeNodesAway) ||
		!strings.Contains(err.Error(), "node-c is restarting") || !strings.Contains(err.Error(), "force") {
		t.Errorf("a restart refused for another node's = %v, want that node and the way past it", err)
	}
	node.server.CloseClientConnections()
	node.server.Close()
	if _, stderr, err := cli(t, "fleet", "restart", "node-b", conf); err == nil || !strings.Contains(stderr, "unknown") {
		t.Errorf("an order nobody answered = %v, and says %q", err, stderr)
	}
}

// A NODE THAT RUNS IS WHAT A START IS FOR, so finding it does is no failure: a script that starts
// a node goes on. In the mode it named the node doesn't run, and one that was told to drain takes
// no work: both are.
//
// Mutation: fail in every case, or in none; wait for a node that was told nothing.
func TestAStartOfANodeThatRunsIsDone(t *testing.T) {
	t.Parallel()
	node := newFakeFleet(t)
	node.refuse = engine.ErrNodeRunning
	conf := bootstrapForURL(t, node.server.URL)
	if out, _, err := cli(t, "fleet", "start", "node-b", "-wait", conf); err != nil || out != "node-b runs already.\n" {
		t.Errorf("a start of a node that runs = %v, printed %q", err, out)
	}
	if out, _, err := cli(t, "fleet", "start", "node-b", "-mode", "maintenance", conf); err == nil ||
		!strings.Contains(err.Error(), "Restart the node") || out != "" {
		t.Errorf("a start in maintenance of a node that runs = %v, printed %q, want that a restart does it", err, out)
	}
	node.refuse = engine.ErrNodeDrained
	if out, _, err := cli(t, "fleet", "start", "node-b", conf); err == nil || !strings.Contains(err.Error(), "drain") || out != "" {
		t.Errorf("a start of a drained node = %v, printed %q, want that it takes no work", err, out)
	}
}

// cutOff is what a node says that runs and can't reach the rest of the fleet.
const cutOff = "This node couldn't reach the rest of the fleet. Try again in a moment."

func isCutOff(w http.ResponseWriter, _ *http.Request) {
	httpjson.FailWith(w, http.StatusServiceUnavailable, httpjson.CodeUnavailable, map[string]string{"detail": cutOff})
}

// -wait FOLLOWS THE NODE UNTIL IT HAS DONE WHAT IT WAS TOLD, saying each thing once, past
// the silence of a node that is itself the one asked. It fails where the node won't do
// it: one that was to be back and isn't, one its machine stopped instead, a drained or a
// stopped one that somebody brought back, one that somebody stopped, and one whose engine can't
// run, with what keeps it.
//
// Mutation: end at the first silence; say that a node which answers doesn't, or drop its
// reason; read a node in neither list as back; follow a node
// that is overdue, that was stopped, or whose engine can't run; end a drain before it is
// drained, or a restart once it is; take another node's word that it is stopped for this one's.
func TestWaitingFollowsANodeUntilItIsDone(t *testing.T) {
	t.Parallel()
	is := func(reason coord.AwayReason, state coord.AwayState, over ...func(*engine.AwayNode)) fleetStands {
		n := &engine.AwayNode{Node: "node-b", Reason: reason, State: state}
		for _, set := range over {
			set(n)
		}
		return fleetStands{runs: []string{"node-a"}, away: n}
	}
	running := func(n int) func(*engine.AwayNode) { return func(a *engine.AwayNode) { a.InFlight = n } }
	overdue := func(a *engine.AwayNode) { a.Overdue = true }
	failed := func(next time.Time) func(*engine.AwayNode) {
		return func(a *engine.AwayNode) {
			a.Failed = &engine.AwayFailure{Error: "no such key", Tries: 2, NextTry: next}
		}
	}
	again := time.Date(2026, 4, 1, 11, 59, 14, 0, time.Local)
	silent, back, neither := fleetStands{silent: true}, fleetStands{runs: []string{"node-a", "node-b"}},
		fleetStands{runs: []string{"node-a"}}
	restart, drain, stop := coord.AwayRestart, coord.AwayDrain, coord.AwayStop
	apart := fleetStands{failed: http.HandlerFunc(isCutOff)}
	by := func(a *engine.AwayNode) { a.By = "ada" }
	warns := func(a *engine.AwayNode) { a.Warning = "its start can lose messages" }
	standIn := func(node string, down engineparent.Waiting, says *engine.DownNode) fleetStands {
		t.Helper()
		boot, err := api.NewStandIn(bootstrapFor(t, 1), node, down, says)
		if err != nil {
			t.Fatal(err)
		}
		return fleetStands{failed: boot.Handler()}
	}
	cantRun := standIn("node-b", engineparent.Waiting{Failure: engineparent.Failure{Error: "the broker didn't answer"},
		Tries: 1}, &engine.DownNode{})
	stopped := func(node string) fleetStands {
		t.Helper()
		ada := engineparent.Stopped{By: "ada", ByKind: iam.ActorHuman, Since: again}
		return standIn(node, engineparent.Waiting{Stopped: &ada}, engine.NewStoppedNode(bootstrapFor(t, 1), node, ada, engine.DownNodeFiles{}))
	}
	for name, tc := range map[string]struct {
		op     engine.NodeOp
		stands []fleetStands
		says   []string
		fails  string
	}{
		"a restart": {op: engine.NodeRestart, stands: []fleetStands{
			is(restart, coord.AwayDraining, running(2)), is(restart, coord.AwayDraining, running(1)),
			is(restart, coord.AwayDraining, running(1)), is(restart, coord.AwayDrained),
			is(restart, coord.AwayWaiting, func(a *engine.AwayNode) { a.Waits = "node-c isn't running" }),
			is(restart, coord.AwayGone), silent, silent, is(restart, coord.AwayStarting), back,
		}, says: []string{"node-b is restarting (1 still running).", "node-b is restarting.",
			"node-b is restarting (waiting: node-c isn't running).", "node-b is restarting (down now).",
			"BASE doesn't answer now. It is asked again until it does.", "node-b is starting.", "node-b is back."}},
		"a start": {op: engine.NodeStart, stands: []fleetStands{
			is(restart, coord.AwayGone), silent, silent, is(restart, coord.AwayStarting), back,
		}, says: []string{"node-b is restarting (down now).",
			"BASE doesn't answer now. It is asked again until it does.", "node-b is starting.", "node-b is back."}},
		"a drain": {op: engine.NodeDrain, stands: []fleetStands{
			is(drain, coord.AwayDraining, running(1)), is(drain, coord.AwayDrained), neither,
		}, says: []string{"node-b is draining (1 still running).", "node-b is drained."}},
		"one that isn't back": {op: engine.NodeRestart, stands: []fleetStands{
			is(restart, coord.AwayGone, overdue)}, fails: "was to be back by now"},
		"one that was stopped": {op: engine.NodeRestart, stands: []fleetStands{
			is(coord.AwayStop, coord.AwayDraining), neither}, says: []string{"node-b is stopping."}, fails: "isn't running"},
		"one that crashed on its way": {op: engine.NodeRestart, stands: []fleetStands{
			is(coord.AwayStart, coord.AwayStarting), is(coord.AwayStart, coord.AwayGone), is(coord.AwayStart, coord.AwayStarting),
			is(coord.AwayStart, coord.AwayJoining), back},
			says: []string{"node-b is starting.", "node-b is starting (down now).", "node-b is starting.",
				"node-b is about to take work again.", "node-b is back."}},
		"a drained one that was restarted": {op: engine.NodeDrain, stands: []fleetStands{back}, fails: "takes work again"},
		"a stop": {op: engine.NodeStop, stands: []fleetStands{
			is(stop, coord.AwayDraining, running(1)),
			is(stop, coord.AwayWaiting, func(a *engine.AwayNode) { a.Waits = "ceo still works in a box on node-b" }),
			is(stop, coord.AwayStopped, by), back,
		}, says: []string{"node-b is stopping (1 still running).",
			"node-b is stopping (waiting: ceo still works in a box on node-b).", "node-b is stopped."}},
		"a stop of the node that is asked": {op: engine.NodeStop, stands: []fleetStands{
			is(stop, coord.AwayDraining), silent, silent, stopped("node-b")}, says: []string{"node-b is stopping.",
			"BASE doesn't answer now. It is asked again until it does.", "node-b is stopped."}},
		"a stop of one that the broker needs": {op: engine.NodeStop, stands: []fleetStands{
			is(stop, coord.AwayDraining), apart, apart, is(stop, coord.AwayStopped, by)}, says: []string{"node-b is stopping.",
			"BASE has no word of node-b now. It is asked again until it does.", "  " + cutOff, "node-b is stopped."}},
		"a stop that its machine finished": {op: engine.NodeStop, stands: []fleetStands{
			is(stop, coord.AwayStopped, by, overdue)}, says: []string{"node-b is stopped."}},
		"a stop that leaves what may be the last whole copies": {op: engine.NodeStop, stands: []fleetStands{
			is(stop, coord.AwayDraining), is(stop, coord.AwayDraining, warns), is(stop, coord.AwayStopped, by, warns)},
			says: []string{"node-b is stopping.", "Warning: its start can lose messages.", "node-b is stopped."}},
		"a stopped one that was started": {op: engine.NodeStop, stands: []fleetStands{back}, fails: "takes work again"},
		"a stop, asked of another that is stopped": {op: engine.NodeStop, stands: []fleetStands{stopped("node-c")},
			fails: "says that it is stopped"},
		"a restart of one that is stopped": {op: engine.NodeRestart, stands: []fleetStands{
			is(stop, coord.AwayStopped, by)},
			fails: "node-b is stopped: ada stopped it, and `crewlet fleet start node-b` has it started"},
		"a restart of one that is stopped, asked of itself": {op: engine.NodeRestart,
			stands: []fleetStands{stopped("node-b")}, fails: "says that it is stopped"},
		"a start of one that was stopped with its machine": {op: engine.NodeStart, stands: []fleetStands{
			is(stop, coord.AwayStopped, by, overdue)},
			fails: "node-b is stopped: ada stopped it, and nothing there answers any longer: start its service, or its machine"},
		"one whose engine can't run": {op: engine.NodeRestart, stands: []fleetStands{
			is(restart, coord.AwayGone), silent, silent, cantRun},
			says: []string{"node-b is restarting (down now).",
				"BASE doesn't answer now. It is asked again until it does."}, fails: "The broker didn't answer"},
		"one the fleet says that of": {op: engine.NodeRestart, stands: []fleetStands{
			is(restart, coord.AwayFailed, failed(again))},
			fails: "node-b can't run its engine: no such key\n\nIt has failed 2 times. It is started again at 11:59:14, " +
				"or at once by `crewlet fleet start node-b`."},
		"one that what runs it starts again": {op: engine.NodeRestart, stands: []fleetStands{
			is(restart, coord.AwayGone, failed(time.Time{}))}, fails: "What runs the node starts it again"},
		"one that failed and starts again": {op: engine.NodeRestart, stands: []fleetStands{
			is(restart, coord.AwayStarting, failed(again)), back}, says: []string{"node-b is starting.", "node-b is back."}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			node := newFakeFleet(t, tc.stands...)
			client, err := nodeClientFor(tokenEnviron(cliFixtureToken), []string{"-api", node.server.URL}, "test",
				t.Output(), nil)
			if err != nil {
				t.Fatal(err)
			}
			// One that would ask on for good is cut short, and fails the case.
			ctx, cancel := context.WithTimeout(t.Context(), drainProbeBudget)
			defer cancel()
			var out strings.Builder
			err = followOrder(ctx, client, tc.op, awayNodeView{Node: "node-b", Reason: restart,
				State: coord.AwayDraining, InFlight: 2}, time.Millisecond, &out)
			if (err != nil) != (tc.fails != "") || err != nil && !strings.Contains(err.Error(), tc.fails) {
				t.Errorf("it ended with %v, want %q", err, tc.fails)
			}
			var said []string
			if out.Len() > 0 {
				said = strings.Split(strings.TrimSpace(strings.ReplaceAll(out.String(), node.server.URL, "BASE")), "\n")
			}
			if !slices.Equal(said, tc.says) {
				t.Errorf("it said\n%q\nwant\n%q", said, tc.says)
			}
		})
	}

	node := newFakeFleet(t, silent)
	client := &nodeClient{base: node.server.URL, http: node.server.Client()}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := followOrder(ctx, client, engine.NodeRestart, awayNodeView{Node: "node-b"}, time.Hour, t.Output()); err == nil {
		t.Error("a wait that was given up ended as if the node were back")
	}
}

// inProcess answers a client's requests with a handler, and no connection.
type inProcess struct{ http.Handler }

func (p inProcess) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	return w.Result(), nil
}

// A WAIT THAT HAS NO WORD OF ITS NODE ENDS once a restart would long have been over, counted
// from the last word there was, since what a stop waits for can take hours. It says where the
// word is, as after the stop of a node that the broker needs, of which no other says anything
// until it is started.
//
// Mutation: ask on for good; count from the order; say no more than the last refusal.
func TestAWaitWithNoWordOfItsNodeEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const works = 3 * time.Hour
		began := time.Now()
		node := inProcess{asEngine(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if time.Since(began) > works {
				isCutOff(w, r)
				return
			}
			httpjson.Write(w, http.StatusOK, map[string]any{"away": []engine.AwayNode{
				{Node: "node-b", Reason: coord.AwayStop, State: coord.AwayDraining, InFlight: 1}}})
		}))}
		client := &nodeClient{base: "http://node-a.example", http: &http.Client{Transport: node}}
		err := followOrder(t.Context(), client, engine.NodeStop, awayNodeView{Node: "node-b"}, followEvery, t.Output())
		if err == nil || !strings.HasPrefix(err.Error(), "no word of node-b has come for 10 minutes: ") ||
			!strings.Contains(err.Error(), cutOff) || !strings.HasSuffix(err.Error(), "at its own address (-api)") {
			t.Errorf("it ended with %v, want where to ask and why there is no word", err)
		}
		if took := time.Since(began); took < works+engine.NodeReturnWait() || took > works+engine.NodeReturnWait()+3*followEvery {
			t.Errorf("it ended %s after the order, want %s after the last word, at %s", took, engine.NodeReturnWait(), works)
		}
	})
}
