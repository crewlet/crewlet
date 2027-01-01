package kv

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// gateView is the protocol gate's view of the seat lease bucket: a WATCH that
// keeps the newest record of every key of a class [coord.ProtocolGateCounts]
// counts, indexed by protocol, made exact by a BARRIER. Before a gate is
// judged, [Store.streamEnd] reads the bucket's last sequence and clock from
// the stream leader and the gate waits until the view has consumed through it
// with no revision skipped above what it had applied when the read began, so it
// sees what a certified listing would.
// A listing per claim costs a function of the leases held, and the cheaper
// shapes break the gate (package doc, "The protocol gate's view").
// It runs only while this node judges gates, stopping [gateViewIdle] after the
// last. A gate that finds it over, or reading the copy of a member that leads no
// more, begins it anew; one whose time ends before the view is exact is UNKNOWN.
type gateView struct {
	s *Store

	mu sync.Mutex
	// run is the running watch and everything it has taken in, nil while
	// the view is stopped. Each start is a new run, so a goroutine of a
	// run that was stopped cannot write into the one that replaced it.
	run *gateRun
	// lastUse is the last time a gate was judged, which is what the idle
	// stop measures from.
	lastUse time.Time
	idle    *time.Timer
	// closed is that no run begins any more ([gateView.close]), and runs are the goroutines of all that did.
	closed bool
	runs   sync.WaitGroup
}

// gateMark is how far a run is.
type gateMark struct {
	// open is whether its watch has begun.
	open bool
	// applied is the highest stream sequence of the bucket this run has
	// taken in, whatever class its message was, and appliedAt that message's
	// instant.
	applied   uint64
	appliedAt time.Time
}

// gateRun is one start of the view: its watch and what the watch has taken
// in. Every field but stop is guarded by the view's mutex.
type gateRun struct {
	gateMark
	// records is the newest record of every key of a counted class in the
	// seat lease bucket, as far as applied reaches. A key whose newest
	// message is a delete or purge marker, or a tombstone (no owner), or
	// whose class the gate does not count, holds nothing a gate judges and
	// is not kept.
	records map[string]entry
	// byProtocol indexes records by the protocol the gate judges, so the
	// gate never iterates the current build's leases: it reads the
	// protocols BELOW the claim's.
	byProtocol map[int]map[string]struct{}
	// skipped is the highest sequence the watch passed without delivering:
	// a message removed before the walk reached it, which a later write of
	// its key may have replaced past a barrier's target ([gateView.settle]).
	skipped uint64
	// advanced is closed and replaced whenever applied moves or the run
	// fails, so a barrier waits on it rather than polling.
	advanced chan struct{}
	// under is the lead whose copy the watch reads, none where nobody says.
	under jsapi.Reign
	// failed is why the run is over: the last word of its goroutine, unless somebody ended the run before.
	failed error

	stop context.CancelFunc
}

// gateViewIdle is how long the view keeps running after the last gate it
// judged: twelve of the seat sweep's five-second passes, so a converging node
// keeps one view across its passes rather than reloading the bucket each one,
// while a node that has stopped claiming stops receiving the fleet's lease
// writes, the view's whole standing cost.
const gateViewIdle = time.Minute

func newGateView(s *Store) *gateView {
	return &gateView{s: s}
}

// blocked reports whether any live presence or seat lease is held at a
// protocol below protocol — the protocol gate's predicate, judged exactly
// (see [gateView]).
func (v *gateView) blocked(ctx context.Context, protocol int) (blocked bool, err error) {
	err = v.settle(ctx, func(run *gateRun, clk gateClock) {
		for p, keys := range run.byProtocol {
			if p < protocol && run.anyLive(keys, clk) {
				blocked = true
				return
			}
		}
	})
	return blocked, err
}

// floor is the lowest protocol among the live leases the gate counts, and
// whether there were any — the same records [gateView.blocked] judges, so a
// floor read after a refusal names the lease that refused it.
func (v *gateView) floor(ctx context.Context) (floor int, found bool, err error) {
	err = v.settle(ctx, func(run *gateRun, clk gateClock) {
		for p, keys := range run.byProtocol {
			if (!found || p < floor) && run.anyLive(keys, clk) {
				floor, found = p, true
			}
		}
	})
	return floor, found, err
}

// anyLive reports whether any of keys is a record the gate counts as held,
// dropping the ones whose deadline has passed: a record past its deadline is
// never held again — a renew is a new message — so the sets the gate
// iterates stay the size of what is live. Held under the view's mutex.
func (r *gateRun) anyLive(keys map[string]struct{}, clk gateClock) bool {
	for k := range keys {
		e, ok := r.records[k]
		if !ok {
			delete(keys, k)
			continue
		}
		if clk.live(e) {
			return true
		}
		r.forget(k)
	}
	return false
}

// gateClock is the bucket's clock, read by the barrier with the sequence.
type gateClock time.Time

// live is the gate's "held": a record naming an owner whose deadline, on its
// own bucket's clock, has not passed.
//
// By the DEADLINE even on the seat lease bucket, where [Store.held] reads a
// record taken at the bucket's full age as live while readable: the bucket
// reaps it at that deadline, and a view, which learns of writes but never of
// expiries, would keep it for ever. A claiming record (epoch 0) is held.
func (c gateClock) live(e entry) bool {
	return e.value.Owner != "" && e.created.Add(e.value.ttl()).After(time.Time(c))
}

// settle is the barrier: it reads the seat lease bucket's last sequence and
// clock from its stream leader, waits until the view has taken in every message
// through that, and has judge read the view by that clock.
//
// The watch walks the stream by sequence and passes over a message already
// removed, so a record a later write replaced before the walk reached it is
// never delivered, and that write may lie past the target. Reaching the target
// is exact only when nothing above what the view had applied before the read
// was skipped; otherwise the barrier reads the leader again.
//
// A CALLER WITH NO DEADLINE waits as long as one that has a cluster make a
// consumer ([jsprovision.MakeOwn]), since the view may be yet to have its own.
func (v *gateView) settle(ctx context.Context, judge func(*gateRun, gateClock)) error {
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, jsprovision.AskTerm(true))
		defer cancel()
	}
	for rests := 0; ; {
		run := v.ensure(ctx)
		if run == nil {
			return unavailable("judge the protocol gate", errors.New("this node's store is closed"))
		}
		v.mu.Lock()
		was := run.gateMark
		v.mu.Unlock()
		end, err := v.s.streamEnd(ctx, v.s.leases)
		if err != nil {
			return err
		}
		judged, why := v.reach(ctx, run, was, end, judge)
		switch {
		case judged:
			return nil
		case why == nil:
			continue
		case errors.Is(why, errNotBegun): // Which had its own time, and the broker's no ends it at once.
			return unavailable("judge the protocol gate", why)
		}
		rests++
		rest := time.NewTimer(backoff.Doubling(rests, askAgainFirst, askAgainMost))
		select {
		case <-rest.C:
		case <-ctx.Done():
			rest.Stop()
			return unavailable("judge the protocol gate", fmt.Errorf("%w: %w", why, ctx.Err()))
		}
	}
}

// errNotBegun is a run whose watch could not begin.
var errNotBegun = errors.New("the view could not begin")

// The rests before the leader is asked again where the view couldn't be told by its word: from
// what it takes to apply a write that is committed, some milliseconds, up to the tenth of a second
// that a read of the leader's rests between its tries (internal/jsapi's betweenTries).
const (
	askAgainFirst = 10 * time.Millisecond
	askAgainMost  = 100 * time.Millisecond
)

// reach waits until run has taken in every message through end, by the word of the leader, and has judge read it
// then: not where it skipped one above was, how far it was before that word was asked for. why is what else keeps
// it from that, for as long as the leader says no more or the run is over.
func (v *gateView) reach(ctx context.Context, run *gateRun, was gateMark, end streamEnd, judge func(*gateRun, gateClock)) (judged bool, why error) {
	for {
		judged, more, why := v.look(run, was, end, judge)
		if more == nil {
			return judged, why
		}
		select {
		case <-more:
		case <-ctx.Done():
			return false, fmt.Errorf("the view did not catch up with %s's last write", v.s.leases.kv.Bucket())
		}
	}
}

// look is one look of [gateView.reach] at the run. more, where it isn't nil, is told of what the run takes in next.
//
// IT IS JUDGED BEFORE IT TAKES IN MORE, under the one lock: the next message may be one lease's release, past the
// taking of another that was skipped since that one was renewed, and the view shows neither then.
//
// NOTHING IS JUDGED BY A WORD THAT KNOWS LESS THAN THE VIEW. A leader that is yet to apply a write it committed
// says so for a moment. A bucket that came back from an older copy says so until others wrote past the view, and
// need not hold what that has: its watch went with the broker ([jsapi.Leader.Follow]), and ends the run. One that
// came back with no lease in it, or lost them all to age, is judged at once, by the deadlines the view has.
//
// NOR BY A VIEW OF ANOTHER'S COPY than the one that leads now, which may stand still: that ends the run at once. A
// run that began since the word was asked for may be the newer of the two, and is held against another word.
func (v *gateView) look(run *gateRun, was gateMark, end streamEnd, judge func(*gateRun, gateClock)) (judged bool, more <-chan struct{}, why error) {
	bucket := v.s.leases.kv.Bucket()
	v.mu.Lock()
	defer v.mu.Unlock()
	others := run.open && run.under != (jsapi.Reign{}) && run.under != end.under
	if others && was.open {
		v.fail(run, fmt.Errorf("the view reads %s on %s, and %s leads it now", bucket, run.under.Leader, end.under.Leader))
	}
	switch {
	case run.failed != nil:
		return false, nil, run.failed
	case others:
		return false, nil, fmt.Errorf("the view began to read %s on %s, and it was %s that said where it ends", bucket, run.under.Leader, end.under.Leader)
	case end.last != 0 && (end.last < was.applied || end.last == was.applied && !end.written.Equal(was.appliedAt)):
		return false, nil, fmt.Errorf("%s ends at %d by its leader's word, and this node has seen other messages there, up to %d", bucket, end.last, was.applied)
	case !run.open || run.applied < end.last:
		return false, run.advanced, nil
	case run.skipped > was.applied:
		return false, nil, nil
	}
	judge(run, gateClock(end.at))
	return true, nil, nil
}

// ensure is the view's run: the one there is, or a new one where there is none or it is over, and none once the
// view is closed. It marks the use the idle stop measures from.
//
// A NEW ONE BEGINS ITS WATCH BY ITSELF, which can take a metadata write's term where nobody leads: no gate waits
// for that past its own time or holds up another, and the next goes on with what one that gave up had begun. The
// watch OUTLIVES the gate that starts it, ended by the idle stop or Close, so it takes the caller's context
// without its cancellation.
func (v *gateView) ensure(ctx context.Context) *gateRun {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.lastUse = time.Now()
	switch {
	case v.closed:
		return nil
	case v.run != nil && v.run.failed == nil:
		return v.run
	}
	v.halt()
	ctx, stop := context.WithCancel(context.WithoutCancel(ctx))
	run := &gateRun{
		records:    map[string]entry{},
		byProtocol: map[int]map[string]struct{}{},
		advanced:   make(chan struct{}),
		stop:       stop,
	}
	v.run = run
	v.runs.Go(func() {
		why := v.consume(ctx, run, v.s.leases)
		v.mu.Lock()
		defer v.mu.Unlock()
		v.fail(run, why)
	})
	if v.idle == nil {
		v.idle = time.AfterFunc(gateViewIdle, v.stopIfIdle)
	} else {
		v.idle.Reset(gateViewIdle)
	}
	return run
}

// consume applies the bucket's watch to run until it ends, and answers with what.
func (v *gateView) consume(ctx context.Context, run *gateRun, l *lane) error {
	//metaterm:bound a settled bucket's own watch, whose create waits the ask term (settledBucket.watch)
	w, err := l.list.WatchAll(ctx)
	if err != nil {
		return fmt.Errorf("%w: watch %s: %w", errNotBegun, l.kv.Bucket(), err)
	}
	v.mu.Lock()
	if of, says := w.(interface{ under() jsapi.Reign }); says {
		run.under = of.under()
	}
	run.open = true
	run.tell()
	v.mu.Unlock()
	for kve := range w.Updates() {
		if kve != nil { // The end of the first answer, which the barrier does not go by.
			v.apply(ctx, run, l, kve)
		}
	}
	return fmt.Errorf("the watch of %s ended", l.kv.Bucket())
}

// fail ends run for why, if nothing has yet: every gate waiting on it hears so, and the next begins
// another. Held under the view's mutex.
func (v *gateView) fail(run *gateRun, why error) {
	if run.failed != nil {
		return
	}
	run.failed = why
	run.stop()
	run.tell()
}

// tell wakes every gate that waits on r. Held under the view's mutex.
func (r *gateRun) tell() {
	close(r.advanced)
	r.advanced = make(chan struct{})
}

// apply takes one message of the bucket into a run. Every message advances
// the run, whatever its class, because the barrier waits on the bucket's
// sequence; only a live-owner record of a class the gate counts is kept.
func (v *gateView) apply(ctx context.Context, run *gateRun, l *lane, kve jetstream.KeyValueEntry) {
	k := kve.Key()
	var (
		e    entry
		keep bool
	)
	if kve.Operation() == jetstream.KeyValuePut {
		var ok bool
		if e, ok = decodeEntry(kve, l); !ok {
			// Skipped as every listing skips one, and loudly: it names
			// nothing a gate can judge.
			log.WarnContext(ctx, "coord_kv_undecodable_record", "bucket", l.kv.Bucket(), "key", kve.Key())
		}
		keep = ok && e.value.Owner != "" && coord.ProtocolGateCounts(e.resource)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if ctx.Err() != nil {
		// The run was stopped; what it held is gone.
		return
	}
	run.forget(k)
	if keep {
		run.records[k] = e
		p := e.value.Protocol
		if run.byProtocol[p] == nil {
			run.byProtocol[p] = map[string]struct{}{}
		}
		run.byProtocol[p][k] = struct{}{}
	}
	if r := kve.Revision(); r > run.applied {
		if r > run.applied+1 {
			run.skipped = r - 1
		}
		run.applied, run.appliedAt = r, kve.Created()
		run.tell()
	}
}

// forget removes one key from a run and its indexes. Held under the view's
// mutex.
func (r *gateRun) forget(k string) {
	e, ok := r.records[k]
	if !ok {
		return
	}
	delete(r.records, k)
	p := e.value.Protocol
	if keys := r.byProtocol[p]; keys != nil {
		delete(keys, k)
		if len(keys) == 0 {
			delete(r.byProtocol, p)
		}
	}
}

// stopIfIdle stops the watch when no gate has been judged for gateViewIdle,
// and otherwise re-arms for the rest of the interval.
func (v *gateView) stopIfIdle() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.run == nil {
		return
	}
	if rest := gateViewIdle - time.Since(v.lastUse); rest > 0 {
		v.idle.Reset(rest)
		return
	}
	v.halt()
}

// close stops the view for good and waits for the goroutines of every run, the ones before this one too.
func (v *gateView) close() {
	v.mu.Lock()
	v.closed = true
	if v.idle != nil {
		v.idle.Stop()
	}
	v.halt()
	v.mu.Unlock()
	v.runs.Wait()
}

// halt stops the running watch, if any. The run is dropped with it: a view
// that is not running learns of no write, so nothing it held could be
// trusted when it starts again. Held under the view's mutex.
func (v *gateView) halt() {
	if v.run == nil {
		return
	}
	v.run.stop()
	v.run = nil
}

// streamEnd is where a lease bucket ends: its last message, zero for none, that
// one's instant, and the clock and the lead of who said so.
type streamEnd struct {
	last        uint64
	written, at time.Time
	under       jsapi.Reign
}

// streamEnd reads a lease bucket's end and clock from its stream
// LEADER, in one request: the barrier's target, and the store's own clock
// every deadline is judged against ([Store.storeNow]). Never a member's own copy,
// which [leaderInfo] asks past: a barrier short of the quorum's last write would
// let a gate pass a record the quorum holds. An empty bucket has nothing to wait
// for.
func (s *Store) streamEnd(ctx context.Context, l *lane) (streamEnd, error) {
	info, err := leaderInfo(ctx, s.view, l.stream)
	if err != nil {
		return streamEnd{}, unavailable("read "+l.kv.Bucket()+"'s last write", err)
	}
	if info.TimeStamp.IsZero() {
		return streamEnd{}, fmt.Errorf("%w: the broker did not report %s's stream state",
			coord.ErrUnavailable, l.kv.Bucket())
	}
	end := streamEnd{at: info.TimeStamp.UTC(), under: jsapi.ReignOf(info)}
	if info.State.Msgs > 0 {
		end.last, end.written = info.State.LastSeq, info.State.LastTime
	}
	return end, nil
}

// Close stops what the store runs in the background — the gate's view of the
// seat lease bucket — and waits for it. The store judges no gate after it.
func (s *Store) Close() {
	s.gate.close()
}
