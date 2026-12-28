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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
)

// twoClocks is how far two nodes' clocks may stand apart while neither raises
// clock_skew, each objstore.AssumedClockSkew off the fleet's: the allowance a
// channel must give them, held here apart from the channel's own constant.
const twoClocks = 2 * objstore.AssumedClockSkew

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
			Held:   signedasktest.Uncounted,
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
		outcome, why := entry.relay.Forward(r.Context(), w, req, holder.relay.Owner(), nil)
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
	return bubbledOn(t, silentFabric{}, admit, h, nil)
}

// bubbledOn is [bubbledHolder] on fabric, which blocks on nothing the bubble
// cannot see either; tune, when set, is handed the relay before it serves, as
// [fleet]'s is.
func bubbledOn(t *testing.T, fabric Fabric, admit func(*http.Request) Verdict, h http.Handler,
	tune func(*Relay)) *Relay {
	t.Helper()
	rl, err := New(Options{
		Held:   signedasktest.Uncounted,
		Fabric: fabric, Name: "testrelay", Node: "holder", Owner: "holder:incarnation", Keyring: ring,
		Admit: admit, Handler: h, Answers: queue.NewAnswerBudget(nil),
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
	t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
	return rl
}

// serveAll is an Admit that serves every request.
func serveAll(*http.Request) Verdict { return Serve }

// ownedBy is a tune that has a holder answer as the incarnation owner, as a
// process booted anew does.
func ownedBy(owner string) func(*Relay) {
	return func(rl *Relay) { rl.owner = owner }
}

// pushedEntry is a broker for a case in a bubble, on which one exchange's entry
// answers what the holder pushes as the case sets it ([entryState]), and which
// keeps every push: when, on the bubble's clock, the relay's own, and of which
// frame. An OPEN and a CLOSE are answered by calling [Relay.answer] directly,
// as on a [silentFabric].
type pushedEntry struct {
	silentFabric
	frames *signedask.Channel[frameRequest, frameReply]
	guard  *signedask.Guard

	mu     sync.Mutex
	state  entryState
	pushes []pushed
}

// entryState is how an entry answers a push.
type entryState string

const (
	// reading acknowledges each frame at once: its client takes it.
	reading entryState = "reading"
	// slow acknowledges nothing, each push's ask ending empty at its bound:
	// the entry acknowledges a frame once its client has taken it, and its
	// client has not yet.
	slow entryState = "slow"
	// gone answers nothing, at once, as both queue backends answer an ask to
	// a subject nobody serves: the entry withdrew its subject, its CLOSE lost.
	gone entryState = "gone"
	// refused has the broker refuse each push at once, as both backends
	// refuse an ask to a broker their node cannot reach.
	refused entryState = "refused"
	// foreign answers each push at once with a reply that does not open as
	// its acknowledgement: one the fleet signed for another request.
	foreign entryState = "foreign"
	// misnumbered answers each push at once with an acknowledgement of
	// another frame.
	misnumbered entryState = "misnumbered"
)

// atOnce reports whether an entry answering s answers each push at once, and
// acknowledges none.
func (s entryState) atOnce() bool {
	return s == gone || s == refused || s == foreign || s == misnumbered
}

// pushed is one push of the holder's: when, of which frame, and how its entry
// answered pushes then.
type pushed struct {
	at    time.Time
	seq   int
	state entryState
}

func newPushedEntry(t *testing.T) *pushedEntry {
	t.Helper()
	frames, err := signedask.New[frameRequest, frameReply]("testrelay.frame", ring, frameClockAllowance)
	if err != nil {
		t.Fatalf("signedask.New: %v", err)
	}
	return &pushedEntry{frames: frames, guard: frames.Guard(signedasktest.Uncounted), state: reading}
}

// answering has the entry answer every push from now on as s has it.
func (e *pushedEntry) answering(s entryState) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.state = s
}

// seen is every push so far, in the order they were made.
func (e *pushedEntry) seen() []pushed {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.pushes)
}

// Ask answers one push as the entry's state has it. Where it answers at once
// ([entryState.atOnce]), a push at the very instant of the one before it waits
// for its bound: a holder that pushes again at once then reads red, rather than
// spinning where the bubble's clock cannot move.
func (e *pushedEntry) Ask(ctx context.Context, _ string, raw []byte, _ int) ([][]byte, error) {
	admitted := e.frames.Admit(raw, e.guard, time.Now())
	if admitted.Disposition != signedask.Admitted {
		return nil, fmt.Errorf("a frame not to be taken: %s", admitted.Why)
	}
	f, now := admitted.Request, time.Now()
	e.mu.Lock()
	state := e.state
	spun := state.atOnce() && len(e.pushes) > 0 && e.pushes[len(e.pushes)-1].at.Equal(now)
	e.pushes = append(e.pushes, pushed{at: now, seq: f.Seq, state: state})
	e.mu.Unlock()
	ack := frameReply{Request: f.ID, Seq: f.Seq}
	switch {
	case state == slow || spun:
		<-ctx.Done()
		return nil, nil
	case state == gone:
		return nil, nil
	case state == refused:
		return nil, queue.ErrUnavailable
	case state == foreign:
		ack.Request = signedask.NewID()
	case state == misnumbered:
		ack.Seq++
	}
	reply, err := e.frames.SealReply(ack)
	if err != nil {
		return nil, err
	}
	return [][]byte{reply}, nil
}

// entryCase is how a case in a bubble has an entry forward a request to
// "holder:incarnation" ([forwardInABubble]).
type entryCase struct {
	// answer is how the holder's node answers the nth request it is sent,
	// from 1 ([holderNode]); nil, nothing serves the node's subject unless
	// holding is set, which has it answer nothing until the case ends, its
	// reply lost or late.
	answer  func(n int, q openRequest) openReply
	holding bool
	// refusing has the entry's broker refuse every request to the holder's
	// node ([nodeAsks]).
	refusing bool
	// pushAt, where set, is how long after Forward began the holder pushes
	// the entry its response whole, "served" in one frame, as a holder that
	// started the exchange does; leaveAt, where set, is when the client goes.
	pushAt, leaveAt time.Duration
	// giveUpAt, where set, is when Forward's caller stops waiting for the
	// holder (its giveUp), and gaveUp has it stopped before Forward began.
	giveUpAt time.Duration
	gaveUp   bool
}

// forwarded is what became of a case's Forward: its outcome and reason, how
// long after it began it returned, what it sent the holder's node, and what it
// wrote.
type forwarded struct {
	outcome Outcome
	why     string
	took    time.Duration
	sent    []sent
	w       *httptest.ResponseRecorder
}

// sent is one request an entry sent the holder's node: how long after its
// Forward began, and of which kind.
type sent struct {
	after time.Duration
	kind  openKind
}

// wroteNothing reports whether the case's Forward wrote nothing at all.
func (f forwarded) wroteNothing() bool {
	return f.w.Code == http.StatusOK && f.w.Body.Len() == 0 && len(f.w.Header()) == 0
}

// forwardInABubble has an entry on its default clocks, alone on a memory
// broker with the holder's node c has, forward one request to the holder, and
// answers what became of it: every instant on the bubble's clock, the relay's
// own, so each is exact.
//
//fixedwait:bubble
func forwardInABubble(t *testing.T, c entryCase) forwarded {
	t.Helper()
	broker := memory.NewBroker()
	asksOpens := openChannel(t)
	asks := &nodeAsks{Fabric: startedOn(t, broker), opens: asksOpens, guard: asksOpens.Guard(signedasktest.Uncounted),
		refusing: c.refusing}
	rl, err := New(Options{
		Held:   signedasktest.Uncounted,
		Fabric: asks, Name: "testrelay", Node: "entry", Owner: "entry:incarnation", Keyring: ring,
		Admit: serveAll, Handler: http.NotFoundHandler(), Answers: queue.NewAnswerBudget(nil),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	holderOpens := openChannel(t)
	holder := &holderNode{answer: c.answer, holding: c.holding, opens: holderOpens, guard: holderOpens.Guard(signedasktest.Uncounted)}
	if c.answer != nil || c.holding {
		holder.serve(t, broker)
	}
	req, err := Read(httptest.NewRequest(http.MethodPost, "/x", nil))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	giveUp := make(chan struct{})
	if c.gaveUp {
		close(giveUp)
	}
	w, began, done := httptest.NewRecorder(), time.Now(), make(chan forwarded, 1)
	go func() {
		outcome, why := rl.Forward(ctx, w, req, "holder:incarnation", giveUp)
		done <- forwarded{outcome: outcome, why: why, took: time.Since(began), w: w}
	}()
	switch {
	case c.pushAt > 0:
		time.Sleep(c.pushAt)
		if !pushResponse(t, broker, holder.named()) {
			t.Error("the entry never acknowledged the response pushed it")
		}
	case c.leaveAt > 0:
		time.Sleep(c.leaveAt)
		leave()
	case c.giveUpAt > 0:
		time.Sleep(c.giveUpAt)
		close(giveUp)
	}
	got := <-done
	for _, a := range asks.seen() {
		got.sent = append(got.sent, sent{after: a.at.Sub(began), kind: a.kind})
	}
	return got
}

// startedOn is a client of broker, started.
func startedOn(t *testing.T, broker *memory.Broker) *memory.Queue {
	t.Helper()
	q := broker.Client()
	if err := q.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return q
}

// openChannel is the fleet's OPEN channel, as the case's relays sign it.
func openChannel(t *testing.T) *signedask.Channel[openRequest, openReply] {
	t.Helper()
	opens, err := signedask.New[openRequest, openReply]("testrelay.open", ring, openClockAllowance)
	if err != nil {
		t.Fatalf("signedask.New: %v", err)
	}
	return opens
}

// nodeAsks is an entry's broker that keeps every request the entry sends the
// holder's node subject — when, on the bubble's clock, the relay's own, and of
// which kind — and refuses each where refusing is set, as both queue backends
// refuse an ask while their node cannot reach the broker.
type nodeAsks struct {
	Fabric
	opens    *signedask.Channel[openRequest, openReply]
	guard    *signedask.Guard
	refusing bool

	mu    sync.Mutex
	asked []askedNode
}

// askedNode is one request an entry sent the holder's node.
type askedNode struct {
	at   time.Time
	kind openKind
}

func (a *nodeAsks) Ask(ctx context.Context, subject string, raw []byte, want int) ([][]byte, error) {
	if subject != nodeSubject("testrelay", "holder") {
		return a.Fabric.Ask(ctx, subject, raw, want)
	}
	q := a.opens.Admit(raw, a.guard, time.Now()).Request
	a.mu.Lock()
	a.asked = append(a.asked, askedNode{at: time.Now(), kind: q.Kind})
	a.mu.Unlock()
	if a.refusing {
		return nil, queue.ErrUnavailable
	}
	return a.Fabric.Ask(ctx, subject, raw, want)
}

// seen is every request so far, in the order they were sent.
func (a *nodeAsks) seen() []askedNode {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.asked)
}

// holderNode is the holder's node subject served on a broker, answering the nth
// request it is sent (from 1), opened, with the reply answer has for it, or,
// holding, nothing until the case ends; it keeps the exchange its OPENs name.
type holderNode struct {
	answer  func(n int, q openRequest) openReply
	holding bool
	opens   *signedask.Channel[openRequest, openReply]
	guard   *signedask.Guard

	mu       sync.Mutex
	n        int
	exchange string
}

// serve makes the node one of broker's, until the case ends.
func (h *holderNode) serve(t *testing.T, broker *memory.Broker) {
	t.Helper()
	stop, err := startedOn(t, broker).Serve(t.Context(), nodeSubject("testrelay", "holder"),
		queue.ConcurrentAnswers, func(ctx context.Context, raw []byte) ([]byte, error) {
			admitted := h.opens.Admit(raw, h.guard, time.Now())
			if admitted.Disposition != signedask.Admitted {
				return nil, fmt.Errorf("a request not to be taken: %s", admitted.Why)
			}
			q := admitted.Request
			h.mu.Lock()
			h.n++
			n := h.n
			if q.Kind == kindOpen {
				h.exchange = q.Exchange
			}
			h.mu.Unlock()
			if h.holding {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return h.opens.SealReply(h.answer(n, q))
		})
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
}

// named is the exchange the node was last sent the OPEN of.
func (h *holderNode) named() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.exchange
}

// forAnotherRequest is a holder's node's answer to any request: a reply the
// fleet signed for another request, which does not open as the asker's.
func forAnotherRequest(int, openRequest) openReply {
	return openReply{Request: signedask.NewID(), Verdict: Serve}
}

// pushResponse pushes the entry of exchange, on broker, its response whole in
// one frame, "served", and reports whether the entry acknowledged it.
func pushResponse(t *testing.T, broker *memory.Broker, exchange string) bool {
	t.Helper()
	frames, err := signedask.New[frameRequest, frameReply]("testrelay.frame", ring, frameClockAllowance)
	if err != nil {
		t.Fatalf("signedask.New: %v", err)
	}
	f := frameRequest{ID: signedask.NewID(), Deadline: time.Now().Add(pushWait), Exchange: exchange, Seq: 1,
		Status: http.StatusOK, Body: []byte("served"), End: true}
	sealed, err := frames.SealRequest(f)
	if err != nil {
		t.Fatalf("SealRequest: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), pushWait)
	defer cancel()
	replies, err := startedOn(t, broker).Ask(ctx, exchangeSubject("testrelay", exchange), sealed, 1)
	if err != nil {
		t.Fatalf("push: %v", err)
	}
	for _, raw := range replies {
		if ack, _, err := frames.OpenReply(raw, f.ID); err == nil && ack.Seq == f.Seq {
			return true
		}
	}
	return false
}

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

// AN EXCHANGE'S FRAME IDS LEAVE THE NODE'S COUNT WHEN IT ENDS: each exchange
// builds a frame guard of its own, so one left counted would keep its ids in
// the channel's gauge for as long as the node runs, one more set per relayed
// call. Once Forward returns, the frames it took are counted no more.
//
// Mutation: Forward does not close its exchange's guard: the count keeps the
// frames' ids, red.
func TestAnExchangesFrameIDsLeaveTheCountWhenItEnds(t *testing.T) {
	t.Parallel()
	held := &signedasktest.Held{}
	entry, holder := fleet(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "served")
	}), func(rl *Relay) { rl.held = held.Meter })
	req, err := Read(httptest.NewRequest(http.MethodGet, "/x", nil))
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	if outcome, why := entry.relay.Forward(t.Context(), w, req, holder.relay.Owner(), nil); outcome != Served {
		t.Fatalf("outcome = %q (%s), want served", outcome, why)
	}
	if n := held.Taken("testrelay.frame"); n == 0 {
		t.Fatal("the exchange took no frame, so its count shows nothing")
	}
	if n := held.Of("testrelay.frame"); n != 0 {
		t.Errorf("after the exchange ended the frame count reads %d, want 0", n)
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
	outcome, _ := entry.relay.Forward(t.Context(), w, req, "holder:an-earlier-incarnation", nil)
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

// AN OPEN REPLAYED AT A HOLDER THAT RESTARTED RUNS NOTHING, which is why the
// relay's ids need outlive no process (openRequest.Binding): an open names the
// holder's incarnation, new at every boot, and the restarted process, with a
// fresh guard that never took the open, answers it elsewhere.
//
// Mutation: drop the incarnation check in Relay.answer, so the restarted
// holder starts the exchange: the handler runs twice, red.
func TestAnOpenReplayedAtARestartedHolderRunsNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var runs atomic.Int32
		release := make(chan struct{})
		defer close(release)
		handler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			runs.Add(1)
			<-release
		})
		before := bubbledOn(t, silentFabric{}, serveAll, handler, ownedBy("holder:before-the-restart"))
		id := signedask.NewID()
		sealed, err := before.opens.SealRequest(openRequest{
			ID: id, Deadline: time.Now().Add(time.Minute), Kind: kindOpen,
			Owner: before.owner, Exchange: "EXCHANGE", Request: &Request{Method: http.MethodPost, URI: "/x"},
		})
		if err != nil {
			t.Fatalf("SealRequest: %v", err)
		}
		answer := func(rl *Relay) Verdict {
			raw, err := rl.answer(t.Context(), sealed)
			if err != nil {
				t.Fatalf("answer: %v", err)
			}
			rep, why, err := rl.opens.OpenReply(raw, id)
			if err != nil || why != "" {
				t.Fatalf("OpenReply: %q, %v", why, err)
			}
			return rep.Verdict
		}
		if v := answer(before); v != Serve {
			t.Fatalf("the first open = %s, want serve", v)
		}
		synctest.Wait()
		after := bubbledOn(t, silentFabric{}, serveAll, handler, ownedBy("holder:after-the-restart"))
		if v := answer(after); v != Elsewhere {
			t.Errorf("the open replayed at the restarted holder = %s, want elsewhere", v)
		}
		synctest.Wait()
		time.Sleep(pastEveryTimer(after))
		synctest.Wait()
		if n := runs.Load(); n != 1 {
			t.Errorf("the handler ran %d times, want once: a replay ran at the restarted holder", n)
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

// A WAIT FOR THE NODE'S ANSWER BUDGET IS ON THE RELAY'S CLOCK, as every instant
// and timer of the relay is ([timeSource]): an OPEN that finds the budget held
// waits for it until [openWait] has passed on that clock, never sooner, and is
// then answered nothing, with the budget's error.
//
// IN A BUBBLE, the relay on a [manualTime] and its openWait an hour: the
// bubble's own clock moves only once every goroutine waits on it, which the
// case never does, so a wait on the runtime clock is plainly waiting still.
//
// Mutation: take the budget's wait from context.WithTimeout (Relay.hold on the
// runtime clock): the OPEN is waiting still once openWait has passed: red.
func TestAWaitForTheAnswerBudgetIsOnTheRelaysClock(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		clock := newManualTime()
		rl := bubbledOn(t, silentFabric{}, serveAll, http.NotFoundHandler(), func(rl *Relay) {
			rl.time, rl.clock.openWait = clock, time.Hour
		})
		release, err := rl.answers.Acquire(t.Context(), queue.AnswerBridge, queue.AnswerBudgetBytes)
		if err != nil {
			t.Fatalf("hold the whole budget: %v", err)
		}
		defer release()
		waiting := openCopy(t.Context(), rl, "EXCHANGE")
		synctest.Wait()
		clock.Advance(rl.clock.openWait - time.Nanosecond)
		synctest.Wait()
		if got, ok := answeredNow(waiting); ok {
			t.Fatalf("an OPEN was answered %q (%v) before openWait had passed on the relay's clock",
				got.rep.Verdict, got.err)
		}
		clock.Advance(time.Nanosecond)
		synctest.Wait()
		switch got, ok := answeredNow(waiting); {
		case !ok:
			t.Error("an OPEN is waiting still for the node's answer budget once openWait has passed on the " +
				"relay's clock")
		case !errors.Is(got.err, queue.ErrAnswerBudget):
			t.Errorf("an OPEN that waited openWait for the budget was answered %q (%v), want nothing, for the "+
				"budget", got.rep.Verdict, got.err)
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
		other, err := signedask.New[openRequest, openReply]("testrelay.open", recordseal.OneKey("k", "another-fleet"),
			openClockAllowance)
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
		if outcome, _ := entry.relay.Forward(r.Context(), w, req, holder.relay.Owner(), nil); outcome != Unanswered {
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

// AN OPEN NOT ANSWERED IS SENT AGAIN NO SOONER THAN ITS ROUND TRIP, however it
// came back: at once from a node nobody serves (its holder gone,
// [queue.ErrNobodyServes]), with replies that do not open, or refused by the
// broker. So Forward answers [Unanswered] once
// [openTries] × [openWait] have passed, with the broker's reason or one naming
// that span, then true; its CLOSE, sent once, waits for nothing past its ask,
// and nothing is written. IN A BUBBLE, on its clock, the relay's: each instant
// is exact.
//
// Mutations: send an OPEN again at once where its ask came back empty
// (Relay.openOnce waiting out a refusal alone): its OPENs go at one instant:
// red. Wait out the CLOSE's round trip too: Forward returns a try late: red.
func TestAnUnansweredOpenWaitsOutItsRoundTrip(t *testing.T) {
	t.Parallel()
	spent := "the holder answered no open in " + (openTries * openWait).String()
	for _, c := range []struct {
		name  string
		entry entryCase
		why   string
	}{
		{name: "a node nobody serves", why: "no process of holder takes requests now"},
		{name: "a node whose replies do not open", entry: entryCase{answer: forAnotherRequest}, why: spent},
		{name: "a broker that refuses", entry: entryCase{refusing: true},
			why: "the broker refused the open: " + queue.ErrUnavailable.Error()},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				got := forwardInABubble(t, c.entry)
				if got.outcome != Unanswered || got.why != c.why {
					t.Errorf("Forward answered %s (%q), want %s (%q)", got.outcome, got.why, Unanswered, c.why)
				}
				want := []sent{{0, kindOpen}, {openWait, kindOpen}, {2 * openWait, kindOpen},
					{openTries * openWait, kindClose}}
				wantSent(t, got, want)
				if got.took != openTries*openWait {
					t.Errorf("Forward returned %s after it began, want %s, as its CLOSE was sent",
						got.took, openTries*openWait)
				}
				if !got.wroteNothing() {
					t.Errorf("an unanswered relay wrote %d %v %q", got.w.Code, got.w.Header(), got.w.Body.String())
				}
			})
		})
	}
}

// WHAT AN OPEN WAITS FOR ENDS ITS TRIES AT ONCE: a reply it believes, the one
// before it not opening; the exchange's first frame, which answers an OPEN as
// surely, arriving while the entry waits out a try or while its ask still waits
// for a reply the holder holds; and its client going away, in the first try or
// the last, which is then the reason given, never a span of tries it cut short.
// IN A BUBBLE, on its clock, the relay's: each instant is exact.
//
// Mutations: wait out the round trip whatever came back (Relay.openOnce), or
// let a first frame end no try: Forward returns late: red. Give the tries' own
// reason once the client went: red.
func TestWhatAnOpenWaitsForEndsItsTriesAtOnce(t *testing.T) {
	t.Parallel()
	// refusesSecond answers the first request with a reply that does not
	// open, and every later one with a refusal the entry believes.
	refusesSecond := func(n int, q openRequest) openReply {
		if n == 1 {
			return forAnotherRequest(n, q)
		}
		return openReply{Request: q.ID, Verdict: Refuse, Why: "the run is over"}
	}
	for _, c := range []struct {
		name    string
		entry   entryCase
		outcome Outcome
		why     string
		sent    []sent
		// ended is when, after Forward began, what ends its tries happens.
		ended time.Duration
	}{
		{name: "a believed reply", entry: entryCase{answer: refusesSecond}, outcome: Refused,
			why: "the run is over", sent: []sent{{0, kindOpen}, {openWait, kindOpen}}, ended: openWait},
		{name: "the exchange's first frame, its reply not opening",
			entry:   entryCase{answer: forAnotherRequest, pushAt: openWait / 2},
			outcome: Served, sent: []sent{{0, kindOpen}}, ended: openWait / 2},
		{name: "the exchange's first frame, its reply held", entry: entryCase{holding: true, pushAt: openWait / 2},
			outcome: Served, sent: []sent{{0, kindOpen}}, ended: openWait / 2},
		{name: "the client going in the first try", entry: entryCase{leaveAt: openWait / 2},
			outcome: Unanswered, why: "the client went away",
			sent: []sent{{0, kindOpen}, {openWait / 2, kindClose}}, ended: openWait / 2},
		{name: "the client going in the last try", entry: entryCase{leaveAt: 2*openWait + openWait/2},
			outcome: Unanswered, why: "the client went away", sent: []sent{{0, kindOpen},
				{openWait, kindOpen}, {2 * openWait, kindOpen}, {2*openWait + openWait/2, kindClose}},
			ended: 2*openWait + openWait/2},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				got := forwardInABubble(t, c.entry)
				if got.outcome != c.outcome || got.why != c.why {
					t.Errorf("Forward answered %s (%q), want %s (%q)", got.outcome, got.why, c.outcome, c.why)
				}
				wantSent(t, got, c.sent)
				if got.took != c.ended {
					t.Errorf("Forward returned %s after it began, want %s, as its tries ended", got.took, c.ended)
				}
				switch {
				case c.outcome == Served && (got.w.Code != http.StatusOK || got.w.Body.String() != "served"):
					t.Errorf("the relay wrote %d %q, want the response pushed it", got.w.Code, got.w.Body.String())
				case c.outcome != Served && !got.wroteNothing():
					t.Errorf("the relay wrote %d %v %q, want nothing", got.w.Code, got.w.Header(),
						got.w.Body.String())
				}
			})
		})
	}
}

// AN OPEN WHOSE CALLER STOPS WAITING IS SENT NO MORE AND WAITED OUT NO MORE,
// BUT ITS ASK UNDER WAY IS ANSWERED, and one given up before Forward began is
// still sent once: so a node that is stopping, or a wait past its bound,
// spends no more round trips on a holder that does not answer, and is still
// served by one that does. The reason keeps what a try said, else says the
// holder answered none before the caller stopped waiting, never a span of
// tries not run. IN A BUBBLE, on its clock, the relay's: each instant is exact.
//
// Mutations: wait out the round trip whatever giveUp says (Relay.openOnce), or
// send the next OPEN all the same (Relay.open): red. End the ask under way too,
// or send nothing once given up: the held reply and the answering holder: red.
func TestAnOpenWhoseCallerStopsWaitingIsSentNoMoreButAnswered(t *testing.T) {
	t.Parallel()
	gaveUp := "the holder answered no open before this node stopped waiting"
	nobody := "no process of holder takes requests now"
	servesAll := func(_ int, q openRequest) openReply { return openReply{Request: q.ID, Verdict: Serve} }
	for _, c := range []struct {
		name    string
		entry   entryCase
		outcome Outcome
		why     string
		sent    []sent
		took    time.Duration
	}{
		{name: "nobody serving, given up while a try waits out its round trip",
			entry: entryCase{giveUpAt: openWait / 2}, outcome: Unanswered, why: nobody,
			sent: []sent{{0, kindOpen}, {openWait / 2, kindClose}}, took: openWait / 2},
		{name: "nobody serving, given up in the last try", entry: entryCase{giveUpAt: 2*openWait + openWait/2},
			outcome: Unanswered, why: nobody, sent: []sent{{0, kindOpen}, {openWait, kindOpen},
				{2 * openWait, kindOpen}, {2*openWait + openWait/2, kindClose}}, took: 2*openWait + openWait/2},
		{name: "nobody serving, given up before it began", entry: entryCase{gaveUp: true},
			outcome: Unanswered, why: nobody, sent: []sent{{0, kindOpen}, {0, kindClose}}},
		{name: "a broker that refuses, given up before it began", entry: entryCase{refusing: true, gaveUp: true},
			outcome: Unanswered, why: "the broker refused the open: " + queue.ErrUnavailable.Error(),
			sent: []sent{{0, kindOpen}, {0, kindClose}}},
		// The CLOSE waits out its round trip too: the holder holds every reply.
		{name: "the holder holding its reply, given up while it is asked",
			entry: entryCase{holding: true, giveUpAt: openWait / 2}, outcome: Unanswered, why: gaveUp,
			sent: []sent{{0, kindOpen}, {openWait, kindClose}}, took: 2 * openWait},
		{name: "the holder answering, given up before it began",
			entry:   entryCase{answer: servesAll, pushAt: openWait / 2, gaveUp: true},
			outcome: Served, sent: []sent{{0, kindOpen}}, took: openWait / 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				got := forwardInABubble(t, c.entry)
				if got.outcome != c.outcome || got.why != c.why {
					t.Errorf("Forward answered %s (%q), want %s (%q)", got.outcome, got.why, c.outcome, c.why)
				}
				wantSent(t, got, c.sent)
				if got.took != c.took {
					t.Errorf("Forward returned %s after it began, want %s", got.took, c.took)
				}
				switch {
				case c.outcome == Served && (got.w.Code != http.StatusOK || got.w.Body.String() != "served"):
					t.Errorf("the relay wrote %d %q, want the response pushed it", got.w.Code, got.w.Body.String())
				case c.outcome != Served && !got.wroteNothing():
					t.Errorf("the relay wrote %d %v %q, want nothing", got.w.Code, got.w.Header(),
						got.w.Body.String())
				}
			})
		})
	}
}

// wantSent fails t unless the case's entry sent the holder's node exactly
// want, each when want has it.
func wantSent(t *testing.T, got forwarded, want []sent) {
	t.Helper()
	if len(got.sent) != len(want) {
		t.Errorf("the entry sent the holder's node %d requests, want %d", len(got.sent), len(want))
	}
	for i := range min(len(got.sent), len(want)) {
		if g, w := got.sent[i], want[i]; g != w {
			t.Errorf("request %d was a %s %s after Forward began, want a %s %s after", i+1, g.kind, g.after,
				w.kind, w.after)
		}
	}
}

// A FRAME PUSHED AGAIN IS WRITTEN ONCE: its first copy's acknowledgement was
// lost or late, and a second copy of the same bytes in the client's stream
// would be a corrupt event, not a repeated one.
func TestAFramePushedAgainIsWrittenOnce(t *testing.T) {
	t.Parallel()
	entry, _ := fleet(t, http.NotFoundHandler(), nil)
	rl := entry.relay
	in := newInbound(rl, "EX")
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

// A PUSH NOT ACKNOWLEDGED WAITS OUT ITS ROUND TRIP HOWEVER IT CAME BACK, so an
// entry heard from no more costs its exchange the idle bound, never a spin:
// each push comes back at once with nothing (its entry gone, as both queue
// backends answer a subject nobody serves), refused (a broker out of reach),
// or with a reply that does not open or acknowledges another frame (each a
// [pushedEntry] state), and the holder pushes again no sooner than [pushWait]
// after the last, until the idle bound since the last acknowledgement ends the
// exchange and cancels its request, within a round trip of it. IN A BUBBLE, on
// its clock, the relay's: a push made again at once is one at the same instant.
//
// Mutation: push again at once on any of the four (Relay.pushOnce returning
// before its round trip): that state's pushes come at one instant: red.
func TestAnUnacknowledgedPushWaitsOutItsRoundTrip(t *testing.T) {
	t.Parallel()
	for _, state := range []entryState{gone, refused, foreign, misnumbered} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				entry := newPushedEntry(t)
				cancelled := make(chan time.Time, 1)
				rl := bubbledOn(t, entry, serveAll, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusOK)
					http.NewResponseController(w).Flush()
					<-r.Context().Done()
					cancelled <- time.Now()
				}), nil)
				if rep := openOn(t, rl, "EXCHANGE"); rep.Verdict != Serve {
					t.Fatalf("verdict = %s, want serve", rep.Verdict)
				}
				synctest.Wait()
				heard := time.Now()
				if got := entry.seen(); len(got) != 1 || got[0].seq != 1 || !got[0].at.Equal(heard) {
					t.Fatalf("the holder pushed %d frames once its exchange opened, want the status frame alone",
						len(got))
				}
				entry.answering(state)
				time.Sleep(pastEveryTimer(rl))
				synctest.Wait()
				afterwards := entry.seen()[1:]
				if len(afterwards) == 0 {
					t.Fatalf("the holder never pushed again to a %s entry", state)
				}
				for i := 1; i < len(afterwards); i++ {
					if since := afterwards[i].at.Sub(afterwards[i-1].at); since < rl.clock.pushWait {
						t.Fatalf("push %d to a %s entry came %s after the one before it, sooner than a "+
							"round trip (%s)", i+1, state, since, rl.clock.pushWait)
					}
				}
				select {
				case at := <-cancelled:
					if since := at.Sub(heard); since <= rl.clock.idle || since > rl.clock.idle+rl.clock.pushWait {
						t.Errorf("the exchange's request was cancelled %s after its last acknowledgement, "+
							"want past the idle bound (%s) by no more than a round trip (%s)", since,
							rl.clock.idle, rl.clock.pushWait)
					}
				default:
					t.Errorf("the exchange of a %s entry was never ended", state)
				}
				if !rl.answering(0) {
					t.Errorf("the holder still answers the exchange of a %s entry", state)
				}
			})
		})
	}
}

// A PUSH WAITS OUT ITS OWN ROUND TRIP AND NO MORE: an acknowledged frame lets
// the next go the instant it is written, the first frame included, and a frame
// whose entry holds the acknowledgement past the round trip, its client slow
// ([pushedEntry]'s slow), is pushed again the moment that round trip has
// passed, not a round trip later. So neither a healthy exchange nor a slow
// reader waits for what a push to an entry that is gone costs.
//
// IN A BUBBLE, on its clock, the relay's: each push's instant is exact.
//
// Mutations: wait out the round trip after an acknowledged push too: the
// second frame goes a round trip late: red. Wait a round trip more once an ask
// has ended empty: the slow frame is pushed again a round trip late: red.
func TestAPushWaitsOutItsOwnRoundTripAndNoMore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		entry := newPushedEntry(t)
		write := make(chan string)
		rl := bubbledOn(t, entry, serveAll, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			http.NewResponseController(w).Flush()
			for {
				select {
				case s := <-write:
					fmt.Fprint(w, s)
				case <-r.Context().Done():
					return
				}
			}
		}), nil)
		if rep := openOn(t, rl, "EXCHANGE"); rep.Verdict != Serve {
			t.Fatalf("verdict = %s, want serve", rep.Verdict)
		}
		synctest.Wait()
		opened := time.Now()
		write <- "healthy"
		synctest.Wait()
		entry.answering(slow)
		write <- "slow"
		synctest.Wait()
		entry.answering(reading)
		time.Sleep(rl.clock.pushWait)
		synctest.Wait()
		got, want := entry.seen(), []pushed{
			{at: opened, seq: 1, state: reading},
			{at: opened, seq: 2, state: reading},
			{at: opened, seq: 3, state: slow},
			{at: opened.Add(rl.clock.pushWait), seq: 3, state: reading},
		}
		if len(got) != len(want) {
			t.Errorf("the holder pushed %d times, want %d", len(got), len(want))
		}
		for i := range min(len(got), len(want)) {
			if g, w := got[i], want[i]; !g.at.Equal(w.at) || g.seq != w.seq || g.state != w.state {
				t.Errorf("push %d was of frame %d, %s after the exchange opened, to a %s entry; want frame %d, %s "+
					"after, to a %s entry", i+1, g.seq, g.at.Sub(opened), g.state, w.seq, w.at.Sub(opened), w.state)
			}
		}
	})
}

// A PUSH ENDS WITH ITS EXCHANGE: a CLOSE that arrives while a push waits for
// its acknowledgement, or waits out the round trip of one that came back
// empty, retires the exchange at that instant, never once the push's round
// trip has passed. IN A BUBBLE, on its clock, the relay's.
//
// Mutation: bound a push's round trip by a context its exchange does not end
// (Relay.pushOnce): the exchange outlives its CLOSE: red.
func TestAPushEndsWithItsExchange(t *testing.T) {
	t.Parallel()
	for _, state := range []entryState{slow, gone} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				entry := newPushedEntry(t)
				write := make(chan string)
				rl, err := New(Options{Fabric: entry, Name: "testrelay", Node: "holder", Owner: "holder:incarnation",
					Held: signedasktest.Uncounted, Keyring: ring, Admit: serveAll, Answers: queue.NewAnswerBudget(nil),
					Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						w.WriteHeader(http.StatusOK)
						http.NewResponseController(w).Flush()
						select {
						case s := <-write:
							fmt.Fprint(w, s)
						case <-r.Context().Done():
							return
						}
						<-r.Context().Done()
					})})
				if err != nil {
					t.Fatalf("New: %v", err)
				}
				stop, err := rl.Serve(t.Context())
				if err != nil {
					t.Fatalf("Serve: %v", err)
				}
				t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
				if rep := openOn(t, rl, "EXCHANGE"); rep.Verdict != Serve {
					t.Fatalf("verdict = %s, want serve", rep.Verdict)
				}
				// A MOMENT ON, so a push answered at once is no repeat at its
				// predecessor's instant, which [pushedEntry] holds to its bound.
				time.Sleep(rl.clock.pushWait / 2)
				entry.answering(state)
				write <- "more"
				time.Sleep(rl.clock.pushWait / 2)
				if rep, err := sendOn(t.Context(), rl, kindClose, "EXCHANGE"); err != nil || rep.Verdict != Serve {
					t.Fatalf("the CLOSE was answered %q (%v), want it taken", rep.Verdict, err)
				}
				synctest.Wait()
				if got := entry.seen(); len(got) != 2 || got[1].seq != 2 {
					t.Errorf("the holder pushed %d frames, want the status and the one its CLOSE cut short", len(got))
				}
				if !rl.answering(0) {
					t.Errorf("the holder still answers an exchange closed mid-push to a %s entry", state)
				}
			})
		})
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

// A HOLDER ADMITS AN OPEN, AND AN ENTRY A FRAME, UNTIL ITS DEADLINE PLUS ITS
// CHANNEL'S ALLOWANCE FOR TWO CLOCKS, by its own clock: a node whose clock
// stands ahead of its peer's by up to twice objstore.AssumedClockSkew takes
// it, and one further ahead takes nothing. A CLOSE stands for the OPEN
// channel, which admits both alike.
//
// Mutation: build either channel with no allowance, red.
func TestARelayedRequestIsAdmittedUntilItsDeadlinePlusItsChannelsAllowance(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		frame bool
		past  time.Duration // the taking node's clock, past the deadline
		takes bool
	}{
		"an OPEN a nanosecond inside the allowance": {past: twoClocks - time.Nanosecond, takes: true},
		"an OPEN at the allowance":                  {past: twoClocks},
		"a frame a nanosecond inside the allowance": {frame: true, past: twoClocks - time.Nanosecond,
			takes: true},
		"a frame at the allowance": {frame: true, past: twoClocks},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clock := newManualTime()
			deadline := clock.Now().Add(-tc.past)
			entry, holder := fleet(t, http.NotFoundHandler(), func(rl *Relay) { rl.time = clock })
			var err error
			if tc.frame {
				err = pushedAt(t, entry.relay, deadline)
			} else {
				err = closedAt(t, holder.relay, deadline)
			}
			switch {
			case tc.takes && err != nil:
				t.Fatalf("%v past its deadline by the taking node's clock: %v, want it taken", tc.past, err)
			case !tc.takes && (err == nil || !strings.Contains(err.Error(), "had passed")):
				t.Fatalf("%v past its deadline by the taking node's clock: %v, want it refused as past "+
					"its deadline", tc.past, err)
			}
		})
	}
}

// pushedAt pushes rl's entry of a fresh exchange its first frame, bound to
// deadline, and answers why it was not acknowledged.
func pushedAt(t *testing.T, rl *Relay, deadline time.Time) error {
	t.Helper()
	in := newInbound(rl, "EX")
	go func() {
		for d := range in.frames {
			d.done <- true
		}
	}()
	defer close(in.frames)
	id := signedask.NewID()
	sealed, err := rl.frames.SealRequest(frameRequest{ID: id, Deadline: deadline, Exchange: "EX", Seq: 1,
		Status: http.StatusOK, Body: []byte("one")})
	if err != nil {
		t.Fatalf("SealRequest: %v", err)
	}
	raw, err := in.answer(t.Context(), sealed)
	if err != nil {
		return err
	}
	if ack, why, err := rl.frames.OpenReply(raw, id); err != nil || why != "" || ack.Seq != 1 {
		return fmt.Errorf("acknowledged as (%+v, %q): %w", ack, why, err)
	}
	return nil
}

// closedAt sends rl a CLOSE of an exchange, bound to deadline, and answers why
// it was not served.
func closedAt(t *testing.T, rl *Relay, deadline time.Time) error {
	t.Helper()
	q := openRequest{ID: signedask.NewID(), Deadline: deadline, Kind: kindClose, Owner: rl.owner, Exchange: "EX"}
	sealed, err := rl.opens.SealRequest(q)
	if err != nil {
		t.Fatalf("SealRequest: %v", err)
	}
	raw, err := rl.answer(t.Context(), sealed)
	if err != nil {
		return err
	}
	if rep, why, err := rl.opens.OpenReply(raw, q.ID); err != nil || why != "" || rep.Verdict != Serve {
		return fmt.Errorf("answered (%+v, %q): %w", rep, why, err)
	}
	return nil
}
