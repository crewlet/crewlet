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
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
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

// saveLog copies the log of emails as e's broker holds it now, without its consumers: a node goes on reading with one that
// it makes itself, and the copy of the one before can't be put beside that.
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
		server.JSApiStreamSnapshotRequest{DeliverSubject: inbox, NoConsumers: true}), &saved); err != nil || saved.Error != nil {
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
	lost    coord.StoodIn // what node-b had read ([lossBench.loses])
	refused error         // the last email's, if it was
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

// here is where this node's rows stand.
func (b *lossBench) here() coord.DomainPosition {
	at := b.running.runner.Stance()
	return coord.DomainPosition{Seq: at.At.Seq, Generation: at.At.Generation, StreamCreatedAt: at.KeyedTo, CheckpointStoredAt: at.StoredAt}
}

// loses has node-b have read another record than the log holds where this node's rows stand: one lost for sure.
func (b *lossBench) loses() {
	b.Helper()
	lost := b.here()
	lost.CheckpointStoredAt = time.Now()
	b.lost = coord.StoodIn{StreamCreatedAt: lost.StreamCreatedAt, Generation: lost.Generation, Seq: lost.Seq,
		StoredAt: lost.CheckpointStoredAt}
	b.reads("node-b", lost)
}

// replaced has node-b go on with this node's rows, and still say that it had read that record.
func (b *lossBench) replaced() {
	b.Helper()
	kept := b.here()
	kept.Stood = b.lost
	b.reads("node-b", kept)
}

// goesOn beats until the n-th email is written, which it is under whatever stop stands.
func (b *lossBench) goesOn(n int) {
	b.Helper()
	b.refused = nil
	defer func() {
		if b.Failed() {
			b.Logf("emails were refused last over: %v", b.refused)
		}
	}()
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
// A node whose copy was out of service, as while its log was put back, is asked again only a second later.
func (b *lossBench) takes(n int) bool {
	b.Helper()
	s, err := emailBook(b.T, b.e).Take(b.Context(), emailToSWE(b.T, n))
	var refused *statelog.Unavailable
	if errors.As(err, &refused) && (refused.Reason == statelog.ReasonLogTruncated && errors.Is(err, statelog.ErrLogTruncated) ||
		refused.Reason == statelog.ReasonWrongStream) || errors.As(err, new(*estate.ErrUnserved)) {
		b.refused = err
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
		{"one past its end, where its node found another", func(p *coord.DomainPosition, now time.Time) {
			p.Seq, p.CheckpointStoredAt, p.LogDiverged = p.Seq+2, now, true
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
				pos.Stood = coord.StoodIn{StreamCreatedAt: pos.StreamCreatedAt, Seq: pos.Seq, Generation: pos.Generation,
					StoredAt: pos.CheckpointStoredAt}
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
// Mutations: refuse only as long as the log's own verdict does; write down nothing of what was told.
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
		e, back := bootNode(t, node, cfg)
		waitUntil(t, 20*time.Second, node.Node.ID+"'s first heartbeat", func() bool {
			return !errors.Is(e.core.Load().log.lostEmail.refusal(), emailUnasked)
		})
		b := benchOf(t, e) // once that heartbeat has said where the node stands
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
	_, stopB = boot(&second)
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

// failingStops is a coordination store that fails the one question about the stop of email that a case names.
type failingStops struct {
	sharedFleet
	fails atomic.Value
}

var errNoStore = errors.New("the store can't be reached")

func (f *failingStops) failed(what string) error {
	if f.fails.Load() == what {
		return errNoStore
	}
	return nil
}

func (f *failingStops) EmailStop(ctx context.Context) (coord.EmailStop, bool, error) {
	if err := f.failed("read the stop"); err != nil {
		return coord.EmailStop{}, false, err
	}
	return f.sharedFleet.EmailStop(ctx)
}

func (f *failingStops) CreateEmailStop(ctx context.Context, s coord.EmailStop) (coord.EmailStop, bool, error) {
	if err := f.failed("write the stop"); err != nil {
		return coord.EmailStop{}, false, err
	}
	return f.sharedFleet.CreateEmailStop(ctx, s)
}

func (f *failingStops) EmailLoss(ctx context.Context) (coord.EmailLoss, error) {
	if err := f.failed("read what was told"); err != nil {
		return coord.EmailLoss{}, err
	}
	return f.sharedFleet.EmailLoss(ctx)
}

func (f *failingStops) SetEmailLoss(ctx context.Context, l coord.EmailLoss) (bool, error) {
	if err := f.failed("write what was told"); err != nil {
		return false, err
	}
	return f.sharedFleet.SetEmailLoss(ctx, l)
}

// EMAILS WAIT FOR THE STOP, and not for longer than it takes. Whatever of the store can't be reached keeps them out, which
// is said once, and the stop comes with the first look that reaches it. So does a copy of the stop that this node hasn't
// got yet. A log that a lagging member showed too short, and that holds the record after all, stops nothing. A write that
// comes before the first heartbeat looks itself.
//
// Mutations: serve where a look failed; end the refusal as the stop is written; end a finding by a look that says nothing;
// refuse a write until the heartbeat has looked.
func TestEmailsWaitForTheStopOfWhatTheirLogLost(t *testing.T) {
	logs := captureLogs(t)
	store := &failingStops{}
	store.fails.Store("nothing")
	e, js := aRunningNodeOver(t, emailSettingsDoc(50), Options{}, func(back *Backends) { store.sharedFleet, back.Fleet = back.Fleet, store })
	b := benchOf(t, e)
	b.goesOn(1)
	said := func(line string) (n int) {
		t.Helper()
		for _, record := range logs.records(t) {
			if record["msg"] == line {
				n++
			}
		}
		return n
	}
	n := 1

	for _, what := range []string{"read what was told", "read the stop", "write the stop", "write what was told"} {
		lines, findings := said("email_log_unjudged"), said("email_log_lost_records")
		store.fails.Store(what)
		b.loses()
		for look := range 3 {
			b.beat(look > 0)
			if look == 1 {
				b.replaced() // so that the log's own verdict refuses nothing any more
			}
			if n++; b.takes(n) {
				t.Fatalf("while nobody can %s, an email was written at look %d", what, look)
			}
		}
		if got := said("email_log_unjudged") - lines; got != 1 {
			t.Errorf("while nobody can %s, the log says so %d times in three looks", what, got)
		}
		if got := said("email_log_lost_records") - findings; got != 1 && what != "read what was told" {
			t.Errorf("while nobody can %s, the log names the finding %d times in three looks", what, got)
		}
		store.fails.Store("nothing")
		stood := b.stop()
		b.beat(false)
		if stop := b.stop(); stop.By != engineActor || strings.Contains(stop.Reason, lookAnew) ||
			stood.By != "" && stop.Version != stood.Version {
			t.Fatalf("once somebody can %s, email is stopped by %+v, after %+v", what, stop, stood)
		}
		n++
		b.goesOn(n)
		b.lift()
		b.leftAlone("once somebody could " + what)
	}

	// THE LOG ITSELF CAN'T BE READ, and nothing is left of what the look before had said.
	b.loses()
	b.replaced()
	rows, err := b.fleet.Positions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	stats, err := b.running.log.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	b.s.lookForLostEmail(cancelled(t), b.running, rows, nil, stats)
	if n++; b.takes(n) {
		t.Fatal("an email was written over a look that failed")
	}
	b.goesOn(n)
	b.lift()

	// THIS NODE'S OWN COPY of the stop hasn't got it yet, and an email goes by the copy.
	copied := b.s.emailStopped
	b.s.emailStopped = func() (*coord.EmailStop, bool) { return nil, true }
	b.loses()
	b.beat(false)
	b.replaced()
	b.beat(true)
	if n++; b.stop().By == "" || b.takes(n) {
		t.Fatalf("under the stop %+v that this node hasn't heard of, it writes an email", b.stop())
	}
	b.s.emailStopped = copied
	b.goesOn(n)
	b.lift()

	// A NODE THAT HAS JUST STARTED, and is asked to write an email before it beats.
	starts := func() {
		b.s.lostEmail.looking.Lock()
		defer b.s.lostEmail.looking.Unlock()
		b.s.lostEmail.set(false, nil)
	}
	starts()
	if n++; !b.takes(n) {
		t.Fatal("a node that has just started refuses an email over nothing")
	}
	b.loses()
	starts()
	if n++; b.takes(n) {
		t.Fatal("a node that has just started writes an email on a log that lost records")
	}
	b.replaced()
	b.goesOn(n)
	b.lift()

	// A RECORD THAT IS GONE BY THE NEXT LOOK, whichever it was, doesn't say that the log held what node-b had read.
	kept := b.here()
	lost := kept
	lost.Seq, lost.CheckpointStoredAt = lost.Seq+1, time.Now()
	b.reads("node-b", lost)
	b.beat(false)
	res, err := e.NodeGate().Evict(t.Context(), GateRequest{Node: "node-x", OpID: statelog.NewOpID(time.Now(), "gone"), By: gateOperator})
	if err != nil || !res.Complete() || b.here().Seq != lost.Seq {
		t.Fatalf("write another record at %d: %+v, %v", lost.Seq, res, err)
	}
	stream, err := js.Stream(t.Context(), b.running.spec.Name)
	if err == nil {
		err = stream.Purge(t.Context(), natsjs.WithPurgeSubject(emaildomain.EvictionSubject("node-x").Wire()))
	}
	if err != nil {
		t.Fatalf("take the record at %d off the log: %v", lost.Seq, err)
	}
	b.reads("node-b", kept)
	b.beat(false)
	if n++; b.takes(n) {
		t.Fatal("an email was written though nothing says that the log held what it had seemed to lose")
	}
	b.beat(true)
	if stop := b.stop(); stop.By != engineActor {
		t.Fatalf("what the log says nothing of any more stops nothing: %+v", stop)
	}
	b.goesOn(n)
	b.lift()

	// A MEMBER THAT LAGS, and has caught up at the next look.
	short := saveLog(t, e)
	n++
	b.goesOn(n)
	full, cleared := saveLog(t, e), said("email_log_lost_records_cleared")
	putLogBack(t, e, short)
	b.beat(false)
	if n++; b.takes(n) || b.stop().By != "" {
		t.Fatalf("on a log that ends too early, an email was written or stopped at once: %+v", b.stop())
	}
	putLogBack(t, e, full)
	b.leftAlone("the log holds the record after all")
	b.goesOn(n)
	if got := said("email_log_lost_records_cleared") - cleared; got != 1 {
		t.Errorf("the log says %d times that nothing was lost after all", got)
	}
}

// WHOEVER HAD STOPPED EMAIL BEFORE IS NOT LOST BY IT. A person's stop gives way and they are named, and the engine's own
// keeps its reason and its date and gains one sentence, however much is lost after it. The rows that show a loss are kept
// from a peer's snapshot until somebody was told of it. And a log that is made anew has lost only what this node's rows
// lack, unless another node's went on in their place.
//
// Mutations: put the engine's own stop anew; give a passed node's rows up first; count every record of a deleted log, or
// one that a reanchor of further rows brings.
func TestWhatALossOfEmailsSaysAndToWhom(t *testing.T) {
	t.Parallel()
	e, js := aRunningNodeOf(t, emailSettingsDoc(50))
	b := benchOf(t, e)
	b.goesOn(1)

	// ITS OWN ROWS SHOW THE LOSS, and a peer has re-anchored past them, so a rejoin would take the peer's.
	short := saveLog(t, e)
	b.goesOn(2)
	full := saveLog(t, e)
	putLogBack(t, e, short)
	keeps := func() (joinNeed, bool) {
		t.Helper()
		need := joinNeed{want: statelog.OfferRequest{Holding: map[string]statelog.AskedRecord{}, Lost: map[string]uint64{},
			Need: map[string]uint64{}}, lost: map[string]statelog.LostRows{}}
		logs, stats, passed := b.s.openLogs(), map[string]jetstream.LogStats{}, map[string]uint32{}
		for name, log := range logs {
			var err error
			if stats[name], err = log.Stats(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		passed[b.running.domain.Name()] = b.here().Generation + 1
		if err := b.s.undecided(t.Context(), &need, logs, stats, passed); err != nil {
			t.Fatal(err)
		}
		return need, slices.ContainsFunc(need.kept, func(l statelog.LostRows) bool { return l.Stream == b.running.spec.Name })
	}
	if need, kept := keeps(); !kept {
		t.Errorf("a peer's snapshot may replace the only rows that show a loss nobody was told of: %+v", need)
	}
	b.beat(false)
	b.beat(true)
	if stop := b.stop(); stop.By != engineActor {
		t.Fatalf("a loss that this node's own rows show stops nothing: %+v", stop)
	}
	if need, kept := keeps(); kept || need.want.Holding[b.running.domain.Name()].Seq != b.here().Seq {
		t.Errorf("once somebody was told, a rejoin goes on waiting: %+v", need)
	}
	putLogBack(t, e, full)
	b.goesOn(3)
	b.lift()

	// A PERSON'S STOP, and then the engine's own.
	if _, stopped, err := b.fleet.CreateEmailStop(t.Context(), omarsStop); err != nil || !stopped {
		t.Fatalf("stop email: %v, %v", stopped, err)
	}
	b.loses()
	b.beat(false)
	first := b.stop()
	if first.By != engineActor || !strings.Contains(first.Reason, "Ask "+omarsStop.By+" too") ||
		strings.Contains(first.Reason, omarsStop.Reason) || first.At.Equal(omarsStop.At) {
		t.Errorf("over a person's stop stands %+v", first)
	}
	for range 2 {
		b.loses()
		b.beat(false)
		again := b.stop()
		said, since, _ := strings.Cut(again.Reason, lookAnew)
		if again.Version == first.Version || said != first.Reason || !again.At.Equal(first.At) || strings.Count(again.Reason, lookAnew) != 1 ||
			!strings.HasPrefix(since, string(byBroker)) {
			t.Errorf("over the engine's own stop stands %+v", again)
		}
	}
	b.replaced()
	b.goesOn(4)
	b.lift()

	// A LOG MADE ANEW, on which nobody goes on before a reanchor.
	was := b.here()
	b.reads("node-b", was)
	rebuildLog(t, js, b.running.spec)
	b.leftAlone("the log was made anew, and every node stands where this one does")
	made, err := b.running.log.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	was.Seq, was.CheckpointStoredAt = was.Seq+1, time.Now()
	b.reads("node-b", was)
	b.reads("node-c", coord.DomainPosition{Generation: was.Generation + 1, StreamCreatedAt: made.CreatedAt})
	b.leftAlone("the rows of another node, which had read as far, went on in the place of this one's")
	b.reads("node-c", was)
	b.beat(false)
	if stop := b.stop(); stop.By != engineActor || !strings.Contains(stop.Reason, "without the agents' email log") {
		t.Errorf("the log was made anew, and one node had read further than this one: %+v", stop)
	}
}

// A LOSS OF WHAT NOBODY HAS STOPS NOTHING, then or for an email that comes later. So says a node without an email, which can't
// say it for one whose own rows hold what was lost, nor before it has what a trim took from the log.
//
// Mutations: stop a company that has no email; write nothing down of it; let it speak for every node, or before it can know.
func TestALossOfEmailsThatNobodyHasStopsNothing(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNodeOf(t, emailSettingsDoc(50))
	b := benchOf(t, e)
	empty := saveLog(t, e)
	node := b.here()
	node.Stood = coord.StoodIn{StreamCreatedAt: node.StreamCreatedAt, Seq: 2, StoredAt: time.Now()}
	r := readRecord{log: node.StreamCreatedAt.UnixMicro(), seq: 2, stored: node.Stood.StoredAt.UnixMicro()}

	b.s.lostEmail.looking.Lock()
	err := b.s.answerLostEmail(t.Context(), b.running, statelog.Stance{}, jetstream.LogStats{FirstSeq: 5, LastSeq: 9},
		map[readRecord]foundLost{r: {sure: true}})
	b.s.lostEmail.looking.Unlock()
	if told, readErr := b.fleet.EmailLoss(t.Context()); err == nil || readErr != nil || told.Version != 0 {
		t.Fatalf("a node that lacks what a trim took says that nobody has an email: %+v, %v, %v", told, err, readErr)
	}

	b.reads("node-b", node)
	b.beat(false)
	if stop := b.stop(); stop.By != "" || !b.takes(1) {
		t.Fatalf("a company without an email is stopped by %+v, or its first one refused", stop)
	}
	b.leftAlone("an email that came after the loss")

	// THIS NODE'S OWN ROWS hold an email from what the other said nobody has.
	told, err := b.fleet.EmailLoss(t.Context())
	if err != nil || told.Stopped || !told.Covers(r.storedAt()) {
		t.Fatalf("it is written down that %+v is answered, %v", told, err)
	}
	told.Upto = time.Now()
	if written, err := b.fleet.SetEmailLoss(t.Context(), told); err != nil || !written {
		t.Fatalf("write down what was told: %v, %v", written, err)
	}
	putLogBack(t, e, empty)
	b.beat(false)
	b.beat(true)
	if stop := b.stop(); stop.By != engineActor {
		t.Errorf("a loss of an email that this node has stops nothing: %+v", stop)
	}
}
