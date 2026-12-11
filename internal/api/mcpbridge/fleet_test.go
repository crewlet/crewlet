package mcpbridge_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/httprelay"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
	"github.com/crewlet/crewlet/internal/toolsession/toolsessiontest"
)

// --- a fleet of bridges ----------------------------------------------------

// fleetOf is bridges joined over one broker and one lease table, every one
// mounted on a route of its own and minting the FIRST member's address as the
// fleet's — a box dials that node whichever node holds its run's seat.
type fleetOf struct {
	broker  *memory.Broker
	leases  *coordmemory.Backend
	members []*member
	// leases held per owner, so a seat can be handed from one to another.
	held map[string]*coord.Lease
}

// member is one node of a fleetOf.
type member struct {
	bridge *mcpbridge.Bridge
	server *httptest.Server
	node   string
	owner  string
	// leave takes the member's bridge out of the fleet, as its process
	// stopping does.
	leave queue.Unsubscribe
}

// newFleet starts n members. holderWait bounds how long a call waits for a
// holder.
func newFleet(t *testing.T, n int, holderWait time.Duration) *fleetOf {
	t.Helper()
	return newFleetOn(t, coordmemory.New(), n, holderWait)
}

// newFleetOn is [newFleet] over leases, the lease table its members share.
func newFleetOn(t *testing.T, leases *coordmemory.Backend, n int, holderWait time.Duration) *fleetOf {
	t.Helper()
	keys := make([]runtoken.Material, n)
	for i := range keys {
		keys[i] = runtoken.OneKey("k", "test-key")
	}
	return newFleetKeyed(t, leases, keys, holderWait)
}

// newFleetKeyed is [newFleetOn] with a member per keyring, whose bridge signs
// and verifies a box's token under it.
func newFleetKeyed(t *testing.T, leases *coordmemory.Backend, keys []runtoken.Material,
	holderWait time.Duration) *fleetOf {
	t.Helper()
	n := len(keys)
	f := &fleetOf{broker: memory.NewBroker(), leases: leases, held: map[string]*coord.Lease{}}
	servers := make([]*httptest.Server, n)
	muxes := make([]*http.ServeMux, n)
	for i := range n {
		muxes[i] = http.NewServeMux()
		servers[i] = httptest.NewServer(muxes[i])
		t.Cleanup(servers[i].Close)
	}
	for i := range n {
		bridge := bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil), Material: keys[i], BaseURL: servers[0].URL})
		muxes[i].Handle(mcpbridge.PathPrefix+"{token}", bridge.Handler())
		muxes[i].Handle(mcpbridge.ServerPattern, bridge.Handler())
		node := "node-" + string(rune('a'+i))
		m := &member{bridge: bridge, server: servers[i], node: node}
		f.join(t, m, holderWait)
		f.members = append(f.members, m)
	}
	return f
}

// join makes m's bridge one of the fleet's, under a new incarnation of its
// node.
func (f *fleetOf) join(t *testing.T, m *member, holderWait time.Duration) {
	t.Helper()
	q := f.broker.Client()
	if err := q.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	m.owner = m.node + ":" + uuid.NewString()
	leave, err := m.bridge.Join(t.Context(), mcpbridge.FleetOptions{
		Held:   signedasktest.Uncounted,
		Fabric: q, Leases: f.leases, Node: m.node, Owner: m.owner,
		Keyring: recordseal.OneKey("k", "fleet-key"), HolderWait: holderWait,
		Answers: queue.NewAnswerBudget(nil),
	})
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	m.leave = leave
	t.Cleanup(func() { _ = leave(context.Background()) })
}

// seat is the id of the seat every fixture session acts as.
func seat() uuid.UUID { return uuid.MustParse(seatTurn().AgentID()) }

// hold gives the seat's lease to m, taking it from whoever held it.
func (f *fleetOf) hold(t *testing.T, m *member) {
	t.Helper()
	resource := coord.SeatResource(seat())
	for owner, lease := range f.held {
		if _, err := f.leases.Release(t.Context(), resource, owner, lease.Epoch); err != nil {
			t.Fatalf("Release: %v", err)
		}
		delete(f.held, owner)
	}
	lease, _, err := f.leases.TryAcquire(t.Context(), resource,
		coord.AcquireOptions{Owner: m.owner, TTL: time.Minute})
	if err != nil || lease == nil {
		t.Fatalf("acquire the seat for %s: %v", m.owner, err)
	}
	f.held[m.owner] = lease
}

// takeOver is m taking the seat and its running job: the lease, the job's
// session opened again, and the seat marked taken — in a recovery's order.
func (f *fleetOf) takeOver(t *testing.T, m *member, s *mcpbridge.Session) string {
	t.Helper()
	f.hold(t, m)
	url := m.bridge.Open(t.Context(), s)
	if url == "" {
		t.Fatal("the job's session was not opened")
	}
	m.bridge.SeatReady(seat())
	return url
}

// dialWith connects a box's MCP client to url.
func dialWith(t *testing.T, url string, relisted *atomic.Int32) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "coding-agent", Version: "1"}, &mcp.ClientOptions{
		ToolListChangedHandler: func(ctx context.Context, req *mcp.ToolListChangedRequest) {
			if relisted != nil {
				relisted.Add(1)
			}
			_, _ = req.Session.ListTools(ctx, nil)
		},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	sess, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: url, HTTPClient: httpxtest.Pool(t),
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

// --- the contract, relayed -------------------------------------------------

// A RELAYED BRIDGE KEEPS THE WHOLE TOOL SESSION CONTRACT. Every case dials the
// fleet's address — one node — while the run's session lives on another, so
// every gate, every activation's re-list and every cut box crosses the relay,
// event stream included, and is held to exactly what a box dialling its
// holder directly is. The suite's surface is the seat's own wrapped to park
// ([parking]), so its call is relayed to the seat's holder; the cases below
// hold how a seat's holder is found.
func TestTheRelayedBridgeKeepsTheToolSessionContract(t *testing.T) {
	t.Parallel()
	toolsessiontest.Run(t, func(t *testing.T, spec toolsessiontest.Spec) *toolsessiontest.Served {
		f := newFleet(t, 2, 10*time.Second)
		holder := f.members[1]
		calls := &ledger{}
		surface := contractSurface(t, spec)
		session := &mcpbridge.Session{
			RunID: "run-1", Launch: "job-1", Handle: "dev", Role: "Engineer",
			Surface: surface, Ledger: calls, Fence: spec.Fence,
		}
		f.hold(t, holder)
		url := holder.bridge.Open(spec.Context, session)
		if url == "" {
			t.Fatal("no endpoint was minted")
		}
		holder.bridge.SeatReady(seat())
		if !strings.HasPrefix(url, f.members[0].server.URL) {
			t.Fatalf("the endpoint %q is not the fleet's address", url)
		}
		return &toolsessiontest.Served{
			Dial: func(t *testing.T) (mcp.Transport, func()) {
				box := newBoxLine(t)
				return &mcp.StreamableClientTransport{Endpoint: url,
					HTTPClient: &http.Client{Transport: box}}, box.cut
			},
			Dispatcher: mcpbridge.Dispatcher(session),
			End:        func(*testing.T) { holder.bridge.Close(session.RunID) },
			Recorded: func(*testing.T) []toolsessiontest.Recorded {
				var out []toolsessiontest.Recorded
				for _, row := range calls.rows() {
					out = append(out, toolsessiontest.Recorded{Seq: row.Seq, Name: row.Name,
						Output: row.Output, Failed: row.Failed, Images: row.Images, Class: row.Refusal()})
				}
				return out
			},
			UnparsedArguments: toolloop.UnparsedArguments,
		}
	})
}

// --- where a call goes -----------------------------------------------------

// A RUN WHOSE SEAT MOVED IS SERVED BY ITS NEW HOLDER through the address its
// box started with. The node that launched it lets the run's session go with
// the seat, the peer that took the seat opens the job's session again, and the
// box — told its MCP session is gone, as the protocol tells any client whose
// server restarted — connects again through the same URL and reaches the peer.
func TestARunWhoseSeatMovedIsServedByItsNewHolder(t *testing.T) {
	t.Parallel()
	fx := newFixture(t)
	f := newFleet(t, 2, 10*time.Second)
	launcher, peer := f.members[0], f.members[1]
	session := &mcpbridge.Session{RunID: "run-1", Launch: "job-1", Handle: "dev", Role: "Engineer",
		Surface: fx.surface, Ledger: fx.ledger}
	url := f.takeOver(t, launcher, session)

	box := dialWith(t, url, nil)
	if res := callTool(t, box, "read_page", map[string]any{}); res.IsError {
		t.Fatalf("the launcher did not serve its own run: %s", text(res))
	}

	// THE SEAT MOVES: released here, taken there.
	launcher.bridge.ReleaseSeat(seat())
	if launcher.bridge.Live() != 0 {
		t.Fatalf("the launcher still holds %d sessions for a seat it released", launcher.bridge.Live())
	}
	recovered := &ledger{}
	f.takeOver(t, peer, &mcpbridge.Session{RunID: "run-1", Launch: "job-1", LastSeq: 1, Handle: "dev",
		Role: "Engineer", Surface: fx.surface, Ledger: recovered})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := box.CallTool(ctx, &mcp.CallToolParams{Name: "read_page", Arguments: map[string]any{}}); err == nil {
		t.Error("the box's MCP session survived its seat's move; it lived on the node that let it go")
	}
	again := dialWith(t, url, nil)
	if res := callTool(t, again, "post_message", map[string]any{}); res.IsError {
		t.Fatalf("the box could not reach its run's new holder: %s", text(res))
	}
	rows := recovered.rows()
	if len(rows) != 1 || rows[0].Name != "post_message" || rows[0].Seq != 2 {
		t.Errorf("the new holder recorded %+v, want the box's call as the run's second", rows)
	}
}

// A BOX'S CALL IS RELAYED TO ITS SEAT'S HOLDER FROM A NODE WHOSE CLOCK RUNS
// AHEAD of the lease table's by ninety seconds, so the seat's one-minute lease
// is live by the store and past its deadline on the entry's clock. The entry
// takes the store's word and relays the call (the coord package doc, "A lease
// a read hands out is the store's word").
//
// Mutation: judge the lease on the entry's own clock (Bridge.forward), and the
// call waits out its holder wait for a holder it never finds.
func TestABoxsCallIsRelayedToItsHolderFromANodeWhoseClockRunsAhead(t *testing.T) {
	t.Parallel()
	fx := newFixture(t)
	f := newFleetOn(t, &coordmemory.Backend{
		Clock: func() time.Time { return time.Now().Add(-90 * time.Second) },
	}, 2, 10*time.Second)
	url := f.takeOver(t, f.members[1], &mcpbridge.Session{RunID: "run-1", Launch: "job-1",
		Handle: "dev", Role: "Engineer", Surface: fx.surface, Ledger: fx.ledger})
	if !strings.HasPrefix(url, f.members[0].server.URL) {
		t.Fatalf("the endpoint %q is not the fleet's address", url)
	}
	if res := callTool(t, dialWith(t, url, nil), "read_page", map[string]any{}); res.IsError {
		t.Fatalf("the call through the entry was refused: %s", text(res))
	}
	if rows := fx.ledger.rows(); len(rows) != 1 || rows[0].Name != "read_page" {
		t.Errorf("the holder recorded %+v, want the box's one call", rows)
	}
}

// EACH OF A SEAT'S MCP SERVERS IS RELAYED TO THE SEAT'S HOLDER, as the job's
// own endpoint is: a box dials every server beneath the job's endpoint at the
// fleet's address, and the node it lands on, which holds no session for the
// run, hands the call to the one that does — which serves that server.
//
// Mutation: leave [mcpbridge.ServerPattern] out of the relay's mux
// (Bridge.Join), and the holder answers the relayed call Not Found.
func TestEachOfASeatsServersIsRelayedToItsHolder(t *testing.T) {
	t.Parallel()
	f := newFleet(t, 2, 10*time.Second)
	holder := f.members[1]
	calls := &ledger{}
	url := f.takeOver(t, holder, &mcpbridge.Session{RunID: "run-1", Launch: "job-1",
		Handle: "dev", Role: "Engineer", Surface: serversSurface(t), Ledger: calls})
	if !strings.HasPrefix(url, f.members[0].server.URL) {
		t.Fatalf("the endpoint %q is not the fleet's address", url)
	}

	box := dialWith(t, mcpbridge.ServerURL(url, "github"), nil)
	if res := callTool(t, box, "create_issue", map[string]any{}); res.IsError {
		t.Fatalf("github's endpoint, relayed, refused the call: %s", text(res))
	}
	rows := calls.rows()
	if len(rows) != 1 || rows[0].Name != "create_issue" {
		t.Errorf("the holder recorded %+v, want the box's one call on github's endpoint", rows)
	}
}

// A CALL THAT LANDS WHILE ITS SEAT IS BEING TAKEN WAITS FOR THE TAKER, rather
// than being told its live run is over: a node that holds the seat's lease and
// has not yet opened the run's session again says nothing yet about the run.
func TestACallWaitsForAHolderStillTakingTheSeat(t *testing.T) {
	t.Parallel()
	fx := newFixture(t)
	f := newFleet(t, 2, 10*time.Second)
	entry, holder := f.members[0], f.members[1]
	session := &mcpbridge.Session{RunID: "run-1", Launch: "job-1", Handle: "dev", Role: "Engineer",
		Surface: fx.surface, Ledger: fx.ledger}
	url := f.takeOver(t, entry, session)
	entry.bridge.ReleaseSeat(seat())

	// THE TAKER HOLDS THE LEASE and has not recovered the seat yet.
	f.hold(t, holder)
	go func() {
		time.Sleep(300 * time.Millisecond)
		holder.bridge.Open(context.Background(), &mcpbridge.Session{RunID: "run-1", Launch: "job-1",
			Handle: "dev", Role: "Engineer", Surface: fx.surface, Ledger: fx.ledger})
		holder.bridge.SeatReady(seat())
	}()
	if res := callTool(t, dialWith(t, url, nil), "read_page", map[string]any{}); res.IsError {
		t.Fatalf("a call during the takeover was refused: %s", text(res))
	}
}

// A RUN THAT IS OVER IS REFUSED WHEREVER ITS BOX'S CALL LANDS: the node holding
// its seat has finished taking it and holds no session for its job, which is
// what an ended run looks like.
func TestARunOverOnItsHolderIsRefusedThroughAnyNode(t *testing.T) {
	t.Parallel()
	fx := newFixture(t)
	f := newFleet(t, 2, 10*time.Second)
	holder := f.members[1]
	url := f.takeOver(t, holder, &mcpbridge.Session{RunID: "run-1", Launch: "job-1", Handle: "dev",
		Role: "Engineer", Surface: fx.surface, Ledger: fx.ledger})
	holder.bridge.Close("run-1")

	res, err := httpxtest.Pool(t).Post(url, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("a call for an ended run answered %d through another node, want 401", res.StatusCode)
	}
}

// A CALL NO HOLDER ANSWERS IS TOLD THE BRIDGE IS UNAVAILABLE once it has waited
// its bound — never that its run is over, which nobody said — and when to try
// again.
func TestACallNoHolderAnswersIsUnavailable(t *testing.T) {
	t.Parallel()
	fx := newFixture(t)
	f := newFleet(t, 2, 500*time.Millisecond)
	url := f.takeOver(t, f.members[1], &mcpbridge.Session{RunID: "run-1", Launch: "job-1",
		Handle: "dev", Role: "Engineer", Surface: fx.surface, Ledger: fx.ledger})
	// THE HOLDER IS GONE: its lease released and nobody has taken the seat.
	resource := coord.SeatResource(seat())
	lease := f.held[f.members[1].owner]
	if _, err := f.leases.Release(t.Context(), resource, f.members[1].owner, lease.Epoch); err != nil {
		t.Fatalf("Release: %v", err)
	}

	began := time.Now()
	res, err := httpxtest.Pool(t).Post(url, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable || res.Header.Get("Retry-After") == "" {
		t.Errorf("a call with no holder answered %d (Retry-After %q), want 503 with one",
			res.StatusCode, res.Header.Get("Retry-After"))
	}
	if took := time.Since(began); took < 300*time.Millisecond {
		t.Errorf("a call with no holder was answered after %s, before it waited for one", took)
	}
}

// A RELAYED CALL WHOSE OPENING LEFT AFTER ITS ADMISSION IS ANSWERED AS THE NODE
// CAN ANSWER IT NOW (package doc, "The session is the seat holder's, and only
// the token is the fleet's"), on the notes route, the skill route and the MCP
// endpoint alike: refused where the run is over, closed or replaced by a
// relaunch's job; turned away to ask again, a 503 with a Retry-After, where
// the seat left this node; and served by the opening that serves the box now
// where a recovery opened the job again.
//
// Mutation: refuse every relayed call whose opening is gone (the 401 whatever
// the node can do now), and the seat's leaving goes red; turn every one away
// (the 503 whatever), and the run's close and the relaunch go red.
func TestARelayedCallWhoseOpeningLeftAfterItsAdmissionIsAnsweredAsTheNodeCanNow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		end  func(t *testing.T, f *steerFixture)
		// status is the answer to a call of either route, and code its
		// refusal's: 0 where the node serves the call.
		status int
		code   string
	}{
		{"the run's close", func(_ *testing.T, f *steerFixture) { f.bridge.Close("run-1") },
			http.StatusUnauthorized, "invalid_token"},
		{"a relaunch's opening of the run's next job", func(t *testing.T, f *steerFixture) {
			if f.bridge.Open(t.Context(), &mcpbridge.Session{RunID: "run-1", Launch: "job-2", Handle: "dev",
				Role: "Engineer", Surface: f.surface, Ledger: f.ledger, Steer: newFakeInbox()}) == "" {
				t.Fatal("the relaunch minted no endpoint")
			}
		}, http.StatusUnauthorized, "invalid_token"},
		{"the seat leaving this node", func(_ *testing.T, f *steerFixture) { f.bridge.ReleaseSeat(seat()) },
			http.StatusServiceUnavailable, "unavailable"},
		{"a recovery's opening of the same job", func(t *testing.T, f *steerFixture) {
			if f.bridge.Open(t.Context(), f.session) == "" {
				t.Fatal("the recovery minted no endpoint")
			}
		}, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newSteerFixtureWith(t, time.Minute, func(s *mcpbridge.Session) { s.Skills = handed })
			f.inbox.file(mcpbridge.SteerNote{Seq: 1, ID: "n-1", Inbox: "msg_1", Message: "use staging"})
			// THE RELAY'S ADMISSION FOUND THE OPENING HERE: this node has
			// finished taking the seat, and holds the job's opening.
			f.bridge.SeatReady(seat())
			relay := httptest.NewServer(mcpbridge.Relayed(f.bridge))
			t.Cleanup(relay.Close)
			endpoint := relay.URL + strings.TrimPrefix(f.url, f.server.URL)
			tc.end(t, f)

			poll := pollWith(t.Context(), t, relay.Client(), mcpbridge.SteerURL(endpoint)+"/notes")
			if tc.status == 0 {
				if poll.res == nil || poll.res.StatusCode != http.StatusOK || len(poll.notes) != 1 ||
					poll.notes[0].ID != "n-1" {
					t.Errorf("the relayed poll was answered %v %+v, want the note the recovery's opening serves",
						poll.res, poll.notes)
				}
				return
			}
			for route, got := range map[string]polled{
				"the notes route": poll,
				"the skill route": postWith(t.Context(), t, relay.Client(), mcpbridge.SkillURL(endpoint),
					`{"skill":"crewlet:mcp-github"}`),
				"the MCP endpoint": postWith(t.Context(), t, relay.Client(), endpoint, `{}`),
			} {
				if got.res == nil {
					t.Errorf("a relayed call of %s failed on the wire", route)
					continue
				}
				if got.res.StatusCode != tc.status {
					t.Errorf("a relayed call of %s was answered %d %q, want %d", route, got.res.StatusCode,
						got.refusal, tc.status)
					continue
				}
				if tc.status == http.StatusServiceUnavailable {
					wantTurnedAway(t, got, tc.code)
				} else if got.refusal != tc.code {
					t.Errorf("a relayed call of %s was refused %q, want %q", route, got.refusal, tc.code)
				}
			}
		})
	}
}

// postWith is one POST of body to a route under the bridge's prefix through
// client, read whole: the response, and the error code of a refusal.
func postWith(ctx context.Context, t *testing.T, client *http.Client, url, body string) polled {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return polled{}
	}
	defer res.Body.Close()
	var refusal struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(res.Body).Decode(&refusal)
	return polled{res: res, refusal: refusal.Error}
}

// A WAIT FOR A HOLDER ENDS THE MOMENT WHAT BOUNDS IT DOES, wherever the call is
// in it: the node stopping, answered draining and when to retry (one that went
// on waiting held its listener through the grace and was then cut), or the
// wait's bound, answered unavailable; between attempts, and through the
// holder's open, which the relay sends and waits out no more once the wait is
// over. A call landing on a stopping node still asks its holder once, and one
// that answers serves it. IN A BUBBLE, on its clock, the bridge's and relay's.
//
// Mutations: drop the shutdown from the pause (Bridge.forward), or hand the
// relay no end of the wait or the shutdown alone: the call waits out a pause or
// a gone holder's tries: red. Start no attempt once stopping: the answering
// holder is never asked: red.
func TestAWaitForAHolderEndsTheMomentWhatBoundsItDoes(t *testing.T) {
	t.Parallel()
	// midOpen is inside the relay's first try, whose round trip is two
	// seconds (internal/httprelay's openWait).
	const midOpen = time.Second
	draining, unavailable := string(httpjson.CodeDraining), string(httpjson.CodeUnavailable)
	for _, c := range []waitCase{
		{name: "nobody holding the seat, the node stopping as the call pauses", holderWait: time.Hour,
			stopAt: midOpen, status: http.StatusServiceUnavailable, answer: draining, at: midOpen},
		{name: "nobody holding the seat, a call landing on a stopping node", holderWait: time.Hour,
			stopped: true, status: http.StatusServiceUnavailable, answer: draining},
		{name: "its holder gone, the node stopping during the holder's open", holder: goneHolder,
			holderWait: time.Hour, stopAt: midOpen, status: http.StatusServiceUnavailable, answer: draining,
			at: midOpen, asked: []time.Duration{0, midOpen}},
		{name: "its holder gone, a call landing on a stopping node", holder: goneHolder, holderWait: time.Hour,
			stopped: true, status: http.StatusServiceUnavailable, answer: draining, asked: []time.Duration{0, 0}},
		{name: "its holder gone, the wait's bound passing during the holder's open", holder: goneHolder,
			holderWait: midOpen, status: http.StatusServiceUnavailable, answer: unavailable, at: midOpen,
			asked: []time.Duration{0, midOpen}},
		{name: "its holder answering, a call landing on a stopping node", holder: answeringHolder,
			holderWait: time.Hour, stopped: true, status: http.StatusOK, answer: "held",
			asked: []time.Duration{0}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				got := waitInABubble(t, c)
				if got.status != c.status || got.answer != c.answer {
					t.Errorf("the call was answered %d %q, want %d %q", got.status, got.answer, c.status, c.answer)
				}
				if c.status == http.StatusServiceUnavailable && got.retryAfter == "" {
					t.Error("the call was turned away with no Retry-After")
				}
				if got.at != c.at {
					t.Errorf("the call was answered %s after it began, want %s", got.at, c.at)
				}
				if !slices.Equal(got.asked, c.asked) {
					t.Errorf("the node asked the holder's node %v after the call began, want %v", got.asked, c.asked)
				}
			})
		})
	}
}

// waitCase is a call landing on a node that holds no session for it, so it
// waits for the seat's holder ([waitInABubble]).
type waitCase struct {
	name       string
	holder     leaseHolder
	holderWait time.Duration
	// stopAt is when after the call began its node stops; stopped has it
	// stopped before.
	stopAt  time.Duration
	stopped bool
	// status and answer are what the call is answered: a refusal's code, or
	// the body served. at is when after it began, and asked is when the node
	// asked the holder's node anything: its relay's opens, and its close.
	status int
	answer string
	at     time.Duration
	asked  []time.Duration
}

// leaseHolder is who a [waitCase]'s seat lease names.
type leaseHolder string

const (
	// noHolder: no node holds the seat.
	noHolder leaseHolder = ""
	// goneHolder: a node nobody serves, its process gone and its lease left.
	goneHolder leaseHolder = "gone"
	// answeringHolder: a node whose relay serves every call, answering "held".
	answeringHolder leaseHolder = "answering"
)

// waited is what became of a [waitCase]'s call.
type waited struct {
	status     int
	answer     string
	retryAfter string
	at         time.Duration
	asked      []time.Duration
}

// waitInABubble has a node of a fleet take c's call, on a token it minted for a
// session that left it with the seat, so the seat's lease names who answers.
// Every instant is on the bubble's clock, which the bridge and its relay read.
//
//fixedwait:bubble
func waitInABubble(t *testing.T, c waitCase) waited {
	t.Helper()
	broker, leases, keys := memory.NewBroker(), coordmemory.New(), recordseal.OneKey("k", "fleet-key")
	started := func() *memory.Queue {
		q := broker.Client()
		if err := q.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		return q
	}
	entry := openBubbled(t, &ledger{})
	asks := &askTimes{Fabric: started()}
	leave, err := entry.bridge.Join(t.Context(), mcpbridge.FleetOptions{Fabric: asks, Leases: leases,
		Held: signedasktest.Uncounted, Node: "node-a", Owner: "node-a:entry", Keyring: keys, HolderWait: c.holderWait,
		Answers: queue.NewAnswerBudget(nil)})
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	t.Cleanup(func() { _ = leave(context.WithoutCancel(t.Context())) })
	entry.bridge.ReleaseSeat(seat())
	owner := ""
	switch c.holder {
	case noHolder:
	case goneHolder:
		owner = "node-z:gone"
	case answeringHolder:
		holder, err := httprelay.New(httprelay.Options{Fabric: started(), Name: mcpbridge.RelayName,
			Held: signedasktest.Uncounted, Node: "node-b", Owner: "node-b:holder", Keyring: keys,
			Admit:   func(*http.Request) httprelay.Verdict { return httprelay.Serve },
			Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "held") }),
			Answers: queue.NewAnswerBudget(nil)})
		if err != nil {
			t.Fatalf("httprelay.New: %v", err)
		}
		stop, err := holder.Serve(t.Context())
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
		t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
		owner = holder.Owner()
	}
	if owner != "" {
		if lease, _, err := leases.TryAcquire(t.Context(), coord.SeatResource(seat()),
			coord.AcquireOptions{Owner: owner, TTL: time.Hour}); err != nil || lease == nil {
			t.Fatalf("acquire the seat for %s: %v", owner, err)
		}
	}
	if c.stopped {
		entry.bridge.Shutdown()
	}
	mux := http.NewServeMux()
	mux.Handle(mcpbridge.PathPrefix+"{token}", entry.bridge.Handler())
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, entry.url, strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	rec, began, done := httptest.NewRecorder(), time.Now(), make(chan time.Duration, 1)
	go func() {
		mux.ServeHTTP(rec, req)
		done <- time.Since(began)
	}()
	if c.stopAt > 0 {
		time.Sleep(c.stopAt)
		entry.bridge.Shutdown()
	}
	got := waited{at: <-done}
	got.status, got.answer, got.retryAfter = rec.Code, rec.Body.String(), rec.Header().Get("Retry-After")
	if rec.Code != http.StatusOK {
		var refusal struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &refusal)
		got.answer = refusal.Error
	}
	for _, at := range asks.seen() {
		got.asked = append(got.asked, at.Sub(began))
	}
	return got
}

// askTimes is a node's broker that keeps when the node asked anything, on the
// bubble's clock: an entry's relay asks only a holder's node, OPEN or CLOSE.
type askTimes struct {
	httprelay.Fabric
	mu sync.Mutex
	at []time.Time
}

func (a *askTimes) Ask(ctx context.Context, subject string, request []byte, want int) ([][]byte, error) {
	a.mu.Lock()
	a.at = append(a.at, time.Now())
	a.mu.Unlock()
	return a.Fabric.Ask(ctx, subject, request, want)
}

func (a *askTimes) seen() []time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.at)
}

// A RELEASED SEAT TAKES ITS SESSIONS WITH IT: the run goes on under the seat's
// next holder, and an opening left behind would keep the seat's live surface —
// its servers and their credentials — in a process that no longer speaks for
// it.
func TestReleasingASeatEndsItsSessionsHere(t *testing.T) {
	t.Parallel()
	fx := newFixture(t)
	url := fx.open(t)
	box := dial(t, url)
	if res := callTool(t, box, "read_page", map[string]any{}); res.IsError {
		t.Fatalf("the run did not dispatch: %s", text(res))
	}
	other := uuid.New()
	fx.bridge.ReleaseSeat(other)
	if fx.bridge.Live() != 1 {
		t.Fatal("releasing another seat ended this one's session")
	}
	fx.bridge.ReleaseSeat(seat())
	if fx.bridge.Live() != 0 || fx.session.Connections() != 0 {
		t.Errorf("after the seat's release %d sessions and %d box connections remain",
			fx.bridge.Live(), fx.session.Connections())
	}
}

// AN OPENING WHOSE FENCE HAS CLOSED DEFERS TO THE SEAT'S HOLDER: the node that
// launched the run still has its opening — the seat left before it let the
// opening go — and a call that lands there is answered by the node now holding
// the seat, never refused by the one that lost it.
func TestAFencedOpeningDefersToTheSeatsHolder(t *testing.T) {
	t.Parallel()
	fx := newFixture(t)
	f := newFleet(t, 2, 10*time.Second)
	launcher, peer := f.members[0], f.members[1]
	var moved atomic.Bool
	url := f.takeOver(t, launcher, &mcpbridge.Session{RunID: "run-1", Launch: "job-1", Handle: "dev",
		Role: "Engineer", Surface: fx.surface, Ledger: fx.ledger,
		Fence: func() error {
			if moved.Load() {
				return errors.New("this node no longer holds the seat")
			}
			return nil
		}})

	moved.Store(true)
	recovered := &ledger{}
	f.takeOver(t, peer, &mcpbridge.Session{RunID: "run-1", Launch: "job-1", Handle: "dev",
		Role: "Engineer", Surface: fx.surface, Ledger: recovered})
	if res := callTool(t, dialWith(t, url, nil), "read_page", map[string]any{}); res.IsError {
		t.Fatalf("the call was refused by the node that lost the seat: %s", text(res))
	}
	if rows := recovered.rows(); len(rows) != 1 {
		t.Errorf("the seat's holder recorded %d calls, want the box's one", len(rows))
	}
}
