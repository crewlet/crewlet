package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// savedLog is one log of a broker, copied while the broker runs.
type savedLog struct {
	Config json.RawMessage  `json:"config"`
	State  json.RawMessage  `json:"state"`
	Error  *server.ApiError `json:"error,omitempty"`
	chunks [][]byte
}

// askBroker sends one request of the broker's own interface on e's broker, and answers with its reply.
func askBroker(t *testing.T, e *Engine, subject string, body any) []byte {
	t.Helper()
	raw, isRaw := body.([]byte)
	if !isRaw {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			t.Fatal(err)
		}
		if subject, err = e.backends.API().Subject(subject); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	reply, err := brokerConn(t, e).RequestWithContext(ctx, subject, raw)
	if err != nil {
		t.Fatalf("ask the broker on %s: %v", subject, err)
	}
	return reply.Data
}

// brokerConn is e's connection to its broker.
func brokerConn(t *testing.T, e *Engine) *nats.Conn {
	t.Helper()
	q, ok := e.backends.Queue.(interface{ Conn() *nats.Conn })
	if !ok {
		t.Fatalf("the stream is %T, on no broker", e.backends.Queue)
	}
	return q.Conn()
}

// saveLog copies the log of emails as e's broker holds it now, consumers and all.
func saveLog(t *testing.T, e *Engine) (saved savedLog) {
	t.Helper()
	nc := brokerConn(t, e)
	inbox := nc.NewRespInbox()
	sub, err := nc.SubscribeSync(inbox)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	name := emaildomain.Domain{}.Stream().Name
	if err = json.Unmarshal(askBroker(t, e, fmt.Sprintf(server.JSApiStreamSnapshotT, name),
		server.JSApiStreamSnapshotRequest{DeliverSubject: inbox}), &saved); err != nil || saved.Error != nil {
		t.Fatalf("copy %s: %v, %+v", name, err, saved.Error)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	for {
		chunk, err := sub.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("copy %s: %v", name, err)
		}
		if len(chunk.Data) == 0 {
			if status := chunk.Header.Get("Status"); status != "" && status != "204" {
				t.Fatalf("copy %s: the broker gave up: %s", name, status)
			}
			return saved
		}
		saved.chunks = append(saved.chunks, chunk.Data)
		if chunk.Reply != "" {
			if err = chunk.Respond(nil); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// putLogBack has e's broker come back with the log of emails as it was saved: the same log, made when it was.
func putLogBack(t *testing.T, e *Engine, saved savedLog) {
	t.Helper()
	name := emaildomain.Domain{}.Stream().Name
	if err := jetStreamOf(t, e.backends).DeleteStream(t.Context(), name); err != nil {
		t.Fatalf("delete %s: %v", name, err)
	}
	var started server.JSApiStreamRestoreResponse
	if err := json.Unmarshal(askBroker(t, e, fmt.Sprintf(server.JSApiStreamRestoreT, name), saved), &started); err != nil ||
		started.Error != nil {
		t.Fatalf("put %s back: %v, %+v", name, err, started.Error)
	}
	for _, chunk := range saved.chunks {
		if refused := askBroker(t, e, started.DeliverSubject, chunk); len(refused) > 0 {
			t.Fatalf("put %s back: %s", name, refused)
		}
	}
	var done server.JSApiStreamCreateResponse
	if err := json.Unmarshal(askBroker(t, e, started.DeliverSubject, []byte{}), &done); err != nil || done.Error != nil {
		t.Fatalf("put %s back: %v, %+v", name, err, done.Error)
	}
}

// lossBench is a running node whose heartbeats and looks a case makes itself, until it lets go of them.
type lossBench struct {
	*testing.T
	e       *Engine
	s       *stateLog
	running *runningLog
	fleet   coord.Fleet
	letGo   func()
}

// benchOf holds e's own heartbeat off, so that only [lossBench.beat] looks.
func benchOf(t *testing.T, e *Engine) *lossBench {
	t.Helper()
	s := e.core.Load().log
	b := &lossBench{T: t, e: e, s: s, running: s.Domain(emaildomain.Domain{}.Name()), fleet: e.backends.Fleet,
		letGo: sync.OnceFunc(s.publishing.Unlock)}
	quietRetention(t, e)
	quietHeartbeat(s)
	s.publishing.Lock()
	t.Cleanup(b.letGo)
	return b
}

// beat is one heartbeat. later has what the ones before found be found a while ago, so that it is a second look at it.
func (b *lossBench) beat(later bool) {
	b.Helper()
	if l := &b.s.lostEmail; later {
		l.looking.Lock()
		l.mu.Lock()
		for r, is := range l.found {
			is.since = is.since.Add(-lookAgainAfter)
			l.found[r] = is
		}
		l.mu.Unlock()
		l.looking.Unlock()
	}
	b.s.publishing.Unlock()
	b.s.publishPositions(b.Context())
	b.s.publishing.Lock()
}

// goesOn beats until the n-th email is written, which it is under whatever stop stands.
func (b *lossBench) goesOn(n int) {
	b.Helper()
	waitUntil(b, 20*time.Second, "emails to be written again", func() bool { b.beat(true); return b.takes(n) })
}

// leftAlone fails the case where email is stopped, though nothing was lost, or somebody lifted what was put for it. It is
// asked at two looks, the second of which answers whatever the first found.
func (b *lossBench) leftAlone(when string) {
	b.Helper()
	b.beat(false)
	b.beat(true)
	if stop := b.stop(); stop.By != "" {
		b.Fatalf("%s: email is stopped: %+v", when, stop)
	}
}

// stop is the stop in the store, zero for none.
func (b *lossBench) stop() coord.EmailStop {
	b.Helper()
	stop, _, err := b.fleet.EmailStop(b.Context())
	if err != nil {
		b.Fatal(err)
	}
	return stop
}

// lift lifts the stop that stands, as whoever has looked does.
func (b *lossBench) lift() {
	b.Helper()
	if lifted, err := b.fleet.DeleteEmailStop(b.Context(), b.stop().Version); err != nil || !lifted {
		b.Fatalf("lift the stop: %v, %v", lifted, err)
	}
}

// takes writes the n-th email, and is whether the log took it. A refusal that is not for what the log lost fails the case.
func (b *lossBench) takes(n int) bool {
	b.Helper()
	s, err := emailBook(b.T, b.e).Take(b.Context(), emailToSWE(b.T, n))
	var refused *statelog.Unavailable
	if errors.As(err, &refused) && refused.Reason == statelog.ReasonLogTruncated && errors.Is(err, statelog.ErrLogTruncated) {
		return false
	}
	if err != nil || s.State != email.StateAccepted {
		b.Fatalf("email %d: %+v, %v", n, s, err)
	}
	return true
}

// reads puts a row into the register that says node had read what pos says.
func (b *lossBench) reads(node string, pos coord.DomainPosition) {
	b.Helper()
	b.readsOn(node, emaildomain.Domain{}.Name(), pos)
}

func (b *lossBench) readsOn(node, domain string, pos coord.DomainPosition) {
	b.Helper()
	if err := b.fleet.PutPositions(b.Context(), coord.NodePositions{NodeID: node, At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{domain: pos}}); err != nil {
		b.Fatal(err)
	}
}

// bookEnd is the last record of the book on the log.
func (b *lossBench) bookEnd() uint64 {
	b.Helper()
	seq, _, err := b.running.log.LastSeq(b.Context(), emaildomain.BookSubject().Wire())
	if err != nil {
		b.Fatal(err)
	}
	return seq
}

// WHAT A LOSS IS, AND WHAT IS NONE. The log ends below what a node had read, holds another record there, or is an older
// one: email stops, whoever had read it, and whatever its row says now. Before that not one email is written, and a log
// that only ends too early is looked at twice. A record that the log holds, one that a trim took, one of another log and
// one that no instant names stop nothing.
//
// Mutations: leave out any of the four verdicts, or a row's Stood; answer at the first look; ask by the number alone.
func TestEmailStopsForWhatItsLogLost(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNodeOf(t, emailSettingsDoc(50))
	b := benchOf(t, e)
	n := 1
	waitUntil(t, 20*time.Second, "an email to be accepted", func() bool { return b.takes(n) })
	live := func() (coord.DomainPosition, uint64) {
		t.Helper()
		end := endOf(t, b.running)
		_, _, stored, held, err := b.running.log.At(t.Context(), end)
		if err != nil || !held {
			t.Fatalf("read the log's end %d: %v, %v", end, held, err)
		}
		at := b.running.runner.Committed()
		return coord.DomainPosition{Seq: end, Generation: at.Generation, StreamCreatedAt: b.running.runner.KeyedTo(),
			CheckpointStoredAt: stored}, end
	}
	for _, tc := range []struct {
		what  string
		read  func(pos *coord.DomainPosition, now time.Time)
		looks int // until email stops, 0 for never
	}{
		{"the record that the log holds", func(*coord.DomainPosition, time.Time) {}, 0},
		{"one past its end", func(p *coord.DomainPosition, now time.Time) { p.Seq, p.CheckpointStoredAt = p.Seq+2, now }, 2},
		{"another than it holds", func(p *coord.DomainPosition, now time.Time) { p.CheckpointStoredAt = now }, 1},
		{"one that its node says is another", func(p *coord.DomainPosition, now time.Time) {
			p.CheckpointStoredAt, p.LogDiverged = now, true
		}, 1},
		{"one past its end, before the node's rows were replaced", func(p *coord.DomainPosition, now time.Time) {
			p.Stood = coord.StoodIn{StreamCreatedAt: p.StreamCreatedAt, Seq: p.Seq + 2, StoredAt: now}
		}, 2},
		{"the opener of a reanchor, past its end", func(p *coord.DomainPosition, now time.Time) {
			p.OpenerSeq, p.OpenerStoredAt = p.Seq+2, now
		}, 2},
		{"one of a log that was made later", func(p *coord.DomainPosition, now time.Time) {
			p.Seq, p.CheckpointStoredAt, p.StreamCreatedAt = 1, now, p.StreamCreatedAt.Add(time.Second)
		}, 1},
		{"one of a log that was made before", func(p *coord.DomainPosition, now time.Time) {
			p.Seq, p.CheckpointStoredAt, p.StreamCreatedAt = p.Seq+2, now, p.StreamCreatedAt.Add(-time.Second)
		}, 0},
		{"one whose number alone is known", func(p *coord.DomainPosition, _ time.Time) { p.CheckpointStoredAt = time.Time{} }, 0},
	} {
		pos, _ := live()
		tc.read(&pos, time.Now())
		b.reads("node-b", pos)
		for look := 1; look <= max(tc.looks, 2); look++ {
			b.beat(look > 1)
			if stopped := b.stop().By != ""; stopped != (tc.looks > 0 && look >= tc.looks) {
				t.Fatalf("%s, at look %d: email is stopped: %v", tc.what, look, stopped)
			}
			// THE STOP STANDS BEFORE A WRITE DOES: the look after it lets go, once this node's own copy says so too.
			if n++; look <= tc.looks && b.takes(n) {
				t.Fatalf("%s: an email was written at look %d", tc.what, look)
			}
		}
		if tc.looks > 0 {
			// ANOTHER NODE'S ROWS in the place of node-b's, whose own row still says what it had read.
			if pos.Stood == (coord.StoodIn{}) {
				pos = pos.Judged()
				pos.Stood = coord.StoodIn{StreamCreatedAt: pos.StreamCreatedAt, Seq: pos.Seq, Generation: pos.Generation, StoredAt: pos.CheckpointStoredAt}
			}
			replaced, _ := live()
			replaced.Stood = pos.Stood
			b.reads("node-b", replaced)
			b.goesOn(n)
			if stop := b.stop(); stop.By != engineActor || stop.ByKind != iam.ActorSystem ||
				!strings.Contains(stop.Reason, "came back from an older copy") || !strings.Contains(stop.Reason, "`crewlet email list` first") {
				t.Errorf("%s: whoever asks is told %+v", tc.what, stop)
			}
			b.lift()
		} else if !b.takes(n) {
			t.Fatalf("%s: emails are refused", tc.what)
		}
		b.leftAlone(tc.what + ", once lifted")
	}
	// ANOTHER LOG'S LOSS IS NONE OF THIS ONE'S.
	pos := b.running.runner.Stance()
	b.readsOn("node-b", worklet.Domain{}.Name(), coord.DomainPosition{Seq: pos.At.Seq + 1000, StreamCreatedAt: b.s.Domain(
		worklet.Domain{}.Name()).runner.KeyedTo(), CheckpointStoredAt: time.Now()})
	b.leftAlone("a loss of the tracker's log")
	if err := b.s.Domain(worklet.Domain{}.Name()).runner.Truncated(); err == nil {
		t.Fatal("the premise: the tracker's log lost nothing")
	}
	if n++; !b.takes(n) {
		t.Error("a loss of the tracker's log has emails refused")
	}
}

// A BROKER THAT COMES BACK FROM AN OLDER COPY STOPS EMAIL WHICHEVER WAY THE FLEET GOES ON, on two nodes and a broker as an
// operator has them. One of them had read what the log lost, and is evicted before anybody was told: the other, which
// never read it, writes no email until the stop stands. Then the log loses more, and the rows of the node that had read
// that are replaced, which a node that starts on them finds in its own row all the same. A stop that somebody lifted
// stays lifted for both, however often they start.
//
// Mutations: let go of the refusal as the peer's rows are given up; ask no row what it had read before; write down nothing.
func TestAShorterEmailLogStopsEmailWhicheverWayTheFleetGoesOn(t *testing.T) {
	t.Parallel()
	base, cfg := brokertest.TempDir(t), parseCompany(t, emailSettingsDoc(50))
	first := testBootstrap(t)
	first.Node.ID = "node-a"
	first.Store.Path = filepath.Join(base, "a", "crewlet.db")
	brokertest.StoreIn(&first.Stream, filepath.Join(base, "stream"))
	brokertest.GitletCacheIn(&first.Gitlet)
	SeedStore(t, &first)
	boot := func(node *config.Bootstrap) (*lossBench, func()) {
		t.Helper()
		at := time.Now()
		e, back := bootNode(t, node, cfg)
		waitUntil(t, 20*time.Second, node.Node.ID+" to say where it stands", func() bool {
			rows, err := back.Fleet.Positions(t.Context())
			return err == nil && slices.ContainsFunc(rows, func(row coord.NodePositions) bool { return row.NodeID == node.Node.ID && row.At.After(at) })
		})
		b := benchOf(t, e)
		return b, func() { b.letGo(); stopNode(e, back) }
	}

	a, stopA := boot(&first)
	a.goesOn(1)
	stopA()
	copied := filepath.Join(base, "copy")
	copyStoppedBroker(t, copied, first.Stream.StoreDir)
	second := first
	second.Node.ID = "node-b"
	second.Store.Path = filepath.Join(base, "b", "crewlet.db")
	if err := os.CopyFS(filepath.Dir(second.Store.Path), os.DirFS(filepath.Dir(first.Store.Path))); err != nil {
		t.Fatalf("copy node-a's store as node-b's: %v", err)
	}
	b, stopB := boot(&second)
	b.goesOn(2)
	stopB()

	// THE BROKER COMES BACK, node-b says once what it had read, and is gone.
	restoreBroker(t, copied, &first, &second)
	b, stopB = boot(&second)
	stopB()
	a, stopA = boot(&first)
	if a.takes(3) {
		t.Fatal("node-a wrote an email on a log that lost what node-b had read")
	}
	res, err := a.e.NodeGate().Evict(t.Context(), GateRequest{Node: "node-b", OpID: statelog.NewOpID(time.Now(), "gone"), By: gateOperator})
	if err != nil || !res.Complete() {
		t.Fatalf("evict node-b: %+v, %v", res, err)
	}
	a.beat(false)
	if err := a.running.runner.Truncated(); err != nil {
		t.Fatalf("the premise: with node-b evicted the log itself is written again: %v", err)
	}
	if a.takes(3) && a.stop().By == "" {
		t.Fatal("with node-b evicted, node-a wrote an email before email was stopped")
	}
	a.beat(true)
	if stop := a.stop(); stop.By != engineActor {
		t.Fatalf("after node-b's eviction email is stopped by %+v", stop)
	}
	a.goesOn(3)
	if stop := a.stop(); stop.By != engineActor {
		t.Fatalf("the stop didn't survive: %+v", stop)
	}

	// LIFTED, IT STAYS LIFTED for both, whose log goes on with numbers that it gives out again.
	a.lift()
	a.leftAlone("at node-a's next beats")
	stopA()
	b, stopB = boot(&second)
	b.leftAlone("as node-b finds it in its own rows")
	stopB()
	a, stopA = boot(&first)
	a.leftAlone("as node-a starts anew")

	// A SECOND LOSS, and the rows that held it are replaced before anybody was told.
	saved := saveLog(t, a.e)
	a.goesOn(4)
	a.beat(true)
	putLogBack(t, a.e, saved)
	stopA()
	if err := os.RemoveAll(filepath.Dir(first.Store.Path)); err != nil {
		t.Fatal(err)
	}
	SeedStore(t, &first)
	a, stopA = boot(&first)
	defer stopA()
	if a.takes(5) && a.stop().By == "" {
		t.Fatal("with its rows replaced, node-a wrote an email before email was stopped")
	}
	a.beat(true)
	if stop := a.stop(); stop.By != engineActor {
		t.Fatalf("a second loss, whose rows were replaced, stops nothing: %+v", stop)
	}
	a.goesOn(5)
	a.lift()
	a.leftAlone("once the second is lifted too")
}
