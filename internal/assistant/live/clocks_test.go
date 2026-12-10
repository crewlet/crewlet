package live

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// twoClocks is how far two nodes' clocks may stand apart while neither raises
// clock_skew, each objstore.AssumedClockSkew off the fleet's: the allowance a
// channel must give them, held here apart from the channel's own constant.
const twoClocks = 2 * objstore.AssumedClockSkew

// running is a server running owner's turnB.
func running() *server {
	return &server{frames: map[uuid.UUID][]wire.Frame{turnB: {frameOf(turnB, 1, wire.EventDelta)}}}
}

// A REPLAY AND A STOP ARE TAKEN UNTIL THEIR DEADLINE BY THE ASKER'S CLOCK AND
// THE CHANNEL'S ALLOWANCE MORE BY THE RUNNER'S: two nodes' clocks may each be
// objstore.AssumedClockSkew off, so the runner takes a request until
// deadline + allowance, and refuses it from there.
//
// Mutations, each red: ReplayClockAllowance or StopClockAllowance set to 0.
func TestAReplayAndAStopAreAdmittedUntilTheirDeadlinePlusTheChannelsAllowance(t *testing.T) {
	t.Parallel()
	fleet := keysOf(t, "fleet-material", 1)
	for _, tc := range []struct {
		name  string
		past  time.Duration
		taken bool
	}{
		{"a nanosecond inside the allowance", -time.Nanosecond, true},
		{"at the allowance", 0, false},
	} {
		srv := running()
		here, _ := node(t, memory.NewBroker(), "node-a", fleet, srv)
		at := time.Now().UTC()
		here.now = func() time.Time { return at }

		replay, err := here.replays.SealRequest(ReplayRequest{V: FleetWireVersion, ID: signedask.NewID(),
			Deadline: at.Add(-twoClocks - tc.past), Node: "node-a", Owner: owner, Turn: turnB,
			BudgetMS: signedask.WaitMS(time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
		out, err := here.answerReplay(t.Context(), replay)
		if got := err == nil && out != nil; got != tc.taken ||
			(!tc.taken && (err == nil || !strings.Contains(err.Error(), "had passed"))) {
			t.Errorf("%s: a replay answered %v, %v; want taken %v", tc.name, out != nil, err, tc.taken)
		}

		stop, err := here.stops.SealRequest(StopRequest{V: FleetWireVersion, ID: signedask.NewID(),
			Deadline: at.Add(-twoClocks - tc.past), To: bootOf("node-a"), Owner: owner, Turn: turnB})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := here.answerStop(t.Context(), stop); (len(srv.stopped) == 1) != tc.taken ||
			(!tc.taken && (err == nil || !strings.Contains(err.Error(), "had passed"))) {
			t.Errorf("%s: a stop answered %v and stopped %v; want taken %v", tc.name, err, srv.stopped,
				tc.taken)
		}
	}
}

// A STOP IS TAKEN ONLY BY THE PROCESS IT NAMES: one naming no node, no node's
// boot, or this node under another boot runs nothing and keeps no id, so a
// stop sent to a node before it restarted stops nothing the restarted node
// runs. The other boot is answered `restarted`, naming the boot it runs now.
//
// Mutations, each red: addressedTo admits a stop naming no node; addressedTo
// compares only the node, ignoring the boot; stopElsewhere names no boot.
func TestAStopNotForThisProcessRunsNothingAndKeepsNoID(t *testing.T) {
	t.Parallel()
	fleet := keysOf(t, "fleet-material", 1)
	for _, tc := range []struct {
		to        string
		restarted bool
	}{
		{to: ""},
		{to: "node-a"},
		{to: "node-a:"},
		{to: ":boot-1"},
		{to: "node-a:boot-0", restarted: true},
	} {
		file := signedasktest.NewLedger()
		srv := running()
		here, _ := nodeOver(t, memory.NewBroker(), "node-a", fleet, srv, file)
		id := signedask.NewID()
		stop, err := here.stops.SealRequest(StopRequest{V: FleetWireVersion, ID: id,
			Deadline: time.Now().Add(time.Minute), To: tc.to, Owner: owner, Turn: turnB})
		if err != nil {
			t.Fatal(err)
		}
		out, err := here.answerStop(t.Context(), stop)
		if n := file.Len(StopChannel); n != 0 || len(srv.stopped) != 0 {
			t.Errorf("a stop to %q kept %d ids and stopped %v; want neither", tc.to, n, srv.stopped)
		}
		if !tc.restarted {
			if !errors.Is(err, errNotThisNode) || out != nil {
				t.Errorf("a stop to %q answered %q, %v; want no answer", tc.to, out, err)
			}
			continue
		}
		rep, why, openErr := here.stops.OpenReply(out, id)
		if err != nil || openErr != nil || why != "" || rep.Answer != AnswerRestarted ||
			rep.Boot != bootOf("node-a") {
			t.Errorf("a stop to %q answered %+v (%v, %v, %q); want restarted naming %s", tc.to, rep,
				err, openErr, why, bootOf("node-a"))
		}
	}
}

// A STOP FOLLOWS A RESTART ONCE: the turn's row names the boot that opened it,
// and a node that restarted and took the turn up again answers that boot's stop
// with nothing but the boot it runs now, which the stop asks again and stops.
//
// Mutation: Stop never follows a `restarted` answer, red.
func TestAStopFollowsARestartOnce(t *testing.T) {
	t.Parallel()
	b := memory.NewBroker()
	fleet := keysOf(t, "fleet-material", 1)
	srv := running()
	nodeAs(t, b, "node-a:boot-2", fleet, srv, signedasktest.NewLedger(), nil, twoNodes)
	asker, _ := node(t, b, "node-b", fleet, &server{})
	state, reach, err := asker.Stop(t.Context(), owner, turnB, bootOf("node-a"))
	if err != nil || reach != ReachServed || state != wire.TurnStopped || len(srv.stopped) != 1 {
		t.Fatalf("a stop to node-a's former boot = %q %q %v, stopped %v; want it followed and served",
			state, reach, err, srv.stopped)
	}
}

// A SECOND `restarted` IS NOT BELIEVED: only another process under the same
// node id answers the follow so, while the boot followed may have stopped the
// turn. The stop ends unknown, each sighting is counted and the pair is
// logged once.
//
// Mutations, each red: the second `restarted` followed again; the count
// dropped; the log line dropped.
func TestTwoProcessesUnderOneNodeIDLeaveAStopUnknown(t *testing.T) {
	t.Parallel()
	b := memory.NewBroker()
	fleet := keysOf(t, "fleet-material", 1)
	logged := &aboveDebug{}
	asker, _ := nodeAs(t, b, bootOf("node-b"), fleet, &server{}, signedasktest.NewLedger(),
		slog.New(logged), twoNodes)
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	asker.metrics = rec

	// TWO PROCESSES AS node-a, each naming itself to a stop for the other.
	q := b.Client()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Stop(context.Background()) })
	seen := asker.stops.Guard(signedasktest.Uncounted)
	unsub, err := q.Serve(t.Context(), topics.AssistantStop, queue.ConcurrentAnswers,
		func(ctx context.Context, raw []byte) ([]byte, error) {
			a := asker.stops.AdmitTo(ctx, raw, seen, time.Now(), func(StopRequest) bool { return true })
			named := "node-a:boot-2"
			if a.Request.To == named {
				named = "node-a:boot-3"
			}
			return asker.stops.SealReply(StopReply{V: FleetWireVersion, Request: a.ID, Node: "node-a",
				Turn: a.Request.Turn, Answer: AnswerRestarted, Boot: named})
		})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unsub(context.Background()) })

	const stops = 2
	for i := range stops {
		if _, _, err := asker.Stop(t.Context(), owner, turnB, bootOf("node-a")); err == nil ||
			!strings.Contains(err.Error(), "two processes answer as node-a") {
			t.Errorf("stop %d answered %v; want two processes reported", i, err)
		}
	}
	var counted uint64
	for _, s := range rec.Read() {
		if s.Name == metrics.AssistantDuplicateBoots && s.Attrs["node"] == "node-a" {
			counted = s.Total
		}
	}
	if counted != stops {
		t.Errorf("counted %d sightings of two processes, want %d", counted, stops)
	}
	if got := slices.DeleteFunc(logged.messages(), func(m string) bool {
		return m != "assistant_duplicate_boots"
	}); len(got) != 1 {
		t.Errorf("logged two processes %d times for one pair, want once", len(got))
	}
}

// A REPLAY CARRYING NO WAIT IS REFUSED, and a replay's read ends when its
// asker's wait, counted from the request's arrival, less the reply's margin
// does: nobody reads on for an asker that stopped listening.
//
// Mutations, each red: answerReplay ignores Due's refusal; the read is
// bounded by the node's own ask budget, not the request's wait.
func TestAReplaysReadEndsWithItsAskersWait(t *testing.T) {
	t.Parallel()
	fleet := keysOf(t, "fleet-material", 1)
	srv := &deadlineServer{server: running()}
	here, _ := node(t, memory.NewBroker(), "node-a", fleet, srv)
	seal := func(wait int64) []byte {
		raw, err := here.replays.SealRequest(ReplayRequest{V: FleetWireVersion, ID: signedask.NewID(),
			Deadline: time.Now().Add(time.Minute), Node: "node-a", Owner: owner, Turn: turnB,
			BudgetMS: wait})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if out, err := here.answerReplay(t.Context(), seal(0)); err == nil || out != nil ||
		!srv.read().IsZero() {
		t.Errorf("a replay with no wait answered %v, %v; want refused, nothing read", out != nil, err)
	}

	arrived := time.Now()
	ctx := queue.Arriving(t.Context(), arrived)
	if _, err := here.answerReplay(ctx, seal(signedask.WaitMS(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if want := arrived.Add(time.Hour - replyMargin); !srv.read().Equal(want) {
		t.Errorf("the read was bounded at %v, want %v: the asker's wait from its arrival, less the "+
			"reply's margin", srv.read(), want)
	}
}

// deadlineServer is a server recording the deadline its replay read is
// handed.
type deadlineServer struct {
	*server
	at time.Time
}

func (s *deadlineServer) ReplayHere(ctx context.Context, who, turn uuid.UUID, after uint64) (
	[]wire.Frame, bool, error) {

	s.mu.Lock()
	s.at, _ = ctx.Deadline()
	s.mu.Unlock()
	return s.server.ReplayHere(ctx, who, turn, after)
}

func (s *deadlineServer) read() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.at
}

// ONLY A PROBE MAY NAME NO NODE: every node answers a probe, but a replay
// naming none is answered by nobody and reads nothing anywhere.
//
// Mutation: addressedTo admits a replay naming no node, red.
func TestAReplayNamingNoNodeReadsNothing(t *testing.T) {
	t.Parallel()
	fleet := keysOf(t, "fleet-material", 1)
	srv := &deadlineServer{server: running()}
	here, _ := node(t, memory.NewBroker(), "node-a", fleet, srv)
	raw, err := here.replays.SealRequest(ReplayRequest{V: FleetWireVersion, ID: signedask.NewID(),
		Deadline: time.Now().Add(time.Minute), Owner: owner, Turn: turnB,
		BudgetMS: signedask.WaitMS(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := here.answerReplay(t.Context(), raw); !errors.Is(err, errNotThisNode) || out != nil ||
		!srv.read().IsZero() {
		t.Errorf("a replay naming no node answered %v, %v; want no answer and nothing read", out != nil, err)
	}
}
