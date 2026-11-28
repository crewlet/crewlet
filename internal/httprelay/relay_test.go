package httprelay

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/signedask"
)

// --- fixture ---------------------------------------------------------------

var ring = recordseal.OneKey("k", "relay-test-key")

// node is one process of a two-node fleet: its relay, served on the fleet's
// broker, and the entry route a client calls it on.
type node struct {
	relay *Relay
	entry *httptest.Server
	// verdict is what this node's Admit answers.
	verdict atomic.Value
	// mute, once set, makes every Ask this node sends go unanswered: the
	// node is still running, and nothing it says reaches anybody.
	mute atomic.Bool
	// admitting, once set, is called by this node's Admit before it answers,
	// so a case can hold an OPEN while it is being admitted.
	admitting atomic.Pointer[func()]
	// answered counts the requests this node has answered, OPEN and CLOSE
	// on its node subject and frames on an exchange's.
	answered atomic.Int64
}

// muteable is a node's broker, which its node can silence, and which counts
// what the node answers.
type muteable struct {
	Fabric
	mute     *atomic.Bool
	answered *atomic.Int64
}

func (m muteable) Serve(ctx context.Context, subject string, answers int, h queue.AnswerFunc) (queue.Unsubscribe, error) {
	return m.Fabric.Serve(ctx, subject, answers, func(ctx context.Context, raw []byte) ([]byte, error) {
		defer m.answered.Add(1)
		return h(ctx, raw)
	})
}

func (m muteable) Ask(ctx context.Context, subject string, request []byte, want int) ([][]byte, error) {
	if m.mute.Load() {
		<-ctx.Done()
		return nil, nil
	}
	return m.Fabric.Ask(ctx, subject, request, want)
}

// fleet starts two nodes over one broker. The holder answers with h; the
// entry forwards every request it gets to the holder's incarnation. tune, when
// set, is handed each relay before it serves: its clocks, or its time.
func fleet(t *testing.T, h http.Handler, tune func(*Relay)) (entry, holder *node) {
	t.Helper()
	broker := memory.NewBroker()
	start := func(id string, handler http.Handler) *node {
		q := broker.Client()
		if err := q.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		n := &node{}
		n.verdict.Store(Serve)
		rl, err := New(Options{
			Fabric: muteable{Fabric: q, mute: &n.mute, answered: &n.answered}, Name: "testrelay", Node: id, Owner: id + ":incarnation", Keyring: ring,
			Admit: func(*http.Request) Verdict {
				if hold := n.admitting.Load(); hold != nil {
					(*hold)()
				}
				return n.verdict.Load().(Verdict)
			},
			Handler: handler, Answers: queue.NewAnswerBudget(nil),
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if tune != nil {
			tune(rl)
		}
		stop, err := rl.Serve(t.Context())
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
		t.Cleanup(func() { _ = stop(context.Background()) })
		n.relay = rl
		return n
	}
	holder = start("holder", h)
	entry = start("entry", http.NotFoundHandler())
	entry.entry = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, err := Read(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
			return
		}
		outcome, why := entry.relay.Forward(r.Context(), w, req, holder.relay.Owner())
		if outcome != Served {
			w.Header().Set("X-Outcome", string(outcome))
			http.Error(w, why, http.StatusBadGateway)
		}
	}))
	t.Cleanup(entry.entry.Close)
	return entry, holder
}

func fast(rl *Relay) {
	rl.clock.heartbeat, rl.clock.idle, rl.clock.openWait, rl.clock.pushWait = 50*time.Millisecond,
		300*time.Millisecond, 200*time.Millisecond, 200*time.Millisecond
}

// silentFabric is a broker that answers nothing: a holder's OPEN is answered
// by calling [Relay.answer] directly, and its pushes go unacknowledged.
type silentFabric struct{}

func (silentFabric) Ask(ctx context.Context, _ string, _ []byte, _ int) ([][]byte, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (silentFabric) Serve(context.Context, string, int, queue.AnswerFunc) (queue.Unsubscribe, error) {
	return func(context.Context) error { return nil }, nil
}

// bubbledHolder is a holder alone, serving on a [silentFabric], for a case run
// in a synctest bubble: everything it starts blocks on a channel or the
// bubble's clock, never on a socket the bubble cannot see idle. Stopped, so its
// exchanges end, before the bubble does. admit is its Admit.
func bubbledHolder(t *testing.T, admit func(*http.Request) Verdict, h http.Handler) *Relay {
	t.Helper()
	rl, err := New(Options{
		Fabric: silentFabric{}, Name: "testrelay", Node: "holder", Owner: "holder:incarnation", Keyring: ring,
		Admit: admit, Handler: h, Answers: queue.NewAnswerBudget(nil),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	stop, err := rl.Serve(t.Context())
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
	return rl
}

// serveAll is an Admit that serves every request.
func serveAll(*http.Request) Verdict { return Serve }

// openOf is an OPEN of exchange for rl, carrying a request any holder rebuilds.
func openOf(rl *Relay, exchange string) openRequest {
	return openRequest{Kind: kindOpen, Owner: rl.owner, Exchange: exchange,
		Request: &Request{Method: http.MethodPost, URI: "/x"}}
}

// sendOn sends rl one request of kind for exchange ([send]), an OPEN being
// [openOf]'s.
func sendOn(ctx context.Context, rl *Relay, kind openKind, exchange string) (openReply, error) {
	q := openOf(rl, exchange)
	if kind != kindOpen {
		q = openRequest{Kind: kind, Owner: rl.owner, Exchange: exchange}
	}
	return send(ctx, rl, q)
}

// send sends rl q, under an id of its own as an entry's every try is, answered
// under ctx: rl's reply, or the error it answered instead. It calls nothing of
// a test's, so a goroutine can send.
func send(ctx context.Context, rl *Relay, q openRequest) (openReply, error) {
	q.ID, q.Deadline = signedask.NewID(), time.Now().Add(time.Minute)
	sealed, err := rl.opens.SealRequest(q)
	if err != nil {
		return openReply{}, fmt.Errorf("SealRequest: %w", err)
	}
	raw, err := rl.answer(ctx, sealed)
	if err != nil {
		return openReply{}, fmt.Errorf("answer: %w", err)
	}
	rep, _, err := rl.opens.OpenReply(raw, q.ID)
	if err != nil {
		return openReply{}, fmt.Errorf("OpenReply: %w", err)
	}
	return rep, nil
}

// openOn sends rl one OPEN of exchange ([sendOn]), and answers rl's reply.
func openOn(t *testing.T, rl *Relay, exchange string) openReply {
	t.Helper()
	rep, err := sendOn(t.Context(), rl, kindOpen, exchange)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	return rep
}

// opened is how one copy of an OPEN was answered.
type opened struct {
	rep openReply
	err error
}

// openCopy sends rl a copy of exchange's OPEN ([openOf], [copyOf]).
func openCopy(ctx context.Context, rl *Relay, exchange string) <-chan opened {
	return copyOf(ctx, rl, openOf(rl, exchange))
}

// copyOf sends rl a copy of the OPEN q from a goroutine of its own, as an entry
// repeating it does, answered under ctx; how it was answered arrives on the
// channel.
func copyOf(ctx context.Context, rl *Relay, q openRequest) <-chan opened {
	got := make(chan opened, 1)
	go func() {
		rep, err := send(ctx, rl, q)
		got <- opened{rep: rep, err: err}
	}()
	return got
}

// heldAdmit is an Admit whose first call waits to be let go and answers first,
// and whose every later call answers another verdict at once: the holder's
// state changed while the first copy of an OPEN was admitted, so a copy
// admitted again is answered differently. admitted counts its calls.
type heldAdmit struct {
	first    Verdict
	release  chan struct{}
	admitted atomic.Int32
	// letGo lets the first call answer. Once, so a case defers it as well,
	// and one that fails early leaves nothing of its bubble blocked.
	letGo func()
}

func newHeldAdmit(first Verdict) *heldAdmit {
	h := &heldAdmit{first: first, release: make(chan struct{})}
	h.letGo = sync.OnceFunc(func() { close(h.release) })
	return h
}

func (h *heldAdmit) admit(*http.Request) Verdict {
	if h.admitted.Add(1) > 1 {
		if h.first == Serve {
			return Refuse
		}
		return Serve
	}
	<-h.release
	return h.first
}

// answeredNow is how a copy of an OPEN has been answered so far: false where it
// is waiting still. A case reads it once its bubble is idle, so "waiting still"
// is a fact rather than a window.
func answeredNow(answered <-chan opened) (opened, bool) {
	select {
	case got := <-answered:
		return got, true
	default:
		return opened{}, false
	}
}

// wantAnswered fails t unless a copy of an OPEN was answered v by the time its
// bubble is idle.
func wantAnswered(t *testing.T, which string, answered <-chan opened, v Verdict) {
	t.Helper()
	synctest.Wait()
	switch got, ok := answeredNow(answered); {
	case !ok:
		t.Errorf("%s is waiting still, want it answered %s", which, v)
	case got.err != nil || got.rep.Verdict != v:
		t.Errorf("%s was answered %q (%v), want %s", which, got.rep.Verdict, got.err, v)
	}
}

// wantUnanswered fails t unless a copy of an OPEN was answered nothing (an
// error) by the time its bubble is idle.
func wantUnanswered(t *testing.T, which string, answered <-chan opened) {
	t.Helper()
	synctest.Wait()
	switch got, ok := answeredNow(answered); {
	case !ok:
		t.Errorf("%s is waiting still, want it answered nothing", which)
	case got.err == nil:
		t.Errorf("%s was answered %s, want nothing", which, got.rep.Verdict)
	}
}

// admissions is how many exchanges rl is admitting.
func (rl *Relay) admissions() int {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	return len(rl.admitting)
}

// pastEveryTimer is a span of a bubble's clock past every timer a holder arms:
// its heartbeat, a push's wait and the idle bound that ends an exchange whose
// pushes go unanswered, twice over.
func pastEveryTimer(rl *Relay) time.Duration {
	return 2 * (rl.clock.idle + rl.clock.heartbeat + rl.clock.pushWait)
}

// manualTime is a relay's time that moves only when a case moves it
// ([manualTime.Advance]): every relay of a fleet on one, so a case about what
// happens within a bound decides when the bound passes, and the runner's
// scheduler decides nothing. A timer fires as its time is reached, never late,
// and a reset or stopped timer delivers nothing it was due before, as a
// [time.Timer] does.
type manualTime struct {
	mu  sync.Mutex
	now time.Time
	// armed is every timer still to fire.
	armed map[*manualTimer]struct{}
}

type manualTimer struct {
	time *manualTime
	c    chan time.Time
	// at is when it fires, and d what it was last set to.
	at time.Time
	d  time.Duration
	// fire, when set, is what it does in place of a send: a WithTimeout's
	// cancel.
	fire func()
}

func newManualTime() *manualTime {
	return &manualTime{now: time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC), armed: map[*manualTimer]struct{}{}}
}

func (m *manualTime) Now() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.now
}

func (m *manualTime) NewTimer(d time.Duration) relayTimer {
	t := &manualTimer{time: m, c: make(chan time.Time, 1)}
	t.Reset(d)
	return t
}

func (m *manualTime) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	t := &manualTimer{time: m, fire: cancel}
	t.Reset(d)
	return ctx, func() {
		t.Stop()
		cancel()
	}
}

func (t *manualTimer) C() <-chan time.Time { return t.c }

func (t *manualTimer) Reset(d time.Duration) {
	m := t.time
	m.mu.Lock()
	t.drainLocked()
	t.at, t.d = m.now.Add(d), d
	m.armed[t] = struct{}{}
	fire := m.dueLocked()
	m.mu.Unlock()
	for _, f := range fire {
		f()
	}
}

func (t *manualTimer) Stop() {
	m := t.time
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.armed, t)
	t.drainLocked()
}

func (t *manualTimer) drainLocked() {
	if t.c == nil {
		return
	}
	select {
	case <-t.c:
	default:
	}
}

// Advance moves the time on by d, firing every timer it reaches.
func (m *manualTime) Advance(d time.Duration) {
	m.mu.Lock()
	m.now = m.now.Add(d)
	fire := m.dueLocked()
	m.mu.Unlock()
	for _, f := range fire {
		f()
	}
}

// dueLocked disarms every timer the time has reached: a channel's is sent here,
// under the lock a Reset and a Stop drain it under, so neither ever leaves one
// due before it; a cancel is answered for the caller to run once it has let
// the lock go.
func (m *manualTime) dueLocked() []func() {
	var fire []func()
	for t := range m.armed {
		if t.at.After(m.now) {
			continue
		}
		delete(m.armed, t)
		if t.fire != nil {
			fire = append(fire, t.fire)
			continue
		}
		select {
		case t.c <- m.now:
		default:
		}
	}
	return fire
}

// set is how many timers of d are armed.
func (m *manualTime) set(d time.Duration) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for t := range m.armed {
		if t.d == d {
			n++
		}
	}
	return n
}

// --- what a client sees ----------------------------------------------------

// A RELAYED REQUEST IS THE HOLDER'S REQUEST: what its handler reads is what
// the client sent, and what the client reads is what the handler wrote — the
// status, the header and the body — so a handler cannot tell a relayed request
// from one handed to it, nor a client a relayed answer from a direct one.
func TestARelayedExchangeIsTheHoldersOwn(t *testing.T) {
	t.Parallel()
	entry, _ := fleet(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Mcp-Session-Id", "s-1")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprintf(w, "%s %s host=%s accept=%s hop=%s body=%s", r.Method, r.URL.RequestURI(), r.Host,
			r.Header.Get("Accept"), r.Header.Get("X-Hop"), body)
	}), nil)

	req, _ := http.NewRequest(http.MethodPost, entry.entry.URL+"/mcp/tok?x=1", strings.NewReader(`{"a":1}`))
	req.Header.Set("Accept", "application/json, text/event-stream")
	// A HEADER THE CONNECTION NAMES describes the client's connection to
	// the entry, and is not the holder's to read.
	req.Header.Set("Connection", "X-Hop")
	req.Header.Set("X-Hop", "this hop only")
	res, err := httpxtest.Pool(t).Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer res.Body.Close()
	got, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d (%s), want 202", res.StatusCode, got)
	}
	if res.Header.Get("Mcp-Session-Id") != "s-1" || res.Header.Get("Content-Type") != "application/json" {
		t.Errorf("header = %v, want the handler's", res.Header)
	}
	want := "POST /mcp/tok?x=1 host=" + strings.TrimPrefix(entry.entry.URL, "http://") +
		` accept=application/json, text/event-stream hop= body={"a":1}`
	if string(got) != want {
		t.Errorf("body = %q\nwant  %q", got, want)
	}
}

// AN EVENT STREAM IS RELAYED AS IT IS WRITTEN, not when it ends: a box's tool
// list changing reaches it on a stream that never ends by itself, so a relay
// that waited for the end would deliver nothing at all.
func TestAStreamReachesTheClientAsItIsWritten(t *testing.T) {
	t.Parallel()
	second := make(chan struct{})
	entry, _ := fleet(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "data: one\n\n")
		http.NewResponseController(w).Flush()
		select {
		case <-second:
		case <-r.Context().Done():
			return
		}
		fmt.Fprint(w, "data: two\n\n")
	}), nil)

	res, err := httpxtest.Pool(t).Get(entry.entry.URL + "/stream")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer res.Body.Close()
	lines := bufio.NewReader(res.Body)
	if line, err := lines.ReadString('\n'); err != nil || line != "data: one\n" {
		t.Fatalf("first event = %q, %v — before the handler wrote the second", line, err)
	}
	close(second)
	rest, _ := io.ReadAll(lines)
	if string(rest) != "\ndata: two\n\n" {
		t.Errorf("rest = %q", rest)
	}
}

// A BODY LARGER THAN A FRAME arrives whole and in order: it is several frames,
// each pushed once the last was taken.
func TestABodyLargerThanAFrameArrivesWhole(t *testing.T) {
	t.Parallel()
	big := bytes.Repeat([]byte("0123456789abcdef"), (2*MaxBody+MaxBody/2)/16)
	entry, _ := fleet(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(big)
	}), nil)
	res, err := httpxtest.Pool(t).Get(entry.entry.URL + "/big")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer res.Body.Close()
	got, _ := io.ReadAll(res.Body)
	if !bytes.Equal(got, big) {
		t.Fatalf("got %d bytes, want the %d the handler wrote", len(got), len(big))
	}
}

// A REQUEST BODY OVER [MaxBody] IS REFUSED BEFORE ANYTHING IS SENT, because a
// message larger than the broker's ceiling would be refused by the broker after
// the asker had committed to it.
func TestARequestOverTheBodyCeilingIsRefusedUnsent(t *testing.T) {
	t.Parallel()
	r := httptest.NewRequest(http.MethodPost, "/x", bytes.NewReader(make([]byte, MaxBody+1)))
	if _, err := Read(r); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("Read = %v, want ErrTooLarge", err)
	}
	r = httptest.NewRequest(http.MethodPost, "/x", bytes.NewReader(make([]byte, MaxBody)))
	if _, err := Read(r); err != nil {
		t.Fatalf("Read at the ceiling = %v, want it carried", err)
	}
}

// --- what the holder decides -----------------------------------------------

// THE HOLDER'S VERDICT IS THE OUTCOME, and nothing is written for any but
// [Serve]: the entry decides what a client is told when the holder says the
// request is not its own, or nobody's.
func TestAHolderThatDoesNotServeWritesNothing(t *testing.T) {
	t.Parallel()
	var ran atomic.Bool
	entry, holder := fleet(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		ran.Store(true)
	}), nil)
	for verdict, want := range map[Verdict]Outcome{Elsewhere: Rerouted, Refuse: Refused} {
		holder.verdict.Store(verdict)
		res, err := httpxtest.Pool(t).Get(entry.entry.URL + "/x")
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		_ = res.Body.Close()
		if got := Outcome(res.Header.Get("X-Outcome")); got != want {
			t.Errorf("verdict %s: outcome %q, want %q", verdict, got, want)
		}
	}
	if ran.Load() {
		t.Error("a request the holder did not serve reached its handler")
	}
}

// A HOLDER THAT RESTARTED IS ANOTHER PROCESS, and answers for nothing its
// predecessor was asked: an OPEN names the incarnation the entry's routing
// found, and any other is told to route again.
func TestAnOpenForAnotherIncarnationIsRerouted(t *testing.T) {
	t.Parallel()
	var ran atomic.Bool
	entry, _ := fleet(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { ran.Store(true) }), nil)
	req, _ := Read(httptest.NewRequest(http.MethodGet, "/x", nil))
	w := httptest.NewRecorder()
	outcome, _ := entry.relay.Forward(t.Context(), w, req, "holder:an-earlier-incarnation")
	if outcome != Rerouted {
		t.Errorf("outcome = %q, want rerouted", outcome)
	}
	if ran.Load() {
		t.Error("a predecessor's request ran on its successor")
	}
}

// AN OPEN REPEATED AFTER A LOST REPLY RUNS NOTHING TWICE: the entry cannot
// tell an exchange that started from one that did not, so it opens again under
// the same id, and the holder starts each id once.
//
// IN A BUBBLE ([bubbledHolder]), so both halves are facts: the holder decides
// and starts an exchange inside its answer to the OPEN, so once the third reply
// is back every start is decided and its handler's goroutine exists, and
// synctest.Wait returns only once each has run to its release. Past every timer
// the relay arms, a start a clock delayed would have run as well.
//
// Mutation: drop the holder's per-id dedup (Relay.arrive admits each copy as
// the first): every open starts the request, and the handler runs thrice: red.
func TestARepeatedOpenRunsTheRequestOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var runs atomic.Int32
		release := make(chan struct{})
		defer close(release)
		rl := bubbledHolder(t, serveAll, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			runs.Add(1)
			<-release
		}))
		for range 3 {
			if rep := openOn(t, rl, "EXCHANGE"); rep.Verdict != Serve {
				t.Fatalf("verdict = %s, want serve", rep.Verdict)
			}
		}
		synctest.Wait()
		if n := runs.Load(); n != 1 {
			t.Fatalf("the handler ran %d times for one exchange, want 1", n)
		}
		time.Sleep(pastEveryTimer(rl))
		synctest.Wait()
		if n := runs.Load(); n != 1 {
			t.Errorf("past every timer the handler had run %d times for one exchange, want 1", n)
		}
	})
}

// A REPEATED OPEN IS ANSWERED AS THE FIRST WAS, NOT ADMITTED AGAIN: an exchange
// the holder turned away is turned away the same, whatever the holder would
// answer now, and runs nothing; and Admit, which may do more than answer (log
// why it refused, say), is asked once.
//
// IN A BUBBLE, as the repeated open is: whatever an answer started has run by
// the Wait.
//
// Mutation: forget an exchange admission turned away (Relay.settle ends only a
// served one), and each repeat is admitted again and served: red.
func TestARepeatedOpenIsAnsweredAsTheFirstWas(t *testing.T) {
	t.Parallel()
	for _, first := range []Verdict{Refuse, Elsewhere} {
		t.Run(string(first), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var admitted atomic.Int32
				var ran atomic.Bool
				rl := bubbledHolder(t, func(*http.Request) Verdict {
					if admitted.Add(1) == 1 {
						return first
					}
					return Serve
				}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { ran.Store(true) }))
				for try := range openTries {
					if rep := openOn(t, rl, "EXCHANGE"); rep.Verdict != first {
						t.Errorf("open %d was answered %s, want %s, as the first was", try+1, rep.Verdict, first)
					}
				}
				synctest.Wait()
				if n := admitted.Load(); n != 1 {
					t.Errorf("one exchange was admitted %d times, want once", n)
				}
				if ran.Load() {
					t.Error("an exchange the holder turned away ran on a repeated open")
				}
			})
		})
	}
}

// A COPY OF AN OPEN STILL BEING ADMITTED SHARES THE ADMISSION: its entry sent
// it because no reply came within openWait, which a slow Admit causes as surely
// as a lost reply, and it is answered with the first copy's verdict, never
// admitted itself. So Admit, which may do more than answer, runs once, the
// holder's state changing meanwhile ([heldAdmit]) changes no answer, and a
// served exchange runs once.
//
// IN A BUBBLE: once it is idle the copy has gone as far as it goes while the
// first copy's Admit is held, so "not answered before the first" is a fact.
//
// Mutation: let every copy admit on its own (Relay.arrive makes each the
// first): the copy is answered at once, the other verdict, Admit twice: red.
func TestACopyOfAnOpenBeingAdmittedSharesTheAdmission(t *testing.T) {
	t.Parallel()
	for _, first := range []Verdict{Serve, Refuse, Elsewhere} {
		t.Run(string(first), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				admit := newHeldAdmit(first)
				defer admit.letGo()
				var runs atomic.Int32
				rl := bubbledHolder(t, admit.admit, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
					runs.Add(1)
				}))
				firstCopy := openCopy(t.Context(), rl, "EXCHANGE")
				synctest.Wait()
				if n := admit.admitted.Load(); n != 1 {
					t.Fatalf("Admit was asked %d times before the first copy was let go, want once", n)
				}
				later := openCopy(t.Context(), rl, "EXCHANGE")
				synctest.Wait()
				if got, ok := answeredNow(later); ok {
					t.Fatalf("a copy of an open still being admitted was answered %q (%v) before the first copy",
						got.rep.Verdict, got.err)
				}
				admit.letGo()
				wantAnswered(t, "the first copy", firstCopy, first)
				wantAnswered(t, "the later copy", later, first)
				if n := admit.admitted.Load(); n != 1 {
					t.Errorf("one exchange was admitted %d times, want once", n)
				}
				want := int32(0)
				if first == Serve {
					want = 1
				}
				if n := runs.Load(); n != want {
					t.Errorf("the handler ran %d times, want %d", n, want)
				}
				if n := rl.admissions(); n != 0 {
					t.Errorf("%d admissions are kept once the exchange is settled, want none", n)
				}
			})
		})
	}
}

// A COPY THAT STOPS WAITING LEAVES THE ADMISSION TO THE FIRST: a copy waits for
// the first copy's verdict no longer than its own answer may last, and is then
// answered nothing, as an answer whose context ended is; the first copy, and a
// copy after it, are answered the first's verdict, and Admit runs once.
//
// IN A BUBBLE, as a copy of an open being admitted is.
//
// Mutation: wait for the first copy's verdict whatever the copy's context
// (Relay.verdictOf's wait not derived from ctx): the copy is waiting still once
// its answer has ended: red.
func TestACopyThatStopsWaitingLeavesTheAdmissionToTheFirst(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		admit := newHeldAdmit(Refuse)
		defer admit.letGo()
		var ran atomic.Bool
		rl := bubbledHolder(t, admit.admit, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			ran.Store(true)
		}))
		firstCopy := openCopy(t.Context(), rl, "EXCHANGE")
		synctest.Wait()
		ctx, leave := context.WithCancel(t.Context())
		waiting := openCopy(ctx, rl, "EXCHANGE")
		synctest.Wait()
		leave()
		synctest.Wait()
		switch got, ok := answeredNow(waiting); {
		case !ok:
			t.Error("a copy whose answer ended while it waited is waiting still")
		case !errors.Is(got.err, context.Canceled):
			t.Errorf("a copy whose answer ended while it waited was answered %q (%v), want nothing, for that end",
				got.rep.Verdict, got.err)
		}
		admit.letGo()
		wantAnswered(t, "the first copy", firstCopy, Refuse)
		wantAnswered(t, "a copy after the first", openCopy(t.Context(), rl, "EXCHANGE"), Refuse)
		if n := admit.admitted.Load(); n != 1 {
			t.Errorf("one exchange was admitted %d times, want once", n)
		}
		if ran.Load() {
			t.Error("an exchange the holder turned away ran")
		}
	})
}

// A COPY WAITS NO LONGER THAN ITS ENTRY READS THE REPLY: until its answer is
// due, [openWait] after it began, never sooner, as its entry reads for openWait
// from sending it; then it is answered nothing, rather than holding its answer
// slot and its weight of the node's budget for nobody while the first copy's
// Admit runs on. The first copy, and a copy after it, are answered the first's
// verdict, admitted once.
//
// IN A BUBBLE: its clock moves only once every goroutine waits, so the copy is
// waiting still a moment before it is due, and answered nothing once it is.
//
// Mutation: bound the copy's wait by its answer alone (Relay.verdictOf's wait
// without its due): the copy is waiting still once it is due: red.
func TestACopyWaitsNoLongerThanItsEntryReadsTheReply(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		admit := newHeldAdmit(Refuse)
		defer admit.letGo()
		rl := bubbledHolder(t, admit.admit, http.NotFoundHandler())
		firstCopy := openCopy(t.Context(), rl, "EXCHANGE")
		synctest.Wait()
		waiting := openCopy(t.Context(), rl, "EXCHANGE")
		synctest.Wait()
		time.Sleep(rl.clock.openWait - time.Nanosecond)
		synctest.Wait()
		if got, ok := answeredNow(waiting); ok {
			t.Fatalf("a copy was answered %q (%v) while its entry still read the reply", got.rep.Verdict, got.err)
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		switch got, ok := answeredNow(waiting); {
		case !ok:
			t.Error("a copy is waiting still once its entry has stopped reading the reply")
		case !errors.Is(got.err, context.DeadlineExceeded):
			t.Errorf("a copy whose entry stopped reading was answered %q (%v), want nothing, as it is due",
				got.rep.Verdict, got.err)
		}
		if got, ok := answeredNow(firstCopy); ok {
			t.Fatalf("the first copy was answered %q (%v) while its Admit was held", got.rep.Verdict, got.err)
		}
		admit.letGo()
		wantAnswered(t, "the first copy", firstCopy, Refuse)
		wantAnswered(t, "a copy after the first", openCopy(t.Context(), rl, "EXCHANGE"), Refuse)
		if n := admit.admitted.Load(); n != 1 {
			t.Errorf("one exchange was admitted %d times, want once", n)
		}
	})
}

// A CLOSE THAT OVERTAKES AN OPEN BEING ADMITTED KEEPS ITS REQUEST FROM RUNNING,
// AND CHANGES NO COPY'S ANSWER: the CLOSE is answered at once, a served verdict
// starts nothing, and the first copy, a copy arriving after the CLOSE while the
// first is still being admitted, and one after that are all answered the first
// copy's verdict, admitted once. IN A BUBBLE, as a copy being admitted is.
//
// Mutations: start a served exchange its CLOSE overtook (Relay.settle ignores
// closed): the handler runs, red. End an exchange closed while it is admitted,
// as one never opened is (Relay.cancel ignores admitting): the copy after the
// CLOSE is answered serve though the first was refused, and a served one runs.
func TestACloseDuringAnAdmissionRunsNothingAndChangesNoAnswer(t *testing.T) {
	t.Parallel()
	for _, first := range []Verdict{Serve, Refuse} {
		t.Run(string(first), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				admit := newHeldAdmit(first)
				defer admit.letGo()
				var ran atomic.Bool
				rl := bubbledHolder(t, admit.admit, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
					ran.Store(true)
				}))
				firstCopy := openCopy(t.Context(), rl, "EXCHANGE")
				synctest.Wait()
				closed := make(chan error, 1)
				go func() {
					_, err := sendOn(t.Context(), rl, kindClose, "EXCHANGE")
					closed <- err
				}()
				synctest.Wait()
				select {
				case err := <-closed:
					if err != nil {
						t.Fatalf("close: %v", err)
					}
				default:
					t.Fatal("a CLOSE waited for the admission of the OPEN it overtook")
				}
				later := openCopy(t.Context(), rl, "EXCHANGE")
				synctest.Wait()
				if got, ok := answeredNow(later); ok {
					t.Fatalf("a copy after the CLOSE was answered %q (%v) before the first copy",
						got.rep.Verdict, got.err)
				}
				admit.letGo()
				wantAnswered(t, "the first copy", firstCopy, first)
				wantAnswered(t, "the copy after the close", later, first)
				wantAnswered(t, "a copy after the admission", openCopy(t.Context(), rl, "EXCHANGE"), first)
				if n := admit.admitted.Load(); n != 1 {
					t.Errorf("one exchange was admitted %d times, want once", n)
				}
				if ran.Load() {
					t.Error("an exchange whose CLOSE overtook its OPEN ran")
				}
			})
		})
	}
}

// AN ADMIT THAT PANICS LEAVES NO COPY WAITING: the first copy's answer panics,
// which the broker's answerer recovers as no answer, and a copy waiting on its
// admission is answered nothing too, rather than waiting out its own answer;
// so is a copy after it, without Admit asked again; and no admission is kept.
//
// IN A BUBBLE, as a copy of an open being admitted is.
//
// Mutation: settle the admission only once Admit returns (Relay.decide settles
// after Admit, not in its deferred call): the waiting copy, and a copy after
// it, are waiting still: red.
func TestAnAdmitThatPanicsLeavesNoCopyWaiting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var admitted atomic.Int32
		release := make(chan struct{})
		letGo := sync.OnceFunc(func() { close(release) })
		defer letGo()
		rl := bubbledHolder(t, func(*http.Request) Verdict {
			if admitted.Add(1) > 1 {
				return Serve
			}
			<-release
			panic("an Admit that fails")
		}, http.NotFoundHandler())
		panicked := make(chan any, 1)
		go func() {
			defer func() { panicked <- recover() }()
			_, _ = sendOn(t.Context(), rl, kindOpen, "EXCHANGE")
		}()
		synctest.Wait()
		waiting := openCopy(t.Context(), rl, "EXCHANGE")
		synctest.Wait()
		letGo()
		if r := <-panicked; r == nil {
			t.Fatal("the first copy's Admit panicked and its answer returned")
		}
		wantUnanswered(t, "a copy waiting on an Admit that panicked", waiting)
		wantUnanswered(t, "a copy after an Admit that panicked", openCopy(t.Context(), rl, "EXCHANGE"))
		if n := admitted.Load(); n != 1 {
			t.Errorf("one exchange was admitted %d times, want once", n)
		}
		if n := rl.admissions(); n != 0 {
			t.Errorf("%d admissions are kept after an Admit that panicked, want none", n)
		}
	})
}

// AN OPEN THAT CANNOT BE REBUILT LEAVES NO COPY WAITING: its first copy is
// answered nothing, and so is a later copy, at once, rather than waiting on an
// admission nobody will finish; Admit is never asked, and no admission is kept.
//
// IN A BUBBLE, as a copy of an open being admitted is.
//
// Mutation: leave the admission unsettled where the request cannot be rebuilt
// (Relay.decide returns without settling it): the later copy is waiting still,
// and the admission is kept: red.
func TestAnOpenThatCannotBeRebuiltLeavesNoCopyWaiting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var admitted atomic.Int32
		rl := bubbledHolder(t, func(*http.Request) Verdict {
			admitted.Add(1)
			return Serve
		}, http.NotFoundHandler())
		unbuilt := openOf(rl, "EXCHANGE")
		unbuilt.Request.Method = "NOT A METHOD"
		wantUnanswered(t, "an open that cannot be rebuilt", copyOf(t.Context(), rl, unbuilt))
		wantUnanswered(t, "a later copy of it", copyOf(t.Context(), rl, unbuilt))
		if n := admitted.Load(); n != 0 {
			t.Errorf("Admit was asked %d times for a request nobody could rebuild, want never", n)
		}
		if n := rl.admissions(); n != 0 {
			t.Errorf("%d admissions are kept after an open that cannot be rebuilt, want none", n)
		}
	})
}

// AN EXCHANGE THAT WILL NOT RUN LETS ITS REQUEST GO by the time its OPEN is
// answered (turned away, closed while it was admitted, or its Admit panicked):
// the request's context, a child of the relay's, is cancelled rather than kept
// until the relay stops; one that runs keeps it while it runs.
//
// IN A BUBBLE, as a copy of an open being admitted is.
//
// Mutation: start nothing without letting its request go (Relay.decide's
// deferred call without cancel): every request but the served one is live
// still: red.
func TestAnExchangeThatWillNotRunLetsItsRequestGo(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		// verdict is what Admit answers once it is let go; none, it panics.
		verdict Verdict
		// closed has a CLOSE overtake the OPEN while it is admitted.
		closed bool
	}{
		{name: "turned away", verdict: Refuse},
		{name: "sent elsewhere", verdict: Elsewhere},
		{name: "closed while admitted", verdict: Serve, closed: true},
		{name: "admit panicked"},
		{name: "served", verdict: Serve},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var asked atomic.Pointer[http.Request]
				release := make(chan struct{})
				letGo := sync.OnceFunc(func() { close(release) })
				defer letGo()
				rl := bubbledHolder(t, func(r *http.Request) Verdict {
					asked.Store(r)
					<-release
					if c.verdict == "" {
						panic("an Admit that fails")
					}
					return c.verdict
				}, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
				ctx := t.Context()
				answered := make(chan struct{})
				go func() {
					defer close(answered)
					defer func() { _ = recover() }()
					_, _ = sendOn(ctx, rl, kindOpen, "EXCHANGE")
				}()
				synctest.Wait()
				if c.closed {
					if _, err := sendOn(ctx, rl, kindClose, "EXCHANGE"); err != nil {
						t.Fatalf("close: %v", err)
					}
				}
				letGo()
				<-answered
				synctest.Wait()
				r := asked.Load()
				if r == nil {
					t.Fatal("Admit was never asked")
				}
				runs := c.verdict == Serve && !c.closed
				switch err := r.Context().Err(); {
				case runs && err != nil:
					t.Errorf("the request of an exchange that runs was let go: %v", err)
				case !runs && !errors.Is(err, context.Canceled):
					t.Errorf("an exchange that will not run keeps its request: its context is %v, want cancelled", err)
				}
			})
		})
	}
}

// WHAT A HOLDER REMEMBERS OF FINISHED EXCHANGES IS BOUNDED: an exchange turned
// away at admission, one closed before it was opened and one served and then
// closed are each remembered for [Idle] from when the holder finished with it,
// past the last moment a repeat of its OPEN can arrive, and forgotten once
// older when the holder next finishes with an exchange, whichever of those
// three ways, so it remembers an idle bound's exchanges, never a whole life's.
// IN A BUBBLE, the relay on its clock: each is remembered at the bound and
// forgotten an instant past it.
//
// Mutations: forget nothing (Relay.forgetLocked a no-op), or record one way's
// end without forgetting (Relay.settle, cancel or finish writing ended itself):
// that way's case remembers past the bound: red. Forget at the bound: red.
func TestAFinishedExchangeIsForgottenPastTheIdleBound(t *testing.T) {
	t.Parallel()
	// The holder serves an OPEN on /serve, and turns any other away.
	admit := func(r *http.Request) Verdict {
		if r.URL.Path == "/serve" {
			return Serve
		}
		return Refuse
	}
	turnAway := func(t *testing.T, rl *Relay, exchange string) {
		t.Helper()
		if rep := openOn(t, rl, exchange); rep.Verdict != Refuse {
			t.Fatalf("the exchange %s to turn away was answered %s", exchange, rep.Verdict)
		}
	}
	serve := func(t *testing.T, rl *Relay, exchange string) {
		t.Helper()
		q := openOf(rl, exchange)
		q.Request.URI = "/serve"
		if rep, err := send(t.Context(), rl, q); err != nil || rep.Verdict != Serve {
			t.Fatalf("the exchange %s to serve was answered %q (%v)", exchange, rep.Verdict, err)
		}
	}
	// closeIt closes an exchange, and waits for what that ends: a served
	// exchange ends on its own goroutine.
	closeIt := func(t *testing.T, rl *Relay, exchange string) {
		t.Helper()
		if _, err := sendOn(t.Context(), rl, kindClose, exchange); err != nil {
			t.Fatalf("close %s: %v", exchange, err)
		}
		synctest.Wait()
	}
	for _, next := range []struct {
		way string
		// open, where set, opens each next exchange before the bound, and
		// finish finishes with it at its instant.
		open, finish func(t *testing.T, rl *Relay, exchange string)
	}{
		{way: "turned away", finish: turnAway},
		{way: "closed before it was opened", finish: closeIt},
		{way: "served and then closed", open: serve, finish: closeIt},
	} {
		t.Run("next "+next.way, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rl := bubbledHolder(t, admit, http.NotFoundHandler())
				turnAway(t, rl, "REFUSED")
				serve(t, rl, "SERVED")
				closeIt(t, rl, "SERVED")
				closeIt(t, rl, "CLOSED")
				if next.open != nil {
					next.open(t, rl, "AT")
					next.open(t, rl, "PAST")
				}
				finished := []string{"REFUSED", "CLOSED", "SERVED"}
				wantRemembered(t, rl, "once each was finished with", finished, true)
				for _, step := range []struct {
					by             time.Duration
					exchange, when string
					remembered     bool
				}{
					{by: rl.clock.idle, exchange: "AT", when: "at the idle bound", remembered: true},
					{by: time.Nanosecond, exchange: "PAST", when: "an instant past the idle bound"},
				} {
					time.Sleep(step.by)
					next.finish(t, rl, step.exchange)
					wantRemembered(t, rl, step.when, finished, step.remembered)
				}
			})
		})
	}
}

// wantRemembered fails t unless rl remembers every exchange of ids as one it
// finished with, or, where remembered is false, none of them.
func wantRemembered(t *testing.T, rl *Relay, when string, ids []string, remembered bool) {
	t.Helper()
	rl.mu.Lock()
	defer rl.mu.Unlock()
	for _, id := range ids {
		if _, ok := rl.ended[id]; ok != remembered {
			t.Errorf("%s the holder remembers %s: %t, want %t", when, id, ok, remembered)
		}
	}
}

// AN UNSIGNED OPEN RUNS NOTHING: the broker authenticates nobody, and an open
// is an instruction to run a request as whoever its credential names.
//
// IN A BUBBLE, as the repeated open is: whatever the answer started has run by
// the Wait, and past every timer the relay arms.
func TestAnOpenTheFleetDidNotSignRunsNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var ran atomic.Bool
		rl := bubbledHolder(t, serveAll, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { ran.Store(true) }))
		other, err := signedask.New[openRequest, openReply]("testrelay.open", recordseal.OneKey("k", "another-fleet"))
		if err != nil {
			t.Fatalf("signedask.New: %v", err)
		}
		sealed, err := other.SealRequest(openRequest{
			ID: signedask.NewID(), Deadline: time.Now().Add(time.Minute), Kind: kindOpen,
			Owner: rl.owner, Exchange: "X", Request: &Request{Method: http.MethodGet, URI: "/x"},
		})
		if err != nil {
			t.Fatalf("SealRequest: %v", err)
		}
		if _, err := rl.answer(t.Context(), sealed); err == nil {
			t.Error("an open another keyring signed was answered")
		}
		synctest.Wait()
		time.Sleep(pastEveryTimer(rl))
		synctest.Wait()
		if ran.Load() {
			t.Error("an open another keyring signed ran")
		}
	})
}

// A HANDLER THAT PANICS BEFORE IT ANSWERED is answered 500, as a server would
// answer it, and the holder stays up.
func TestAHandlerThatPanicsIsAnswered500(t *testing.T) {
	t.Parallel()
	entry, _ := fleet(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }), nil)
	res, err := httpxtest.Pool(t).Get(entry.entry.URL + "/x")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", res.StatusCode)
	}
}

// --- when one side goes away -----------------------------------------------

// A CLIENT THAT HANGS UP CANCELS THE HOLDER'S REQUEST, at once rather than at
// the holder's idle bound: an event stream a box closed must not stay open on
// the holder for the rest of the run.
func TestAClientThatHangsUpCancelsTheHoldersRequest(t *testing.T) {
	t.Parallel()
	cancelled := make(chan struct{})
	started := make(chan struct{})
	entry, _ := fleet(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		http.NewResponseController(w).Flush()
		close(started)
		<-r.Context().Done()
		close(cancelled)
	}), nil)
	ctx, hangUp := context.WithCancel(t.Context())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, entry.entry.URL+"/stream", nil)
	go func() {
		res, err := httpxtest.Pool(t).Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()
		}
	}()
	<-started
	hangUp()
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("the holder's request outlived its client")
	}
}

// A CLIENT THAT HANGS UP BEFORE ITS OPEN IS ANSWERED never has its request
// run: the entry gives the exchange up while the holder is still admitting
// it, and the CLOSE it sends all the same keeps the holder from starting it,
// rather than leaving a request nobody reads to run until the idle bound.
func TestAClientThatHangsUpBeforeItsOpenIsAnsweredRunsNothing(t *testing.T) {
	t.Parallel()
	var ran atomic.Bool
	entry, holder := fleet(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ran.Store(true)
		<-r.Context().Done()
	}), nil)
	admitting, forwarded := make(chan struct{}), make(chan struct{})
	hold := func() {
		close(admitting)
		<-forwarded
	}
	holder.admitting.Store(&hold)
	client := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(forwarded)
		req, err := Read(r)
		if err != nil {
			t.Errorf("Read: %v", err)
			return
		}
		if outcome, _ := entry.relay.Forward(r.Context(), w, req, holder.relay.Owner()); outcome != Unanswered {
			t.Errorf("an exchange whose client left during its open was %s; want %s", outcome, Unanswered)
		}
	}))
	t.Cleanup(client.Close)
	ctx, hangUp := context.WithCancel(t.Context())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, client.URL+"/stream", nil)
	go func() {
		if res, err := httpxtest.Pool(t).Do(req); err == nil {
			_ = res.Body.Close()
		}
	}()
	<-admitting
	hangUp()
	<-forwarded
	// The holder answers the entry's CLOSE and then, let go, the OPEN.
	deadline := time.Now().Add(5 * time.Second)
	for holder.answered.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("the holder answered %d requests; want the CLOSE and the OPEN", holder.answered.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !holder.relay.answering(0) {
		t.Error("the holder is answering an exchange its entry gave up before it started")
	}
	if ran.Load() {
		t.Error("the holder ran a request whose client had gone before it started")
	}
}

// AN IDLE STREAM IS KEPT ALIVE BY ITS HEARTBEATS: a stream with nothing to say
// for several idle bounds is still open, because the holder's empty frames are
// what the entry counts as the holder being there.
//
// ON A TIME THE CASE MOVES ([manualTime]), a heartbeat at a time, each once the
// holder waits for its next beat with no frame in flight: every beat is pushed
// and acknowledged before the idle bound can pass, whatever the runner's load.
// A wall clock would race the scheduler.
//
// Mutations: reset the entry's idle bound only on a frame that carries
// something (inbound.pump), or push no empty frame (Relay.push) — the bound
// passes, the stream is cut, red.
func TestAnIdleStreamOutlivesItsIdleBound(t *testing.T) {
	t.Parallel()
	clock := newManualTime()
	release := make(chan struct{})
	entry, holder := fleet(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		http.NewResponseController(w).Flush()
		select {
		case <-release:
			fmt.Fprint(w, "late")
		case <-r.Context().Done():
		}
	}), func(rl *Relay) {
		fast(rl)
		rl.time = clock
	})
	res, err := httpxtest.Pool(t).Get(entry.entry.URL + "/stream")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer res.Body.Close()
	// open is whether the holder still answers the stream: once either side
	// gives it up nothing moves the time on, and the read below says how it
	// ended.
	open := func() bool {
		holder.relay.mu.Lock()
		defer holder.relay.mu.Unlock()
		return len(holder.relay.served) == 1
	}
	c := entry.relay.clock
	moved := time.Duration(0)
	for ; moved <= 4*c.idle && open(); moved += c.heartbeat {
		// PARKED: the holder's beat armed, and no round trip's — a hang
		// guard on the wall clock, never a measurement.
		deadline := time.Now().Add(30 * time.Second)
		for open() && (clock.set(c.heartbeat) != 1 || clock.set(c.pushWait) != 0 || clock.set(c.openWait) != 0) {
			if time.Now().After(deadline) {
				t.Fatalf("after %s the holder never waited for its next heartbeat with nothing in flight", moved)
			}
			time.Sleep(time.Millisecond)
		}
		clock.Advance(c.heartbeat)
	}
	close(release)
	got, err := io.ReadAll(res.Body)
	if err != nil || string(got) != "late" {
		t.Errorf("after %s idle the stream read %q, %v; want it still open", moved, got, err)
	}
}

// A HOLDER THAT STOPS ANSWERING CUTS THE RESPONSE, and the client sees a cut
// one rather than a stream that ended cleanly: its node went down, and nothing
// it had begun to say is complete.
func TestAHolderThatStopsAnsweringCutsTheResponse(t *testing.T) {
	t.Parallel()
	entry, holder := fleet(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "partial")
		http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}), fast)
	res, err := httpxtest.Pool(t).Get(entry.entry.URL + "/stream")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer res.Body.Close()
	buf := make([]byte, len("partial"))
	if _, err := io.ReadFull(res.Body, buf); err != nil {
		t.Fatalf("read the first frame: %v", err)
	}
	// THE HOLDER GOES SILENT: its pushes stop reaching the entry.
	holder.mute.Store(true)
	if _, err := io.ReadAll(res.Body); err == nil {
		t.Error("a response whose holder went silent ended as though it were complete")
	}
}

// A HOLDER NOTHING ANSWERS FOR IS UNANSWERED, after its open is repeated, and
// nothing is written — the entry is free to find the seat's holder again.
func TestAnUnservedHolderIsUnanswered(t *testing.T) {
	t.Parallel()
	entry, _ := fleet(t, http.NotFoundHandler(), fast)
	req, _ := Read(httptest.NewRequest(http.MethodGet, "/x", nil))
	w := httptest.NewRecorder()
	outcome, why := entry.relay.Forward(t.Context(), w, req, "nobody:incarnation")
	if outcome != Unanswered || why == "" {
		t.Errorf("outcome = %q (%q), want unanswered with a reason", outcome, why)
	}
	if w.Code != http.StatusOK || w.Body.Len() != 0 || len(w.Header()) != 0 {
		t.Errorf("an unanswered relay wrote %d %v %q", w.Code, w.Header(), w.Body.String())
	}
}

// A FRAME PUSHED AGAIN IS WRITTEN ONCE: its first copy's acknowledgement was
// lost or late, and a second copy of the same bytes in the client's stream
// would be a corrupt event, not a repeated one.
func TestAFramePushedAgainIsWrittenOnce(t *testing.T) {
	t.Parallel()
	entry, _ := fleet(t, http.NotFoundHandler(), nil)
	rl := entry.relay
	in := &inbound{rl: rl, id: "EX", frames: make(chan delivery), stopped: make(chan struct{}),
		guard: signedask.NewGuard()}
	var written bytes.Buffer
	go func() {
		for d := range in.frames {
			written.Write(d.f.Body)
			d.done <- true
		}
	}()
	defer close(in.frames)
	push := func(seq int, body string) frameReply {
		id := signedask.NewID()
		sealed, err := rl.frames.SealRequest(frameRequest{ID: id, Deadline: time.Now().Add(time.Minute),
			Exchange: "EX", Seq: seq, Body: []byte(body)})
		if err != nil {
			t.Fatalf("SealRequest: %v", err)
		}
		raw, err := in.answer(t.Context(), sealed)
		if err != nil {
			t.Fatalf("answer: %v", err)
		}
		ack, _, err := rl.frames.OpenReply(raw, id)
		if err != nil {
			t.Fatalf("OpenReply: %v", err)
		}
		return ack
	}
	for _, f := range []struct {
		seq  int
		body string
	}{{1, "one "}, {1, "one "}, {2, "two"}, {2, "two"}, {1, "one "}} {
		if ack := push(f.seq, f.body); ack.Seq != f.seq || ack.Closed {
			t.Fatalf("frame %d acknowledged as %+v", f.seq, ack)
		}
	}
	if got := written.String(); got != "one two" {
		t.Errorf("the client read %q, want each frame once", got)
	}
}

// THE HOLDER'S HANDLER WAITS once a frame's worth of body is unsent, so a
// large answer leaves the holder only as fast as its client takes it.
//
// IN A BUBBLE: the write is still waiting once the bubble is idle, and past an
// hour of its clock, rather than after a window of the runner's; and a write
// that never returns once its frame is sent is the bubble's deadlock, red.
func TestAHandlerWaitsOnceAFramesWorthIsUnsent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := newWriter(t.Context())
		wrote := make(chan int, 1)
		go func() {
			n, _ := w.Write(make([]byte, MaxBody+1))
			wrote <- n
		}()
		synctest.Wait()
		time.Sleep(time.Hour)
		synctest.Wait()
		select {
		case n := <-wrote:
			t.Fatalf("a write past a frame's worth returned (%d bytes) with nothing sent", n)
		default:
		}
		f, ok := w.next(t.Context(), wallTime{}, time.Minute, true)
		if !ok || len(f.Body) != MaxBody || f.Status != http.StatusOK {
			t.Fatalf("next = %d bytes, status %d, %v; want a full frame", len(f.Body), f.Status, ok)
		}
		w.sent(len(f.Body))
		if n := <-wrote; n != MaxBody+1 {
			t.Errorf("the write returned %d, want %d", n, MaxBody+1)
		}
	})
}

// answering reports whether the relay is answering exactly n exchanges and
// has ended at least one, which a case reads once an OPEN it held has been
// let go.
func (rl *Relay) answering(n int) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	return len(rl.served) == n && len(rl.ended) > 0
}
