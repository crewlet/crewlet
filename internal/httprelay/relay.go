package httprelay

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/panics"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/signedask"
)

var log = logging.Get("httprelay")

// Fabric is the half of the queue a relay needs: its ephemeral request and
// reply, which retains nothing — a relayed request is worth nothing once its
// client has gone.
type Fabric interface {
	Ask(ctx context.Context, subject string, request []byte, want int) ([][]byte, error)
	Serve(ctx context.Context, subject string, answers int, h queue.AnswerFunc) (queue.Unsubscribe, error)
}

// Options configure [New].
type Options struct {
	// Fabric is the broker every node of the fleet reaches.
	Fabric Fabric

	// Name scopes the relay: its subjects are `crewlet.<name>.…` and its
	// two signed channels `<name>.open` and `<name>.frame`, so two relays
	// in one fleet never answer each other's exchanges. A single subject
	// token.
	Name string

	// Node is this node's id, the subject an entry addresses it by, and
	// Owner this process's incarnation, which an OPEN must name.
	Node  string
	Owner string

	// Keyring is the fleet's, every message is signed under.
	Keyring recordseal.Keyring

	// Admit is what this process can do for a request addressed to it,
	// asked before its handler runs: [Serve] runs it, and the other two
	// are answered to the entry as they are. It is asked once an exchange:
	// every later copy of its OPEN, one arriving while the first is still
	// being admitted included, is answered with the first's verdict.
	Admit func(r *http.Request) Verdict

	// Handler answers an admitted request, exactly as it would one handed
	// to it directly.
	Handler http.Handler

	// Answers is the node's answer budget an OPEN and a frame hold their
	// weight of while they are opened and answered ([bridgeWeight]).
	Answers *queue.AnswerBudget

	// Held counts the ids the relay's guards hold ([signedask.Meter]);
	// required.
	Held signedask.Meter
}

// Relay is one process's end of a relay: the holder of what it serves, and the
// entry of what it forwards.
type Relay struct {
	fabric  Fabric
	name    string
	node    string
	owner   string
	admit   func(*http.Request) Verdict
	handler http.Handler
	answers *queue.AnswerBudget
	held    signedask.Meter
	// time is the clock every instant and timer of the relay is read from
	// ([timeSource]), and clock the durations it runs ([clocks]).
	time  timeSource
	clock clocks

	opens  *signedask.Channel[openRequest, openReply]
	frames *signedask.Channel[frameRequest, frameReply]
	taken  *signedask.Guard

	mu sync.Mutex
	// admitting is every exchange whose first OPEN is being admitted, by
	// id; served is every exchange this process is answering; ended is
	// every exchange it has finished with (answered, closed before it
	// started, or turned away at admission), each for an idle bound at
	// least, past the last moment an OPEN repeated for it can arrive
	// ([Relay.endLocked]). So every copy of an OPEN is answered as the
	// first was, and no exchange is admitted or run twice.
	admitting map[string]*admission
	served    map[string]*exchange
	ended     map[string]finished
	// serving is the context every exchange runs under, cancelled when the
	// relay stops serving. Nil until [Relay.Serve].
	serving context.Context
}

// openClockAllowance is how far the OPEN channel lets an entry's clock and a
// holder's stand apart: twice [objstore.AssumedClockSkew], the most two
// machines differ before `clock_skew` is raised. A holder admits an OPEN or a
// CLOSE until its deadline plus this by its own clock; the holder answers at
// once, and the exchange then runs on its own clock ([Heartbeat], [Idle]). A
// copy inside the window is taken once by the guard and [Relay.known] in one
// process, and after a restart it names the holder's earlier incarnation, so
// it is answered [Elsewhere] and runs nothing ([openRequest.Owner]).
const openClockAllowance = 2 * objstore.AssumedClockSkew

// frameClockAllowance is how far the frame channel lets a holder's clock and
// an entry's stand apart, as [openClockAllowance] does. An entry admits a
// frame until its deadline plus this by its own clock, so an entry whose clock
// stands ahead of the holder's by more than the push's wait still takes the
// response. A copy inside the window is acknowledged and written once by its
// Seq, and nobody serves the exchange's subject once the exchange ends.
const frameClockAllowance = 2 * objstore.AssumedClockSkew

// New builds a relay, or refuses options that could not make one.
func New(opts Options) (*Relay, error) {
	switch {
	case opts.Fabric == nil:
		return nil, errors.New("httprelay: a relay needs the broker it rides")
	case opts.Name == "" || opts.Node == "" || opts.Owner == "":
		return nil, errors.New("httprelay: a relay needs its name, its node and its incarnation")
	case opts.Admit == nil || opts.Handler == nil:
		return nil, errors.New("httprelay: a relay needs what admits a request and what answers it")
	case opts.Answers == nil:
		return nil, errors.New("httprelay: a relay needs the node's answer budget")
	}
	opens, err := signedask.New[openRequest, openReply](opts.Name+".open", opts.Keyring, openClockAllowance)
	if err != nil {
		return nil, fmt.Errorf("httprelay: %w", err)
	}
	frames, err := signedask.New[frameRequest, frameReply](opts.Name+".frame", opts.Keyring, frameClockAllowance)
	if err != nil {
		return nil, fmt.Errorf("httprelay: %w", err)
	}
	return &Relay{
		fabric: opts.Fabric, name: opts.Name, node: opts.Node, owner: opts.Owner,
		admit: opts.Admit, handler: opts.Handler, answers: opts.Answers, held: opts.Held,
		time: wallTime{}, clock: defaultClocks, opens: opens, frames: frames, taken: opens.Guard(opts.Held),
		admitting: map[string]*admission{}, served: map[string]*exchange{}, ended: map[string]finished{},
	}, nil
}

// finished is an exchange a holder has finished with: when, and the verdict an
// OPEN repeated for it is answered with, empty where the first copy was
// answered nothing.
type finished struct {
	at      time.Time
	verdict Verdict
}

// admission is the deciding of one exchange's OPEN, which its first copy makes
// ([Relay.decide]) and every copy arriving meanwhile waits for: verdict is set
// before done is closed.
type admission struct {
	done    chan struct{}
	verdict Verdict
	// closed says a CLOSE overtook the OPEN while it was being admitted, so
	// the exchange is not started whatever its verdict. Guarded by the
	// relay's mu.
	closed bool
}

// Owner is the incarnation this relay answers for.
func (rl *Relay) Owner() string { return rl.owner }

// Domains is the four key domains this relay signs under — its OPEN's request
// and reply, and its FRAME's — for the gate that holds every signed channel's
// domains apart from every other's and from every state log's.
func (rl *Relay) Domains() []string {
	openRequest, openReply := rl.opens.Domains()
	frameRequest, frameReply := rl.frames.Domains()
	return []string{openRequest, openReply, frameRequest, frameReply}
}

// Serve makes this process a holder: it answers OPEN and CLOSE on its node's
// subject until the returned Unsubscribe runs, which also cancels every
// exchange it is answering.
func (rl *Relay) Serve(ctx context.Context) (queue.Unsubscribe, error) {
	serving, stopAll := context.WithCancel(context.WithoutCancel(ctx))
	rl.mu.Lock()
	rl.serving = serving
	rl.mu.Unlock()
	// WORK DONE NOW: an OPEN or a CLOSE is answered as it comes, the
	// exchange it opens running on a subject of its own.
	stop, err := rl.fabric.Serve(ctx, nodeSubject(rl.name, rl.node), queue.ConcurrentAnswers, rl.answer)
	if err != nil {
		stopAll()
		return nil, fmt.Errorf("httprelay: serve %s: %w", rl.node, err)
	}
	return func(ctx context.Context) error {
		err := stop(ctx)
		stopAll()
		return err
	}, nil
}

// answer is the holder's side of the node subject.
func (rl *Relay) answer(ctx context.Context, raw []byte) ([]byte, error) {
	// DUE at [openWait] from now, on this node's clock: its entry reads the
	// reply for openWait from sending it, before this answer began, so a wait
	// that ends at due never ends while the entry still reads. Never the
	// signed deadline, the entry's instant, which only admits the request
	// (signedask's package doc).
	due := rl.time.Now().Add(rl.clock.openWait)
	release, err := rl.hold(ctx, raw, rl.clock.openWait)
	if err != nil {
		return nil, err
	}
	defer release()
	admitted := rl.opens.Admit(ctx, raw, rl.taken, rl.time.Now())
	switch admitted.Disposition {
	case signedask.Admitted:
	case signedask.KeyUnknown:
		// THIS NODE LACKS THE KEY, which is an operator's to fix: the
		// entry is told so, and finds the holder again rather than
		// waiting out a silence.
		if admitted.ID == "" {
			return nil, errors.New("httprelay: an open under a key this node does not hold, naming no id")
		}
		return rl.opens.SealReply(openReply{Request: admitted.ID, Verdict: Elsewhere, Why: admitted.Why})
	case signedask.Tampered:
		log.ErrorContext(ctx, "relay_request_refused", "relay", rl.name,
			"disposition", string(admitted.Disposition), "detail", admitted.Why)
		return nil, errors.New("httprelay: a request the fleet did not sign")
	default:
		return nil, fmt.Errorf("httprelay: a request not to be taken: %s", admitted.Why)
	}
	q := admitted.Request
	reply := func(v Verdict, why string) ([]byte, error) {
		return rl.opens.SealReply(openReply{Request: q.ID, Verdict: v, Why: why})
	}
	switch q.Kind {
	case kindClose:
		rl.cancel(q.Exchange)
		return reply(Serve, "")
	case kindOpen:
	default:
		return nil, fmt.Errorf("httprelay: an unknown request kind %q", q.Kind)
	}
	if q.Owner != rl.owner {
		return reply(Elsewhere, "this node is a different incarnation from the one the asker named")
	}
	if q.Request == nil || q.Exchange == "" {
		return nil, errors.New("httprelay: an open carrying no request or no exchange")
	}
	v, err := rl.verdictOf(ctx, q.Exchange, q.Request, due)
	if err != nil {
		return nil, err
	}
	return reply(v, "")
}

// verdictOf is the verdict an OPEN for an exchange is answered with: its first
// copy's, which that copy alone admits ([Relay.decide]).
//
// A REPEATED OPEN — no reply reached its entry in time, lost or still to come —
// is answered as the first was, and the exchange is neither admitted nor
// started twice. A copy arriving while the first is still being admitted waits
// for the first's verdict until its answer ends or is due, its entry reading
// the reply no longer, and is then answered nothing, rather than holding its
// answer slot and its weight of the node's budget for nobody.
func (rl *Relay) verdictOf(ctx context.Context, id string, in *Request, due time.Time) (Verdict, error) {
	v, ad, first := rl.arrive(id)
	switch {
	case first:
		return rl.decide(id, in, ad) //nolint:contextcheck // the request's context is the exchange's, not this answer's
	case ad != nil:
		wait, stop := rl.time.WithTimeout(ctx, due.Sub(rl.time.Now()))
		defer stop()
		select {
		case <-ad.done:
			v = ad.verdict
		case <-wait.Done():
			return "", fmt.Errorf("httprelay: an open repeated while its first copy is admitted: %w", wait.Err())
		}
	}
	if v == "" {
		return "", errors.New("httprelay: an open repeated after its first copy was answered nothing")
	}
	return v, nil
}

// arrive is what a copy of an exchange's OPEN finds: the verdict the exchange
// was settled with, where it is being answered or was finished with lately;
// else its admission, under way by an earlier copy, or made now by this one,
// the first.
func (rl *Relay) arrive(id string) (v Verdict, ad *admission, first bool) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if _, live := rl.served[id]; live {
		return Serve, nil, false
	}
	if done, ok := rl.ended[id]; ok {
		return done.verdict, nil, false
	}
	if underway, ok := rl.admitting[id]; ok {
		return "", underway, false
	}
	ad = &admission{done: make(chan struct{})}
	rl.admitting[id] = ad
	return "", ad, true
}

// decide admits an exchange for the first copy of its OPEN, and settles the
// admission with the verdict every copy is answered with ([Relay.settle]),
// starting the exchange where it is settled served.
func (rl *Relay) decide(id string, in *Request, ad *admission) (v Verdict, err error) {
	// THE EXCHANGE OUTLIVES THIS ANSWER: the OPEN is answered as soon as
	// the exchange starts, and its request runs on, under the relay's own
	// lifetime, for as long as the response does.
	req, cancel, err := rl.rebuild(in)
	if err != nil {
		rl.settle(id, ad, "", nil)
		return "", err
	}
	ex := &exchange{id: id, w: newWriter(req.Context()), cancel: cancel}
	// SETTLED HOWEVER ADMIT ENDS, a panic included, so no copy waits on an
	// admission nobody will finish: one that reached no verdict is answered
	// nothing, as every copy of it is, and its request is let go.
	defer func() {
		if rl.settle(id, ad, v, ex) {
			rl.start(ex, req)
			return
		}
		cancel()
	}()
	if v = rl.admit(req); !v.Valid() {
		v = Elsewhere
	}
	return v, nil
}

// settle ends an exchange's admission with v, the verdict every copy of its
// OPEN is answered with, empty where the first was answered nothing. It reports
// whether ex is to start, now served: v is [Serve] and no CLOSE overtook the
// OPEN. Any other exchange is ended, so a later copy is answered v too.
func (rl *Relay) settle(id string, ad *admission, v Verdict, ex *exchange) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	delete(rl.admitting, id)
	ad.verdict = v
	close(ad.done)
	if v == Serve && !ad.closed {
		rl.served[id] = ex
		return true
	}
	rl.endLocked(id, v)
	return false
}

// endLocked remembers that the holder has finished with an exchange, with v,
// the verdict an OPEN repeated for it is answered with, after forgetting what
// no repeat can still name ([Relay.forgetLocked]). FORGOTTEN WHERE THE MEMORY
// GROWS, so it never holds more than the exchanges finished within an idle
// bound of the latest, however each was finished with: forgotten only at an
// OPEN, it would keep every exchange ended since the last OPEN, however old.
func (rl *Relay) endLocked(id string, v Verdict) {
	rl.forgetLocked()
	rl.ended[id] = finished{at: rl.time.Now(), verdict: v}
}

// forgetLocked drops the finished exchanges no repeated OPEN can still name:
// an entry repeats its OPEN for [openTries] × [openWait] at most, and a
// finished exchange is remembered for [Idle], far past that.
func (rl *Relay) forgetLocked() {
	cutoff := rl.time.Now().Add(-rl.clock.idle)
	for id, done := range rl.ended {
		if done.at.Before(cutoff) {
			delete(rl.ended, id)
		}
	}
}

// rebuild is the request a holder's handler is handed: the entry's, on a
// context the exchange owns.
func (rl *Relay) rebuild(in *Request) (*http.Request, context.CancelFunc, error) {
	rl.mu.Lock()
	base := rl.serving
	rl.mu.Unlock()
	if base == nil {
		return nil, nil, errors.New("httprelay: an open reached a relay that is not serving")
	}
	ctx, cancel := context.WithCancel(base)
	req, err := http.NewRequestWithContext(ctx, in.Method, in.URI, bytesReader(in.Body))
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("httprelay: rebuild the request: %w", err)
	}
	req.Header = in.Header.Clone()
	if req.Header == nil {
		req.Header = http.Header{}
	}
	req.Host, req.RemoteAddr = in.Host, in.RemoteAddr
	req.RequestURI = in.URI
	req.ContentLength = int64(len(in.Body))
	return req, cancel, nil
}

// cancel ends one exchange this process is answering, at its entry's word.
//
// ONE NOT STARTED YET IS ENDED TOO: a CLOSE can overtake its OPEN, which is
// still being admitted when the client hangs up and the entry gives up on it.
// An admission under way is marked closed, so [Relay.settle] starts nothing,
// whatever it decides; an id not opened yet is remembered as ended, so its
// OPEN finds it [Relay.arrive]. Either way a request whose client has gone
// never runs, and the CLOSE waits for nothing.
func (rl *Relay) cancel(id string) {
	rl.mu.Lock()
	ex := rl.served[id]
	if ad := rl.admitting[id]; ad != nil {
		ad.closed = true
	} else if _, done := rl.ended[id]; ex == nil && !done {
		rl.endLocked(id, Serve)
	}
	rl.mu.Unlock()
	if ex != nil {
		ex.cancel()
	}
}

// --- the holder's half of one exchange --------------------------------------

// exchange is one request a holder is answering.
type exchange struct {
	id     string
	w      *writer
	cancel context.CancelFunc
}

// start runs the request of an exchange [Relay.settle] made served, and pushes
// its response.
func (rl *Relay) start(ex *exchange, req *http.Request) {
	go func() { //nolint:contextcheck // the handler runs under the exchange's own context, which outlives the OPEN that started it
		defer ex.w.finish()
		defer func() {
			r := recover()
			if r == nil {
				return
			}
			// A HANDLER THAT ABORTS ITS RESPONSE ON PURPOSE is a cut
			// response, as a server reads it, and not a defect.
			if err, ok := r.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				return
			}
			panics.Recovered(panics.ScopeRelay, r)
			log.ErrorContext(req.Context(), "relay_handler_panicked", "relay", rl.name,
				"exchange", ex.id, "panic", r)
			ex.w.failed()
		}()
		rl.handler.ServeHTTP(ex.w, req)
	}()
	go rl.push(req.Context(), ex)
}

// push sends one exchange's response to its entry, frame by frame, each
// pushed until it is acknowledged.
func (rl *Relay) push(ctx context.Context, ex *exchange) {
	defer rl.finish(ex)
	subject := exchangeSubject(rl.name, ex.id)
	heard := rl.time.Now()
	sentHeader := false
	for seq := 1; ; seq++ {
		f, ok := ex.w.next(ctx, rl.time, rl.clock.heartbeat, !sentHeader)
		if !ok {
			return
		}
		f.Exchange, f.Seq = ex.id, seq
		var ack frameReply
		for {
			var answered bool
			ack, answered = rl.pushOnce(ctx, subject, f)
			if answered {
				heard = rl.time.Now()
				break
			}
			if ctx.Err() != nil {
				return
			}
			if rl.time.Now().Sub(heard) > rl.clock.idle {
				// THE ENTRY IS GONE — a node down, a partition — and
				// nothing will read the rest of this response.
				log.WarnContext(ctx, "relay_entry_lost", "relay", rl.name, "exchange", ex.id,
					"detail", "no frame was acknowledged for "+rl.clock.idle.String()+
						"; the request is cancelled")
				return
			}
		}
		if ack.Closed {
			return
		}
		ex.w.sent(len(f.Body))
		if f.Status != 0 {
			sentHeader = true
		}
		if f.End {
			return
		}
	}
}

// pushOnce pushes one frame and waits up to [pushWait] for its
// acknowledgement. One acknowledged returns at once; one not returns only once
// that round trip has passed, however the ask ended — the broker refused it,
// or it came back at once with nothing — so a frame is pushed at most once a
// round trip (the package doc's "Both sides know when the other has gone"),
// unless its exchange ends first (ctx), which ends the ask and the wait alike.
func (rl *Relay) pushOnce(ctx context.Context, subject string, f frameRequest) (frameReply, bool) {
	askCtx, done := rl.time.WithTimeout(ctx, rl.clock.pushWait)
	defer done()
	if ack, ok := rl.askFrame(askCtx, subject, f); ok {
		return ack, true
	}
	<-askCtx.Done()
	return frameReply{}, false
}

// askFrame pushes one frame under ctx, and answers the acknowledgement that came
// back for it, if one did.
func (rl *Relay) askFrame(ctx context.Context, subject string, f frameRequest) (frameReply, bool) {
	f.ID, f.Deadline = signedask.NewID(), rl.time.Now().Add(rl.clock.pushWait)
	sealed, err := rl.frames.SealRequest(f)
	if err != nil {
		log.ErrorContext(ctx, "relay_frame_unsealed", "relay", rl.name, "error", err.Error())
		return frameReply{}, false
	}
	replies, err := rl.fabric.Ask(ctx, subject, sealed, 1)
	if err != nil {
		return frameReply{}, false
	}
	for _, raw := range replies {
		ack, _, err := rl.frames.OpenReply(raw, f.ID)
		if err == nil && ack.Seq == f.Seq {
			return ack, true
		}
	}
	return frameReply{}, false
}

// finish retires an exchange: its request cancelled, and its id remembered
// until a repeated OPEN for it can no longer arrive.
func (rl *Relay) finish(ex *exchange) {
	ex.cancel()
	rl.mu.Lock()
	delete(rl.served, ex.id)
	rl.endLocked(ex.id, Serve)
	rl.mu.Unlock()
}

// bridgeWeight is what an OPEN or a frame of raw sealed bytes holds of the node's
// answer budget ([queue.AnswerBudget]) while it is opened and answered: three
// times raw, from the code (the message, its opened JSON and the body it
// decodes to, the last two each three quarters of it), at most 16 MiB for a
// message at the broker's ceiling.
func bridgeWeight(raw []byte) int64 { return 3 * max(int64(len(raw)), 1) }

// hold takes raw's weight of the node's answer budget, waiting no longer than
// wait on the relay's clock, the round trip its sender allows before it sends
// it again.
func (rl *Relay) hold(ctx context.Context, raw []byte, wait time.Duration) (func(), error) {
	waitCtx, cancel := rl.time.WithTimeout(ctx, wait)
	defer cancel()
	release, err := rl.answers.Acquire(waitCtx, queue.AnswerBridge, bridgeWeight(raw))
	if err != nil {
		return nil, fmt.Errorf("httprelay: %w", err)
	}
	return release, nil
}
