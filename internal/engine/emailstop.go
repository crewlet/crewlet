package engine

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
)

// THE STOP OF EMAIL, KEPT BY EVERY NODE. An administrator or a restore writes it in the
// coordination store ([coord.EmailStops]), and each node watches that one record, as it does
// the company's hold, so that a stop is in force everywhere a moment later, with no apply.
// Before the first answer a node says that it hasn't read it, which is no email
// ([Engine.emailOn]). A watch that ends keeps what it read: a store that is away for a
// moment lifts no stop, and sets none.

// emailStop is this node's copy of the stop.
type emailStop struct {
	mu sync.Mutex
	// known is whether a complete answer has ever arrived; stop is that answer, nil
	// where nobody stopped email.
	known bool
	stop  *coord.EmailStop

	watch *loop
}

// emailStopped is this node's copy of the stop, nil where none stands, and whether the
// copy has ever been complete.
func (e *Engine) emailStopped() (*coord.EmailStop, bool) {
	e.email.stop.mu.Lock()
	defer e.email.stop.mu.Unlock()
	return e.email.stop.stop, e.email.stop.known
}

// watchEmailStop keeps this node's copy current until [Engine.leaveEmailStop].
func (e *Engine) watchEmailStop(ctx context.Context) {
	attempt := 0
	e.email.stop.watch = startLoop(ctx, sleep, func(ctx context.Context) time.Duration {
		attempt++
		if e.hearEmailStop(ctx) {
			attempt = 1
		}
		return backoff.Doubling(attempt, seatPauseRewatchBase, seatPauseRewatchCeiling)
	})
}

// leaveEmailStop ends the watch and waits for it.
func (e *Engine) leaveEmailStop() {
	if w := e.email.stop.watch; w != nil {
		w.stop()
	}
}

// hearEmailStop runs one watch to its end, reporting whether it gave a complete answer.
func (e *Engine) hearEmailStop(ctx context.Context) bool {
	updates, err := e.backends.Fleet.WatchEmailStop(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.WarnContext(ctx, "email_stop_watch_failed", "error", err,
				"detail", "this node keeps what it last read of the stop of email and watches again")
		}
		return false
	}
	current := false
	var stop *coord.EmailStop
	for u := range updates {
		if u.Current {
			current = true
		} else {
			stop = u.Stop
		}
		if current {
			e.adoptEmailStop(ctx, stop)
		}
	}
	if ctx.Err() == nil {
		log.WarnContext(ctx, "email_stop_watch_ended",
			"detail", "the watch stopped hearing the store; this node keeps what it last read of the stop of email")
	}
	return current
}

// readEmailStop takes the stop off the store into this node's copy, which every look at the log of emails has it do
// ([stateLog.lookAt]). What the watch hears between the two is newer than what was read, so then it is read again.
func (e *Engine) readEmailStop(ctx context.Context) error {
	for {
		was, known := e.emailStopped()
		stop, stands, err := e.backends.Fleet.EmailStop(ctx)
		if err != nil {
			return fmt.Errorf("engine: read the stop of email: %w", err)
		}
		var read *coord.EmailStop
		if stands {
			read = &stop
		}
		if known && stands == (was != nil) && (was == nil || *was == stop) || e.swapEmailStop(ctx, was, read) {
			return nil
		}
	}
}

// adoptEmailStop takes stop as how it stands, whatever the copy says.
func (e *Engine) adoptEmailStop(ctx context.Context, stop *coord.EmailStop) {
	for {
		if was, _ := e.emailStopped(); e.swapEmailStop(ctx, was, stop) {
			return
		}
	}
}

// swapEmailStop puts stop in the place of was, if that is still what the copy says, and has everything that runs because of
// email look again. It answers whether it did.
func (e *Engine) swapEmailStop(ctx context.Context, was, stop *coord.EmailStop) bool {
	s := &e.email.stop
	s.mu.Lock()
	same := s.stop == was
	if same {
		s.stop, s.known = stop, true
	}
	s.mu.Unlock()
	if !same {
		return false
	}
	switch {
	case stop != nil && (was == nil || was.Version != stop.Version):
		// A PERSON'S REASON IS THEIR WORDS and stays out of the log; the engine's own,
		// after a restore, says there too what to look at before it is lifted.
		detail := "this node takes, checks and sends no email until somebody lifts the stop"
		if stop.ByKind == iam.ActorSystem {
			detail += ". " + stop.Reason
		}
		log.WarnContext(ctx, "email_stopped", "by", stop.By, "by_kind", string(stop.ByKind),
			"operator_id", stop.OperatorID, "at", rfc3339(stop.At), "detail", detail)
	case stop == nil && was != nil:
		log.InfoContext(ctx, "email_stop_lifted",
			"detail", "whether the company has email is what its settings say again")
	}
	e.kickEmail()
	return true
}
