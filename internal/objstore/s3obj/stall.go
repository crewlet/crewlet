package s3obj

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go/middleware"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/sockcount"
)

// stallSamples is how many times a write's socket is read inside one stall
// bound: TWELVE, so the stall is declared within a twelfth of the bound of the
// minute it is owed — 60 to 65 seconds — and a movement only the socket shows
// is dated at most five seconds late, which only ever favours the write.
//
// The cost is one ioctl per attempt in flight every five seconds, measured
// below the noise: thirty-two goroutines of HEADs on loopback ran 63.3–72.5 µs
// a HEAD without the watch and 65.3–77.6 with it, inside the runs' spread.
// Never a knob: there is nothing for an operator to trade.
const stallSamples = 12

// stallBound is the client's one stall bound: how long an attempt the bucket
// has stopped moving is let run ([watchedClient]), and how long a request the
// bucket answers with nothing but failures is asked again ([judge]) — ONE
// value, [objstore.Stall] in production, which the watches and the judge read
// alike, so a case that shortens one shortens both.
type stallBound struct {
	// stall is the bound itself: [objstore.Stall].
	stall time.Duration
	// sample is how often a watched attempt's socket is read: stall /
	// [stallSamples].
	sample time.Duration
}

// newStallBound is the stall bound d, sampled [stallSamples] times.
func newStallBound(d time.Duration) stallBound {
	return stallBound{stall: d, sample: d / stallSamples}
}

// stalled is an attempt the bucket stopped moving for the stall bound: it took
// no more of the request's body, acknowledged none of it at the node's socket
// and sent none of its answer ([watchedClient]).
//
// [objstore.ErrStalled] by errors.Is — the store failing, never a refusal —
// and given up at once by its KIND ([judge]): the bucket has held the request
// a whole bound without moving, which a minute of nothing but failures already
// meets, and asked again it would hold the person another minute.
type stalled struct {
	// took is how many of the body's bytes the transport took, and of the
	// body's length — -1 where the SDK did not say.
	took, of int64
	// answered is whether the bucket's answer had begun.
	answered bool
	// quiet is the bound the attempt went without moving.
	quiet time.Duration
}

func (e *stalled) Error() string {
	switch {
	case e.answered:
		return fmt.Sprintf("the bucket began its answer to this request and sent nothing more of it for %v", e.quiet)
	case e.of > 0 && e.took >= e.of:
		return fmt.Sprintf("the bucket took all %d bytes of this request's body and began no answer for %v",
			e.of, e.quiet)
	case e.took > 0 && e.of > 0:
		return fmt.Sprintf("the bucket took %d of this request's %d body bytes, then nothing more and no "+
			"answer, for %v", e.took, e.of, e.quiet)
	case e.took > 0:
		return fmt.Sprintf("the bucket took %d bytes of this request's body, then nothing more and no "+
			"answer, for %v", e.took, e.quiet)
	case e.of > 0:
		return fmt.Sprintf("the bucket took none of this request's %d body bytes and began no answer for %v",
			e.of, e.quiet)
	}
	return fmt.Sprintf("the bucket began no answer to this request for %v", e.quiet)
}

// Is reads a stall as [objstore.ErrStalled].
func (e *stalled) Is(target error) bool { return target == objstore.ErrStalled }

// isStalled reports whether err holds a [stalled], whatever wraps it.
func isStalled(err error) bool {
	_, ok := errors.AsType[*stalled](err)
	return ok
}

// watchedClient is the bucket's HTTP client, called once per ATTEMPT after
// the [gate]; an attempt that has not MOVED for the stall bound ends [stalled].
// Movement is counted at the transport, never estimated from a rate: the body
// read returning (time INSIDE it is the source's), the socket's
// unacked count changing between samples ([sockcount.Unacked]), a connection,
// headers, or an answer byte the SDK reads (not GetObject's: [objstore.Stall]
// bounds that). Body AND socket, since kernel buffers hide the bucket's pace
// from the body (a floor-rate 8 MiB put went 84 s between reads); the socket
// alone misses answers. An [sockcount.ErrUncountable] connection is left to its
// deadline. A bucket or proxy reading slower than its kernel took looks
// stopped; a slow NETWORK is never ended. HTTP/1.1 alone ([bucketClient]): over
// HTTP/2 a sibling's ack would hide a stalled stream.
type watchedClient struct {
	next  s3.HTTPClient
	bound *stallBound
	// now dates every movement and the bound's test of it: the client's
	// clock ([clock]), whose samples are still a wall timer's.
	now func() time.Time
	// live is how many attempts' watches are running.
	live atomic.Int64
}

// watching is next with every attempt watched under bound, on the clock now.
func watching(next s3.HTTPClient, bound *stallBound, now func() time.Time) *watchedClient {
	return &watchedClient{next: next, bound: bound, now: now}
}

// queues says whether an attempt can wait for a connection: next is a
// transport whose connections are capped, which reports the dial or the
// connection that ends the wait. A transport over no socket (a test's) never
// makes an attempt wait, and never reports one.
func (c *watchedClient) queues() bool {
	h, ok := c.next.(*http.Client)
	if !ok {
		return false
	}
	t, ok := h.Transport.(*http.Transport)
	return ok && t.MaxConnsPerHost > 0
}

// Do implements [s3.HTTPClient]: one attempt, watched.
func (c *watchedClient) Do(req *http.Request) (*http.Response, error) {
	parent := req.Context()
	ctx, cancel := context.WithCancelCause(parent)
	w := &watch{
		client: c,
		parent: parent,
		cancel: cancel,
		stall:  c.bound.stall,
		sample: c.bound.sample,
		of:     req.ContentLength,
		now:    c.now,
		last:   c.now(),
	}
	w.record, _ = middleware.GetStackValue(parent, requestKey{}).(*request)
	if w.record != nil {
		w.record.attemptBegins()
	}
	switch {
	case req.Body == nil || req.Body == http.NoBody:
		w.of = 0
	case req.ContentLength == 0:
		// A BODY OF NO DECLARED LENGTH, as net/http reads a request's zero
		// beside a body.
		w.of = -1
	}
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		ConnectStart:   w.dialing,
		GotConn:        w.gotConn,
		Got100Continue: w.moved,
	})
	req = req.WithContext(ctx)
	if w.of != 0 {
		req.Body = &watchedBody{ReadCloser: req.Body, w: w}
		if get := req.GetBody; get != nil {
			// A BODY THE TRANSPORT SENDS AGAIN on a second connection is
			// the same attempt's, and watched as it is.
			req.GetBody = func() (io.ReadCloser, error) {
				body, err := get()
				if err != nil {
					return nil, err
				}
				return &watchedBody{ReadCloser: body, w: w}, nil
			}
		}
	}
	c.live.Add(1)
	w.mu.Lock()
	// WAITING ITS TURN until the transport dials for it or hands it a
	// connection: past the reach's cap ([bucketClient]) a request queues, and
	// a queue is no bucket stopping ([objstore.WaitingTurn]).
	if c.queues() {
		w.queued, w.turn = true, objstore.WaitingTurn(parent)
	}
	w.timer = time.AfterFunc(w.sample, w.tick)
	w.mu.Unlock()

	res, err := c.next.Do(req)

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.fired != nil {
		// ENDED BY THE WATCH: whatever the transport answered once the
		// attempt's context was cancelled is that cancellation, and the
		// attempt is the stall. An answer that crossed the cancellation is
		// the stall too — its body would read nothing but the cancellation.
		if res != nil {
			_ = res.Body.Close()
		}
		return nil, w.fired
	}
	if err != nil {
		w.endLocked()
		cancel(nil)
		return nil, err
	}
	w.last, w.answered = w.now(), true
	switch {
	case middleware.GetOperationName(parent) == "GetObject":
		// ITS BODY IS THE STORE'S TO WATCH, at its reader's pace: the
		// watch ends at the headers, the attempt's context at the body's
		// Close, since the body is read under it.
		w.endLocked()
		res.Body = &closingBody{ReadCloser: res.Body, cancel: cancel}
	case res.Body == nil || res.Body == http.NoBody:
		w.endLocked()
		cancel(nil)
	default:
		res.Body = &watchedAnswer{ReadCloser: res.Body, w: w}
	}
	return res, nil
}

// watch is one attempt's: its last movement, and the timer that samples its
// socket and ends it once it has gone the bound without moving.
//
// EVERY MOVEMENT IS RECORDED, AND THE STALL DECIDED AND THE CANCELLATION
// ISSUED, UNDER mu, the decision re-reading the last movement at that
// instant: the timer is a sample, never a deadline fixed when the attempt
// began, so a body byte taken or an answer arriving just before the decision
// is seen by it.
type watch struct {
	client *watchedClient
	// parent is the attempt's own context — the request's deadline and its
	// caller — and cancel ends the child the transport runs under.
	parent context.Context
	cancel context.CancelCauseFunc
	stall  time.Duration
	sample time.Duration
	now    func() time.Time
	// record is the request the attempt belongs to, where how long the
	// attempt had been quiet is left when its own context ends it in flight
	// ([request.quiet]); nil outside an operation.
	record *request

	mu sync.Mutex
	// last is the attempt's last movement.
	last time.Time
	// reading is how many reads of the request's body are in progress:
	// the body's source's time, never the bucket's.
	reading int
	// conn is the connection the transport handed the attempt, and count
	// its unacknowledged bytes at the last sample — counted is false until
	// a sample has read it; blind is a connection whose count cannot be
	// read at all.
	conn    net.Conn
	count   int
	counted bool
	blind   bool
	// took is how many bytes of the body the transport took, and of the
	// body's length (-1 unknown, 0 none).
	took, of int64
	// answered is whether the answer's headers arrived.
	answered bool
	timer    *time.Timer
	// ended is whether the watch has ended; fired the stall that ended it.
	ended bool
	fired *stalled
	// queued is whether the attempt still waits for a connection, and turn
	// ends its wait as the read's ([objstore.WaitingTurn]).
	queued bool
	turn   func()
}

// gotConn takes the connection the transport handed the attempt — a second
// one where an idle connection it chose was closed under it — and its count's
// baseline, so one socket's count is never compared with another's.
func (w *watch) gotConn(info httptrace.GotConnInfo) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.dequeueLocked()
	w.last = w.now()
	w.conn, w.counted, w.blind = info.Conn, false, false
	switch n, err := sockcount.Unacked(info.Conn); {
	case errors.Is(err, sockcount.ErrUncountable):
		w.blind = true
	case err == nil:
		w.count, w.counted = n, true
	}
}

// dialing ends the attempt's wait for a turn once the transport dials for it:
// from here the bucket's network is what it waits on.
func (w *watch) dialing(string, string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.dequeueLocked()
}

// dequeueLocked ends the attempt's wait for a connection, its quiet counted
// from now.
func (w *watch) dequeueLocked() {
	if !w.queued {
		return
	}
	w.queued, w.last = false, w.now()
	w.turn()
}

// moved records a movement the transport saw.
func (w *watch) moved() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.last = w.now()
}

// tick samples the attempt's socket and ends an attempt that has not moved for
// the bound — unless a read of its body is in progress, its connection cannot
// be counted, or it still waits for a connection — and otherwise samples again
// a sample later.
func (w *watch) tick() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ended {
		return
	}
	if w.parent.Err() != nil {
		// ITS OWN DEADLINE OR ITS CALLER ended the attempt, which the
		// transport answers as that; a watch has nothing left to watch.
		w.endLocked()
		return
	}
	if w.queued {
		w.timer.Reset(w.sample)
		return
	}
	now := w.now()
	if w.conn != nil && !w.blind {
		if n, err := sockcount.Unacked(w.conn); err == nil {
			if w.counted && n != w.count {
				w.last = now
			}
			w.count, w.counted = n, true
		}
	}
	if w.reading == 0 && !w.blind && now.Sub(w.last) >= w.stall {
		w.fired = &stalled{took: w.took, of: w.of, answered: w.answered, quiet: w.stall}
		w.endLocked()
		w.cancel(w.fired)
		return
	}
	w.timer.Reset(w.sample)
}

// endLocked ends the watch. Where the attempt's OWN CONTEXT ended it in flight
// — its deadline or its caller, before the watch had — how long it had then
// moved nothing is left in its request's record ([request.quiet]), measured
// at the deadline or the budget's end itself where it has one, since the transport's error or a
// sample may notice the deadline a little after it came. An attempt that
// ended any other way leaves nothing: one answered moved, and one the watch
// ended is the stall.
func (w *watch) endLocked() {
	if w.ended {
		return
	}
	w.ended = true
	if w.queued {
		w.queued = false
		w.turn()
	}
	if w.timer != nil {
		w.timer.Stop()
	}
	w.client.live.Add(-1)
	if w.record != nil && w.fired == nil && w.parent.Err() != nil {
		end := w.now()
		if deadline, ok := w.parent.Deadline(); ok && deadline.Before(end) {
			end = deadline
		}
		if spent, ok := objstore.SpentAt(w.parent); ok && spent.Before(end) {
			end = spent
		}
		w.record.endedInFlight(max(end.Sub(w.last), 0))
	}
}

// watchedBody is a request's body as the transport reads it: every read a
// movement, and the time inside one never the bucket's.
type watchedBody struct {
	io.ReadCloser
	w *watch
}

func (b *watchedBody) Read(p []byte) (int, error) {
	b.w.mu.Lock()
	b.w.reading++
	b.w.mu.Unlock()
	n, err := b.ReadCloser.Read(p)
	b.w.mu.Lock()
	b.w.reading--
	b.w.took += int64(n)
	b.w.last = b.w.now()
	b.w.mu.Unlock()
	return n, err
}

// watchedAnswer is an answer the SDK reads itself: every byte of it a
// movement, and its watch ended at its end or its first error as well as at
// its Close, since from there the bucket has nothing left to send. The SDK
// reads past that end: its 200-error check reads the answer first, and the
// deserializer reads it again. net/http answers such a read with the end
// again, whatever became of the attempt's context.
type watchedAnswer struct {
	io.ReadCloser
	w *watch
}

func (a *watchedAnswer) Read(p []byte) (int, error) {
	n, err := a.ReadCloser.Read(p)
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	if a.w.fired != nil && err != nil && !errors.Is(err, io.EOF) {
		// THE WATCH ENDED IT: the read failed on the cancellation, which
		// is the stall.
		return n, a.w.fired
	}
	if n > 0 {
		a.w.last = a.w.now()
	}
	if err != nil {
		a.w.endLocked()
		if a.w.fired == nil {
			a.w.cancel(nil)
		}
	}
	return n, err
}

func (a *watchedAnswer) Close() error {
	err := a.ReadCloser.Close()
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	a.w.endLocked()
	if a.w.fired == nil {
		a.w.cancel(nil)
	}
	return err
}

// closingBody is a GetObject's answer, its attempt's context ended at its
// Close.
type closingBody struct {
	io.ReadCloser
	cancel context.CancelCauseFunc
}

func (b *closingBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel(nil)
	return err
}
