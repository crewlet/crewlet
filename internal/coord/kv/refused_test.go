package kv

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// refusedReads is a fleet store on a broker where every read of the positions by their leader, a
// message's and the index's, is refused while refuse is set, as a member whose list of streams
// stopped refuses it.
type refusedReads struct {
	*FleetStore
	broker *server.Server
	refuse atomic.Bool
}

func openRefusedReads(t *testing.T) *refusedReads {
	t.Helper()
	ns, nc := embeddedServer(t)
	r := &refusedReads{FleetStore: openFleetForTest(t, nc, "refused"), broker: ns}
	r.refuse.Store(true)
	for _, subject := range []string{jsapitest.MsgGet(bucketStream(r.positions)), jsapitest.StreamInfo(bucketStream(r.positions))} {
		held := jsapitest.Hold(t, ns, subject)
		go func() {
			for {
				read, err := held.Next(t.Context())
				if err != nil {
					return
				}
				if r.refuse.Load() {
					_ = read.Leaderless()
				} else {
					_ = read.Pass()
				}
			}
		}()
	}
	return r
}

// begin writes the empty record, which a create reads the leader for.
func (r *refusedReads) begin(t *testing.T) coord.NodesAway {
	t.Helper()
	r.refuse.Store(false)
	defer r.refuse.Store(true)
	away, ok, err := r.SetNodesAway(t.Context(), coord.NodesAway{})
	if err != nil || !ok {
		t.Fatalf("write the empty record = %v, %v", ok, err)
	}
	return away
}

// stored is the newest message of the positions.
func (r *refusedReads) stored(t *testing.T) uint64 {
	t.Helper()
	r.refuse.Store(false)
	defer r.refuse.Store(true)
	info, err := jsapi.LookupStream(t.Context(), r.js, bucketStream(r.positions))
	if err != nil {
		t.Fatal(err)
	}
	return info.State.LastSeq
}

// awayFor is node's entry as it is told to restart.
func awayFor(node string) coord.NodeAway {
	return coord.NodeAway{Node: node, Boot: node + ":1", Reason: coord.AwayRestart, State: coord.AwayDraining,
		Until: fleettime.New(time.Now, nil).DeadlineIn(time.Minute)}
}

// WHO IS AWAY IS READ AND CLAIMED WHILE A MEMBER REFUSES EVERY READ OF A LEADER, or no node could be
// told to restart, the refusing one among them. The question stores nothing. Where the leader names
// no value nobody is called away or back: that is no answer. And it is this record's way alone.
//
// Mutation: read the record as any other; take the leader's 0 for a record nobody wrote; ask with a
// write that is taken; or read every key so.
func TestTheNodesAwayAreReadThoughAMemberRefusesIt(t *testing.T) {
	t.Parallel()
	f := openRefusedReads(t)
	shortly := func() context.Context {
		ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
		t.Cleanup(cancel)
		return ctx
	}
	if away, err := f.NodesAway(shortly()); !errors.Is(err, coord.ErrUnavailable) {
		t.Errorf("a record that nobody wrote, or that the leader can't read = %+v, %v; want ErrUnavailable", away, err)
	}
	written := f.begin(t)
	before := f.stored(t)
	first, err := f.NodesAway(t.Context())
	if err != nil || first.Version != written.Version || len(first.Nodes) != 0 {
		t.Fatalf("the empty record = %+v, %v; want it, at version %d", first, err, written.Version)
	}
	if after := f.stored(t); after != before {
		t.Errorf("reading the record left %d messages beside it", after-before)
	}

	claimed := first
	claimed.Nodes = []coord.NodeAway{awayFor("node-a")}
	if _, ok, err := f.SetNodesAway(t.Context(), claimed); err != nil || !ok {
		t.Fatalf("a claim at the version that was read = %v, %v; want it taken", ok, err)
	}
	late := first
	late.Nodes = []coord.NodeAway{awayFor("node-b")}
	if _, ok, err := f.SetNodesAway(t.Context(), late); err != nil || ok {
		t.Errorf("a claim at the version before = %v, %v; want it refused, since another node went", ok, err)
	}
	if now, err := f.NodesAway(t.Context()); err != nil || len(now.Nodes) != 1 || now.Nodes[0].Node != "node-a" {
		t.Errorf("the record = %+v, %v; want node-a on it", now, err)
	}
	if kve, err := f.get(shortly(), f.positions, coord.NodesAwayKey()); !errors.Is(err, context.DeadlineExceeded) && !jsprovision.Leaderless(err) {
		t.Errorf("the way every other key is read = %v, %v; want it refused still", kve, err)
	}
}

// A VALUE REPLACED WHILE IT IS READ, or one that the copy asked for it doesn't hold yet, is asked for
// again, and is never an absence.
//
// Mutation: answer the first "not found" for the record, or as nobody away.
func TestTheNodesAwayAreAskedForAgainWhereACopyLacksThem(t *testing.T) {
	t.Parallel()
	f := openRefusedReads(t)
	first := f.begin(t)
	held := jsapitest.Hold(t, f.broker, "$JS.API.DIRECT.GET."+bucketStream(f.positions))
	type answer struct {
		away coord.NodesAway
		err  error
	}
	answered := make(chan answer, 1)
	go func() {
		away, err := f.NodesAway(t.Context())
		answered <- answer{away, err}
	}()
	read, err := held.Next(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	first.Nodes = []coord.NodeAway{awayFor("node-a")}
	if _, ok, err := f.SetNodesAway(t.Context(), first); err != nil || !ok {
		t.Fatalf("write over the record while it is read = %v, %v", ok, err)
	}
	if err := read.Pass(); err != nil {
		t.Fatal(err)
	}
	held.Release()
	if got := <-answered; got.err != nil || len(got.away.Nodes) != 1 {
		t.Errorf("the record = %+v, %v; want the one that replaced it", got.away, got.err)
	}
}

// takesAnything is a broker that takes a write at whatever revision it names.
type takesAnything struct {
	jetstream.JetStream
	taken int
}

func (b *takesAnything) PublishMsg(ctx context.Context, m *nats.Msg, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	b.taken++
	return b.JetStream.PublishMsg(ctx, m)
}

// A WRITE THAT WAS TO BE REFUSED AND WAS TAKEN is an error and no reading, isn't made twice, and
// leaves a record that reads as unreadable, never as nobody away.
//
// Mutation: go on asking after it, or take it for a record nobody wrote.
func TestAQuestionThatIsTakenForAWriteIsAnError(t *testing.T) {
	t.Parallel()
	f := openRefusedReads(t)
	first := f.begin(t)
	first.Nodes = []coord.NodeAway{awayFor("node-a")}
	if _, ok, err := f.SetNodesAway(t.Context(), first); err != nil || !ok {
		t.Fatalf("write the record = %v, %v", ok, err)
	}
	b := f.positions.(settledBucket)
	broker := &takesAnything{JetStream: b.js}
	b.js = broker
	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel()
	if kve, err := getThoughRefused(ctx, f.js, b, coord.NodesAwayKey()); !errors.Is(err, errTaken) || broker.taken != 1 {
		t.Errorf("a question that was taken for a write = %v, %v after %d of them; want errTaken after one", kve, err, broker.taken)
	}
	if away, err := f.NodesAway(t.Context()); !errors.Is(err, coord.ErrUnavailable) {
		t.Errorf("the record it wrote over = %+v, %v; want ErrUnavailable", away, err)
	}
}

// ONLY THE LEADER'S OWN COMPARISON NAMES A REVISION: not its refusal while an earlier write is in
// flight, and nothing else.
//
// Mutation: read any refusal, or take a number that isn't there for 0.
func TestWhatNamesTheNewestRevision(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err   error
		want  uint64
		named bool
	}{
		"at another revision":        {server.NewJSStreamWrongLastSequenceError(57), 57, true},
		"none it can read":           {server.NewJSStreamWrongLastSequenceError(0), 0, true},
		"an earlier one's under way": {server.NewJSStreamWrongLastSequenceConstantError(), 0, false},
		"another refusal":            {server.NewJSClusterNotAvailError(), 0, false},
		"another one with a number":  {server.NewJSStreamWrongLastMsgIDError("57"), 0, false},
		"without a number":           {&server.ApiError{Code: 400, ErrCode: uint16(server.JSStreamWrongLastSequenceErrF), Description: "wrong last sequence"}, 0, false},
		"no answer":                  {context.DeadlineExceeded, 0, false},
	} {
		if got, named := newestNamed(jsapi.ClientError(c.err)); got != c.want || named != c.named {
			t.Errorf("%s: names %d (%t), want %d (%t)", name, got, named, c.want, c.named)
		}
	}
}
