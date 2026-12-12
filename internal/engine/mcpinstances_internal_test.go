package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// AN OUTAGE IS DATED FROM WHEN IT BEGAN, across the retries and applies that
// replace an instance's outcome while it stays down: an alarm measures how
// long a server has been failing, and a clock reset by every retry would
// never let it fire. A start that succeeded carries no date of its own (its
// bridge says since when it serves), and an instance that was serving before
// begins its outage now.
func TestAnOutageIsDatedFromWhenItBeganAcrossRetries(t *testing.T) {
	t.Parallel()
	swe := uuid.MustParse("00000000-0000-7000-8000-000000000001")
	pm := uuid.MustParse("00000000-0000-7000-8000-000000000002")
	began := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	now := began.Add(5 * time.Minute)
	prev := []mcpOutcome{
		{server: "tracker", seat: swe, err: errors.New("401"), since: began},
		{server: "tracker", seat: pm},
	}
	next := []mcpOutcome{
		{server: "tracker", seat: swe, err: errors.New("403 this time")},
		{server: "tracker", seat: pm, err: errors.New("exited")},
		{server: "chat", seat: swe},
	}
	stampSince(prev, next, now)
	if !next[0].since.Equal(began) {
		t.Errorf("an instance still down is dated %s, want %s when it went down", next[0].since, began)
	}
	if !next[1].since.Equal(now) {
		t.Errorf("an instance that was serving is dated %s, want %s", next[1].since, now)
	}
	if !next[2].since.IsZero() {
		t.Errorf("a start that succeeded is dated %s", next[2].since)
	}
}

// THE STATUS RECORD'S ROW SAYS SINCE WHEN THE SERVER HAS BEEN DOWN ON THE NODE,
// AND WHY IN A CLASS: the earliest outage of its failed instances, and that
// same instance's failure, seat and class, even where a lower seat id failed
// later. A waiting instance is no outage, and a serving one has none.
//
// Mutation: name the row's failure by the first seat id rather than by the
// outage it dates, and the row says swe's failure beside pm's outage.
func TestTheStatusRecordRowDatesTheOutageAndClassesItsFailure(t *testing.T) {
	t.Parallel()
	swe := uuid.MustParse("00000000-0000-7000-8000-000000000001")
	pm := uuid.MustParse("00000000-0000-7000-8000-000000000002")
	cto := uuid.MustParse("00000000-0000-7000-8000-000000000003")
	early := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	late := early.Add(10 * time.Minute)
	dns := fmt.Errorf("mcp: server %q failed to connect: %w", "tracker",
		&net.DNSError{Err: "no such host", Name: "tracker.example.invalid", IsNotFound: true})
	e := &Engine{mcpSeats: map[string][]mcpOutcome{
		"swe": {{server: "tracker", seat: swe, err: errors.New("exit status 1"), since: late}},
		"pm":  {{server: "tracker", seat: pm, err: dns, since: early}},
		"cto": {{server: "tracker", seat: cto, tools: 4}},
	}}
	rows := e.mcpStatus(t.Context())
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	row := rows[0]
	if row.Failed != 2 || row.Started != 1 || row.ErrorSeat != pm || row.ErrorClass != string(mcp.FailDNS) ||
		!strings.Contains(row.Error, "no such host") {
		t.Errorf("row = %+v, want two failures named by pm's, the one down longest, classed %q", row, mcp.FailDNS)
	}
	if !row.DownSince.Equal(early) {
		t.Errorf("down since %s, want %s, the earliest of its failed instances", row.DownSince, early)
	}

	healthy := (&Engine{mcpShared: []mcpOutcome{{server: "search", tools: 2}}}).mcpStatus(t.Context())
	if len(healthy) != 1 || !healthy[0].DownSince.IsZero() || healthy[0].ErrorClass != "" || healthy[0].Restarts != 0 ||
		!healthy[0].WaitingSince.IsZero() {
		t.Errorf("a serving server's row = %+v, want no outage, wait, class or restart", healthy)
	}
}

// THE STATUS RECORD'S ROW SAYS SINCE WHEN ITS LONGEST WAIT BEGAN, carried across
// the passes that hold the instance back again: what `mcp_server_waiting_long`
// measures, so a clock reset by every pass would never let it fire. A failed
// instance is no wait, however long it has been down.
//
// Mutation: name the row's wait by the first seat id, or stamp each pass
// afresh in [stampSince], and this fails.
func TestTheStatusRecordRowDatesTheLongestWaitAcrossPasses(t *testing.T) {
	t.Parallel()
	swe := uuid.MustParse("00000000-0000-7000-8000-000000000001")
	pm := uuid.MustParse("00000000-0000-7000-8000-000000000002")
	cto := uuid.MustParse("00000000-0000-7000-8000-000000000003")
	first := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	waits := func(seat string) *credentialMissing {
		return &credentialMissing{seat: seat, server: "tracker",
			minting: map[string]integration.Kind{"TRACKER_TOKEN": integration.KindGitHub}}
	}
	held := []mcpOutcome{{server: "tracker", seat: pm, err: waits("pm")}}
	stampSince(nil, held, first)
	again := []mcpOutcome{{server: "tracker", seat: pm, err: waits("pm")}}
	stampSince(held, again, first.Add(5*time.Minute))
	e := &Engine{mcpSeats: map[string][]mcpOutcome{
		"swe": {{server: "tracker", seat: swe, err: waits("swe"), since: first.Add(10 * time.Minute)}},
		"pm":  again,
		"cto": {{server: "tracker", seat: cto, err: errors.New("exit status 1"), since: first.Add(-time.Hour)}},
	}}
	rows := e.mcpStatus(t.Context())
	if len(rows) != 1 || rows[0].Waiting != 2 || rows[0].Failed != 1 {
		t.Fatalf("rows = %+v, want one row with two waiting and one failed", rows)
	}
	if got := rows[0].WaitingSince; !got.Equal(first) || rows[0].WaitSeat != pm {
		t.Errorf("waiting since %s for %s, want %s for pm, whose wait began first and was kept "+
			"across the pass that held it back again", got, rows[0].WaitSeat, first)
	}
}

// A SERVER'S INSTANCES ARE READ FROM EVERY NODE HOLDING ONE, each node naming
// its own: the asker reads its own directly, a peer answers over the broker,
// and a node that does not answer is named as not having answered rather than
// read as holding nothing. Each node answers only for the server asked, and
// a failure's sentence crosses the broker redacted and bounded, since it
// carries what a server's process printed.
func TestAServersInstancesAreReadFromEveryNodeHoldingOne(t *testing.T) {
	t.Parallel()
	broker := memory.NewBroker()
	client := func() *memory.Queue {
		q := broker.Client()
		if err := q.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
		return q
	}
	ceo := uuid.MustParse("00000000-0000-7000-8000-000000000001")
	cto := uuid.MustParse("00000000-0000-7000-8000-000000000002")
	went := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	token := "ghp_" + strings.Repeat("b", 36)
	refused := fmt.Errorf("mcp: server %q failed to connect: the server refused %s: %w", "tracker", token,
		errors.New(strings.Repeat("x", 2*coord.MaxMCPErrorBytes)))
	asker := &Engine{testNode: "node-a", backends: &Backends{Queue: client()}, mcpSeats: map[string][]mcpOutcome{
		"ceo": {{server: "tracker", seat: ceo, err: refused, since: went}},
	}}
	peer := &Engine{testNode: "node-b", backends: &Backends{Queue: client()}, mcpSeats: map[string][]mcpOutcome{
		"cto": {
			{server: "tracker", seat: cto, tools: 7},
			{server: "chat", seat: cto, tools: 3},
		},
	}}
	peer.startMCPInstances(t.Context())
	t.Cleanup(func() { peer.stopMCPInstances(context.WithoutCancel(t.Context())) })

	read, err := asker.MCPInstances(t.Context(), "tracker", []string{"node-c", "node-b", "node-a", "node-b"})
	if err != nil {
		t.Fatalf("MCPInstances: %v", err)
	}
	if len(read.Nodes) != 3 {
		t.Fatalf("nodes = %+v, want each node asked once, in id order", read.Nodes)
	}
	if a := read.Nodes[0]; a.Node != "node-a" || !a.Answered || a.Count != 1 {
		t.Errorf("the asker = %+v, want its own read, one instance", a)
	}
	if b := read.Nodes[1]; b.Node != "node-b" || !b.Answered || b.Count != 1 {
		t.Errorf("the peer = %+v, want answered, one instance of tracker", b)
	}
	if c := read.Nodes[2]; c.Node != "node-c" || c.Answered || c.Reason == "" {
		t.Errorf("a node that serves nothing = %+v, want named as not answering, and why", c)
	}
	if len(read.Instances) != 2 {
		t.Fatalf("instances = %+v, want one from each node holding one", read.Instances)
	}
	failed, running := read.Instances[0], read.Instances[1]
	if failed.Node != "node-a" || failed.Seat != ceo || failed.State != coord.MCPInstanceFailed ||
		failed.Failure == nil || !failed.Since.Equal(went) {
		t.Errorf("the asker's instance = %+v, want ceo's, failed since it went down", failed)
	}
	if failed.Failure != nil && (strings.Contains(failed.Failure.Said, token) ||
		len(failed.Failure.Said) > coord.MaxMCPErrorBytes) {
		t.Errorf("a failure crossed the broker as %q: want it redacted and within %d bytes",
			failed.Failure.Said, coord.MaxMCPErrorBytes)
	}
	if running.Node != "node-b" || running.Server != "tracker" || running.Seat != cto ||
		running.State != coord.MCPInstanceRunning || running.Tools != 7 || running.Failure != nil {
		t.Errorf("the peer's instance = %+v, want cto's tracker, running with its seven tools", running)
	}
}

// startedQueue is a client of broker, started for the test and stopped after it.
func startedQueue(t *testing.T, broker *memory.Broker) *memory.Queue {
	t.Helper()
	q := broker.Client()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	return q
}

// serveInstances makes q an answerer of instance reads with answer, until the
// test ends.
func serveInstances(t *testing.T, q *memory.Queue, answer queue.AnswerFunc) {
	t.Helper()
	stop, err := q.Serve(t.Context(), topics.ObserveMCPInstances, queue.ConcurrentAnswers, answer)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
}

// AN INSTANCE'S TIMES ARE DATED ON THE ASKING NODE'S CLOCK, from the span its
// node measured before it answered: a peer whose clock runs an hour ahead
// never makes its older failure the server's latest, and the read's latency
// dates an instant LATER than it was, by at most that latency, never earlier.
func TestAnInstancesTimesAreDatedOnTheAskingNodesClock(t *testing.T) {
	t.Parallel()
	broker := memory.NewBroker()
	var mu sync.Mutex
	world := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	now := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return world
	}
	travel := func() {
		mu.Lock()
		defer mu.Unlock()
		world = world.Add(3 * time.Second)
	}
	const roundTrip = 6 * time.Second // a request's travel and its reply's
	ceo := uuid.MustParse("00000000-0000-7000-8000-000000000001")
	cto := uuid.MustParse("00000000-0000-7000-8000-000000000002")
	refused := errors.New(`mcp: server "tracker" failed to connect: refused`)
	theirsFailed := world.Add(-30 * time.Minute)
	asker := &Engine{testNode: "node-a", clock: now, backends: &Backends{Queue: startedQueue(t, broker)},
		mcpSeats: map[string][]mcpOutcome{
			"ceo": {{server: "tracker", seat: ceo, err: refused, since: world.Add(-2 * time.Minute)}},
		}}
	peer := &Engine{testNode: "node-b", clock: func() time.Time { return now().Add(time.Hour) },
		mcpSeats: map[string][]mcpOutcome{
			"cto": {{server: "tracker", seat: cto, err: refused, since: theirsFailed.Add(time.Hour)}},
		}}
	serveInstances(t, startedQueue(t, broker), func(ctx context.Context, raw []byte) ([]byte, error) {
		travel()
		defer travel()
		return peer.answerMCPInstances(ctx, raw)
	})

	read, err := asker.MCPInstances(t.Context(), "tracker", []string{"node-a", "node-b"})
	if err != nil {
		t.Fatalf("MCPInstances: %v", err)
	}
	if len(read.Instances) != 2 || read.Instances[1].Failure == nil || read.Instances[1].LastFailure == nil ||
		read.Instances[0].Failure == nil {
		t.Fatalf("instances = %+v, want each node's failed instance", read.Instances)
	}
	own, theirs := read.Instances[0], read.Instances[1]
	for what, at := range map[string]time.Time{
		"since": theirs.Since, "failure": theirs.Failure.At, "last failure": theirs.LastFailure.At,
	} {
		//fixedwait:stated the instants the test's clocks set, against the one the peer failed at
		if at.Before(theirsFailed) || at.After(theirsFailed.Add(roundTrip)) {
			t.Errorf("the peer's %s reads %s, want from %s to the read's latency after it", what, at, theirsFailed)
		}
	}
	if !own.Failure.At.After(theirs.Failure.At) { //fixedwait:stated the two failures' dated instants
		t.Errorf("the peer's failure half an hour ago reads %s, past this node's two minutes ago, %s",
			theirs.Failure.At, own.Failure.At)
	}
}

// AN OLDER BUILD'S ANSWER IS REFUSED BY NAME: its instants are on its own
// clock, so the node is named as not answered, because it runs an older
// build, and none of its instances is read. It still answers this build's
// request, which is why the request keeps its first version.
func TestAnOlderBuildsAnswerIsNamedNotRead(t *testing.T) {
	t.Parallel()
	broker := memory.NewBroker()
	asker := &Engine{testNode: "node-a", backends: &Backends{Queue: startedQueue(t, broker)}}
	serveInstances(t, startedQueue(t, broker), func(_ context.Context, raw []byte) ([]byte, error) {
		var req struct {
			Version int    `json:"v"`
			ID      string `json:"id"`
		}
		if err := json.Unmarshal(raw, &req); err != nil || req.Version != 1 {
			return nil, errors.New("a version-1 node answers only a version-1 request")
		}
		return json.Marshal(map[string]any{"v": 1, "id": req.ID, "node": "node-b", "count": 1,
			"instances": []map[string]any{{"server": "tracker", "seat": uuid.Nil, "node": "node-b",
				"state": "running", "since": "2026-11-01T09:00:00Z", "restarts": 0, "tools": 7,
				"last_answer": "2026-11-01T09:00:00Z"}}})
	})

	read, err := asker.MCPInstances(t.Context(), "tracker", []string{"node-a", "node-b"})
	if err != nil {
		t.Fatalf("MCPInstances: %v", err)
	}
	if len(read.Nodes) != 2 {
		t.Fatalf("nodes = %+v, want the asker and the older node", read.Nodes)
	}
	if b := read.Nodes[1]; b.Answered || !strings.Contains(b.Reason, "older build") {
		t.Errorf("the older node = %+v, want named as not answered because it runs an older build", b)
	}
	if len(read.Instances) != 0 {
		t.Errorf("instances = %+v, want none read from an older build's answer", read.Instances)
	}
}

// A REQUEST THIS BUILD CANNOT READ IS REFUSED BY NAME, as a reply: an error
// sends nothing, and the asker would wait out its budget for a node that will
// never answer. The refusal names both versions and says the node runs a
// different build; a request that does not name this node still gets nothing.
func TestARequestThisBuildCannotReadIsRefusedByName(t *testing.T) {
	t.Parallel()
	peer := &Engine{testNode: "node-b"}
	raw := func(nodes ...string) []byte {
		b, err := json.Marshal(map[string]any{"v": mcpInstancesAsk + 7, "id": "ask-1", "nodes": nodes,
			"server": map[string]any{"name": "tracker"}})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	got, err := peer.answerMCPInstances(t.Context(), raw("node-b"))
	if err != nil {
		t.Fatalf("a request naming this node in another version answered nothing: %v", err)
	}
	var reply mcpInstancesReply
	if err := json.Unmarshal(got, &reply); err != nil {
		t.Fatalf("the refusal is not a reply: %v", err)
	}
	if reply.Version != mcpInstancesWire || reply.ID != "ask-1" || reply.Node != "node-b" ||
		!strings.Contains(reply.Refused, fmt.Sprintf("v%d", mcpInstancesAsk)) ||
		!strings.Contains(reply.Refused, fmt.Sprintf("v%d", mcpInstancesAsk+7)) ||
		!strings.Contains(reply.Refused, "running a different build") {
		t.Errorf("refusal = %+v, want this node's version, the request's id and node, and both versions named", reply)
	}
	if got, err := peer.answerMCPInstances(t.Context(), raw("node-c")); err == nil || got != nil {
		t.Errorf("a request naming other nodes answered %s, want nothing", got)
	}
}

// AN ASKER READS A REFUSAL BEFORE THE VERSION, since the version is the
// refuser's own: a node on a newer build that refused the request is named
// with its own reason, and an answer in this build's version that cannot be
// decoded is named so, never waited out as silence.
func TestAnAskerNamesARefusalAndAnUnreadableAnswer(t *testing.T) {
	t.Parallel()
	broker := memory.NewBroker()
	asker := &Engine{testNode: "node-a", backends: &Backends{Queue: startedQueue(t, broker)}}
	const refusal = "this node reads MCP instance requests in v4 and was asked in v1; it is running a different build"
	answering := func(node string, body func(id string) map[string]any) queue.AnswerFunc {
		return func(_ context.Context, raw []byte) ([]byte, error) {
			var req struct {
				ID    string   `json:"id"`
				Nodes []string `json:"nodes"`
			}
			if err := json.Unmarshal(raw, &req); err != nil || !slices.Contains(req.Nodes, node) {
				return nil, errors.New("not named")
			}
			return json.Marshal(body(req.ID))
		}
	}
	serveInstances(t, startedQueue(t, broker), answering("node-b", func(id string) map[string]any {
		return map[string]any{"v": mcpInstancesWire + 2, "id": id, "node": "node-b", "refused": refusal}
	}))
	serveInstances(t, startedQueue(t, broker), answering("node-c", func(id string) map[string]any {
		return map[string]any{"v": mcpInstancesWire, "id": id, "node": "node-c", "instances": "not a list"}
	}))

	read, err := asker.MCPInstances(t.Context(), "tracker", []string{"node-a", "node-b", "node-c"})
	if err != nil {
		t.Fatalf("MCPInstances: %v", err)
	}
	if len(read.Nodes) != 3 {
		t.Fatalf("nodes = %+v, want the asker and both peers", read.Nodes)
	}
	if b := read.Nodes[1]; b.Answered || b.Reason != refusal {
		t.Errorf("the refusing node = %+v, want named with its own refusal", b)
	}
	if c := read.Nodes[2]; c.Answered || !strings.HasPrefix(c.Reason, "its answer could not be read") {
		t.Errorf("the unreadable node = %+v, want named as one whose answer could not be read", c)
	}
}
