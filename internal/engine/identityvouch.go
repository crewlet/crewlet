package engine

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A NODE THAT STOPS VOUCHING FOR ITS IDENTITY ROWS SAYS SO, as a move naming
// everyone.
//
// An identity applier halted on a record it cannot read (a key this node
// lacks, a bad signature, a recreated stream) or frozen behind an unreachable
// broker commits no batch, so [Engine.identityMoved] never hears the record
// meant to end an open socket. Its lag still grows ([progress.frozenFor]), and
// past [statelog.StallGrace] every identity read here answers unknown. So the
// crossing is the event: it closes every open socket for its reconnect's
// handshake to decide, once per crossing, re-armed on catching up. Not at the
// halt: inside the grace the guard still serves this node's rows. Seats are not
// named: contact routing is rebuilt from rows, and a stall wrote none.

// vouching is that watch. WHILE THE COPY IS OUT OF SERVICE it also says when to
// decide every open connection again (openchecks.go): as the copy goes out,
// every [openCheckEvery] after, at the crossing (the peers' rows still vouch, so
// nobody is dropped unread), and once as the copy comes back, its own applier
// announcing again from there.
type vouching struct {
	// lag is the identity log's lag as of an instant — the figure every
	// identity read on this node carries, [runningLog.lagAt].
	lag func(time.Time) time.Duration

	// out is whether the identity copy is out of service, without waiting
	// ([Engine.identityOut]).
	out func(context.Context) bool

	// moved is the credential listener's hand-off,
	// [Engine.identityMoved].
	moved func(iamdomain.Moved)

	// back is told as the copy comes back, before that move: nil tells nobody.
	back func()

	// stalled is whether the last observation found the lag past the grace,
	// wasOut whether it found the copy out, and round when the last round
	// began. Read and written by [vouching.run]'s goroutine alone.
	stalled, wasOut bool
	round           time.Time
}

// vouchInterval is how often [vouching] reads the identity log's lag: the
// figure crosses the grace on the wall clock, not at any event, so only a poll
// sees it, and the interval bounds how long past the guard's refusal an open
// socket is still served. A read is an atomic load and one mutex.
const vouchInterval = time.Second

// observe takes one reading at now and hands the listener a round where one is
// due, or a move naming everyone if it is the reading that crossed the grace.
// PAST, as every reader of the figure compares it ([session.RowStalled]): a lag
// of exactly the grace is still served.
func (v *vouching) observe(ctx context.Context, now time.Time) {
	stalled, out := v.lag(now) > statelog.StallGrace, v.out(ctx)
	crossed := stalled && !v.stalled
	switch {
	case out != v.wasOut, out && (crossed || now.Sub(v.round) >= openCheckEvery):
		v.round = now
		if !out && v.back != nil {
			v.back()
		}
		v.moved(iamdomain.Moved{Recheck: true})
	case crossed:
		v.moved(iamdomain.Moved{Everyone: true})
	}
	v.stalled, v.wasOut = stalled, out
}

// run observes every [vouchInterval] until ctx ends.
func (v *vouching) run(ctx context.Context) {
	tick := time.NewTicker(vouchInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			v.observe(ctx, now)
		}
	}
}

// identityVouching is the watch over this node's identity log, handing what it
// sees to e's credential listener. The lag is the running log's own
// ([core.openIAM] builds the identity reader with it), so it crosses at the
// instant every identity read here answers by.
func identityVouching(e *Engine, running *runningLog) *vouching {
	return &vouching{lag: running.lagAt, out: e.identityOut, moved: e.identityMoved,
		back: e.endedThrough.clear}
}
