package screen_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/httprelay"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
	"github.com/crewlet/crewlet/internal/tools"
)

// The fleet's half of a watch over real bridges: a box's post landing on one
// node reaches the hub on the seat's holder through the bridges' relay, and
// the holder's broadcast reaches a viewer's stream on the node it landed on.

// fleetWithin bounds a wait on a step of the case, every one of them in memory
// or on loopback: a minute is a hang, never a slow machine.
const fleetWithin = time.Minute

// bridgeOpenings is a bridge's openings as a view server finds a job's hub, as
// the engine adapts them: the bridge's verdict, and its screen as the hub it
// is.
type bridgeOpenings struct{ bridge *mcpbridge.Bridge }

func (o bridgeOpenings) Opening(seat uuid.UUID, turn, launch string) (*screen.Hub, httprelay.Verdict) {
	b, verdict := o.bridge.ScreenOf(seat, turn, launch)
	hub, _ := b.(*screen.Hub)
	return hub, verdict
}

// fleetNode is one engine node of the case: its bridge on its own listener,
// joined to the fleet, and the view server answering for the seats it holds.
type fleetNode struct {
	bridge *mcpbridge.Bridge
	server *httptest.Server
	node   string
	owner  string
}

// startedQueue is a started client of broker, stopped as t ends.
func startedQueue(t *testing.T, broker *memory.Broker) *memory.Queue {
	t.Helper()
	q := broker.Client()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	return q
}

// joinNode starts node on broker and leases: its bridge, minting address as
// the fleet's one address for a box, joined to the fleet, and its view server.
func joinNode(t *testing.T, broker *memory.Broker, leases *coordmemory.Backend, wires *screen.Wires, node,
	address string, server *httptest.Server) *fleetNode {
	t.Helper()
	bridge, err := mcpbridge.New(mcpbridge.Options{Clock: fleettime.New(nil, nil), Material: runtoken.OneKey("k", "fleet-key"), BaseURL: address})
	if err != nil {
		t.Fatalf("mcpbridge.New: %v", err)
	}
	mux := http.NewServeMux()
	mux.Handle(mcpbridge.PathPrefix+"{token}", bridge.Handler())
	mux.Handle(mcpbridge.BrowserPattern, bridge.BrowserHandler())
	server.Config.Handler = mux
	n := &fleetNode{bridge: bridge, server: server, node: node, owner: node + ":" + uuid.NewString()}
	leave, err := bridge.Join(t.Context(), mcpbridge.FleetOptions{Fabric: startedQueue(t, broker), Leases: leases,
		Held: signedasktest.Uncounted,
		Node: node, Owner: n.owner, Keyring: recordseal.OneKey("k", "fleet keyring"), HolderWait: fleetWithin,
		Answers: queue.NewAnswerBudget(nil)})
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	t.Cleanup(func() { _ = leave(context.WithoutCancel(t.Context())) })
	stop, err := screen.ServeViews(t.Context(), screen.ViewServerOptions{Node: node, Owner: n.owner,
		Held:   signedasktest.Uncounted,
		Broker: startedQueue(t, broker), Wires: wires, Openings: bridgeOpenings{bridge: bridge},
		Answers: queue.NewAnswerBudget(nil)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
	return n
}

// postFrame posts a frame numbered seq, of one boot, to the job's browser
// routes at url, answering the status.
func postFrame(t *testing.T, client *http.Client, url string, seq int64) int {
	t.Helper()
	body := quietJPEG(t)
	meta, err := json.Marshal(browser.FrameMeta{V: 1, Boot: "00000000000000c1", Seq: seq, Tab: "t1",
		Capture: browser.CaptureScreencast, AtMS: 1, Width: 8, Height: 8, DeviceWidth: 8, DeviceHeight: 8,
		PageScale: 1, Bytes: len(body)})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url+"/frame", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", browser.FrameType)
	req.Header.Set(browser.FrameHeader, string(meta))
	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("post a frame: %v", err)
	}
	defer res.Body.Close()
	return res.StatusCode
}

// next is the next record s hands its reader that holds, waiting for it within
// fleetWithin.
func next(t *testing.T, what string, s *screen.Stream, holds func(screen.Record) bool) screen.Record {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), fleetWithin)
	defer cancel()
	for {
		for {
			r, ok, err := s.Take()
			if err != nil {
				t.Fatalf("the stream ended %v before it was handed %s", err, what)
			}
			if !ok {
				break
			}
			if holds(r) {
				return r
			}
		}
		select {
		case <-s.Ready():
		case <-ctx.Done():
			t.Fatalf("the stream was not handed %s within %s", what, fleetWithin)
		}
	}
}

// quietJPEG is an 8 by 8 JPEG, the size postFrame's metadata names.
func quietJPEG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// readyAtFloor is a browser its launch readied at the Chromium floor, whose
// screen its box's relay shows.
func readyAtFloor() *types.ExecutorBrowser {
	return &types.ExecutorBrowser{State: browser.EnsureReady, Chromium: "153.0.7000.1",
		ChromiumMajor: browser.MinChromiumMajor, Build: browser.BuildUntested, Sandbox: browser.SandboxRequired}
}

// records is a stand-in for the fleet's run records, holding one.
type records struct{ run sandbox.PendingRun }

func (r records) Get(context.Context, string) (sandbox.PendingRun, bool, error) {
	return r.run, true, nil
}

// A BOX'S POST ON ONE NODE REACHES A VIEWER THROUGH THE HOLDER: two engine
// nodes' bridges joined on one broker, node B holding the seat and the job's
// hub, node A the address the box posts to and a viewer's stream. A frame
// posted to A before anybody watches reaches B's hub through the relay and is
// dropped; once A's follower has asked B to watch, the next frame posted to A
// reaches B's hub, which broadcasts it, and A's stream is handed it.
//
// Mutation: ask the node the viewer is on rather than the seat's holder, and
// the frame posted once a person watches never reaches the stream.
func TestABoxsPostOnOneNodeReachesAViewerThroughTheHolder(t *testing.T) {
	t.Parallel()
	broker, leases := memory.NewBroker(), coordmemory.New()
	wires, err := screen.NewWires(recordseal.OneKey("k1", "the fleet case's key material"))
	if err != nil {
		t.Fatal(err)
	}
	serverA, serverB := httptest.NewServer(http.NotFoundHandler()), httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(serverA.Close)
	t.Cleanup(serverB.Close)
	a := joinNode(t, broker, leases, wires, "node-a", serverA.URL, serverA)
	b := joinNode(t, broker, leases, wires, "node-b", serverA.URL, serverB)

	seatRole := &org.Role{Name: "Engineer", DeclaredHandle: "dev"}
	turn := &turnctx.Turn{RunID: "run-1", Seat: seatRole,
		Org: &org.Organization{Name: "Nimbus", Roles: []*org.Role{seatRole}}}
	seat := uuid.MustParse(turn.AgentID())
	if lease, _, err := leases.TryAcquire(t.Context(), coord.SeatResource(seat),
		coord.AcquireOptions{Owner: b.owner, TTL: time.Minute}); err != nil || lease == nil {
		t.Fatalf("hold the seat for node B: %v", err)
	}
	publisher, err := screen.NewPublisher(screen.PublisherOptions{Broker: startedQueue(t, broker), Wires: wires})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { publisher.Close(context.WithoutCancel(t.Context())) })
	hub, err := screen.NewHub(screen.HubOptions{Launch: uuid.MustParse(crossJob), Turn: "run-1", Seat: "dev",
		Serving: true, Limits: screen.NewLimits(nil), Publisher: publisher})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hub.Close(false) })
	endpoint := b.bridge.Open(t.Context(), &mcpbridge.Session{RunID: "run-1", Launch: crossJob, Handle: "dev",
		Role: "Engineer", Surface: tools.NewSurface("execute", tools.NewRegistry().Snapshot(), nil).ForTurn(turn),
		Browser: hub})
	if endpoint == "" {
		t.Fatal("node B minted no endpoint for the run")
	}
	b.bridge.SeatReady(seat)
	routes := mcpbridge.BrowserURL(endpoint)
	if got := postFrame(t, a.server.Client(), routes, 1); got != http.StatusNoContent {
		t.Fatalf("a frame posted to node A was answered %d, want 204 from the holder", got)
	}

	followers, err := screen.NewFollowers(t.Context(), screen.FleetOptions{Node: a.node,
		Broker: startedQueue(t, broker), Leases: leases, Wires: wires,
		Records: records{run: sandbox.PendingRun{TurnID: "run-1", AgentID: seat.String(), LaunchID: crossJob,
			Status: sandbox.StatusRunning, Launch: sandbox.LaunchRecord{Browser: readyAtFloor()}}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { followers.Close(context.WithoutCancel(t.Context())) })
	admitted, err := followers.Admit(screen.WatchSpec{Run: sandbox.PendingRun{TurnID: "run-1",
		AgentID: seat.String(), LaunchID: crossJob, Status: sandbox.StatusRunning,
		Launch: sandbox.LaunchRecord{Browser: readyAtFloor()}}, Found: true, LaunchID: uuid.MustParse(crossJob),
		Session: uuid.New(), Person: uuid.New(), Name: "jane"})
	if err != nil {
		t.Fatal(err)
	}
	stream, err := followers.Watch(t.Context(), admitted)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stream.Close)
	next(t, "the holder's ready view", stream, func(r screen.Record) bool {
		return r.View != nil && r.View.Outcome == screen.OutcomeReady && len(r.View.Watchers) == 1
	})
	if got := postFrame(t, a.server.Client(), routes, 2); got != http.StatusNoContent {
		t.Fatalf("a frame posted to node A once watched was answered %d, want 204", got)
	}
	got := next(t, "a frame", stream, func(r screen.Record) bool { return r.Frame != nil })
	if got.Frame.Seq != 2 {
		t.Errorf("the stream was handed frame %d first, want frame 2, the first posted once a person watched",
			got.Frame.Seq)
	}
}
