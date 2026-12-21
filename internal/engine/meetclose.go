package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/maintenance"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A meet closes four ways: a seat's close with its outcome ([meetDesk.Close]),
// its messages spent ([Engine.sendMeet]), nothing said in it for
// [meet.IdleClose] ([meetSweep]), and fewer than two seats left in it
// ([Engine.leaveMeetIf]). Each is the engine's closing word and the close in
// ONE write, the word delivered after it, so every other run still in the meet
// hears the close: a held wait returns it, a parked run is carried on by it,
// and a note of it takes the meet off the run's row
// (docs/concepts/event-system.md, "A meet's message reaches a run").

// closeWithWord is next with the engine's closing word numbered and the meet
// closed by by (empty: the engine) for why, inside the [meet.Store.Update]
// that decides the close: the word's seq and the close's row, for
// [Engine.sayClosed] once the write lands.
func closeWithWord(next meet.Meet, by string, why meet.CloseReason, at time.Time) (meet.Meet, int,
	types.MeetClosed, error) {

	next, seq, err := next.Send("", nil, false, true, at)
	if err != nil {
		return meet.Meet{}, 0, types.MeetClosed{}, err
	}
	next, closed, err := next.Close(by, why, at)
	return next, seq, closed, err
}

// sayClosed publishes the closing word seq of final, text, and the close's row
// as by wrote it (the zero writer: the engine), and delivers the word to every
// participant joined in it but by's, which closed it and knows.
func (e *Engine) sayClosed(ctx context.Context, by meetWriter, final meet.Meet, seq int, text string,
	closed types.MeetClosed) error {

	word := final.Message(seq, "", "", nil, text, false, true)
	wordRow := meet.MessageSent(final.ID, seq, "", nil, text, false, true)
	e.publishMeetRow(ctx, meetWriter{}, &wordRow)
	e.publishMeetRow(ctx, by, &closed)
	rest, _ := meetAddressees(final, by.key(), nil)
	return e.deliverMeet(ctx, final, word, meetWriter{}, rest)
}

// meetLastLeftWord is the engine's closing word to the one participant a leave
// left in a meet: who left (by key), why, and that the meet closed.
func meetLastLeftWord(key string, why meet.Reason) string {
	return meetLeftWord(key, why) + " Nobody else is left in this meet, so the engine closed it. The caller " +
		"writes the outcome where the work lives."
}

// meetIdleWord is the engine's closing word on a meet nobody spoke in for
// [meet.IdleClose].
var meetIdleWord = fmt.Sprintf("Nothing was said in this meet for %s, so the engine closed it. The caller "+
	"writes the outcome where the work lives.", idleSaid(meet.IdleClose))

// idleSaid says d as a person reads it: in whole hours where it is some.
func idleSaid(d time.Duration) string {
	switch {
	case d == time.Hour:
		return "an hour"
	case d > 0 && d%time.Hour == 0:
		return fmt.Sprintf("%d hours", d/time.Hour)
	}
	return d.String()
}

// meetSweep is the maintenance duty's side of the meets ([maintenance.Meets]):
// the idle close and the purge of closed meets past [meet.Retention].
type meetSweep struct{ e *Engine }

var _ maintenance.Meets = meetSweep{}

// SweepIdle closes, idle, every open meet whose last message came before
// cutoff, but one a seat in it works on: a joined seat's run holds its slot and
// waits on nothing ([Engine.runSpeaks]), so it may still speak, and the meet is
// left for its word. It answers how many it closed; a meet whose record or
// close failed is the next tick's, and its error is the sweep's.
func (s meetSweep) SweepIdle(ctx context.Context, cutoff time.Time) (int, error) {
	open, err := s.e.meets.OpenMeets(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, m := range open {
		if !m.LastAt.Before(cutoff) || s.e.meetWorks(ctx, m) {
			continue
		}
		closed, err := s.e.closeIdleMeet(ctx, m.ID, cutoff)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if closed {
			n++
		}
	}
	return n, errors.Join(errs...)
}

// Purge deletes every meet closed before cutoff ([meet.Store.Purge]).
func (s meetSweep) Purge(ctx context.Context, cutoff time.Time) (int64, error) {
	return s.e.meets.Purge(ctx, cutoff)
}

// closeIdleMeet closes meet id, idle, with the engine's word, where it is still
// open and nobody has spoken in it since cutoff: decided again in the write, so
// a message numbered after the sweep read the meet keeps it open.
func (e *Engine) closeIdleMeet(ctx context.Context, id uuid.UUID, cutoff time.Time) (bool, error) {
	var (
		seq    int
		closed types.MeetClosed
	)
	at := e.runSteers.now().UTC()
	final, err := e.meets.Update(ctx, id, func(m meet.Meet) (meet.Meet, error) {
		if !m.Open() || !m.LastAt.Before(cutoff) {
			return m, meet.ErrNoChange
		}
		next, n, row, err := closeWithWord(m, "", meet.CloseIdle, at)
		seq, closed = n, row
		return next, err
	})
	switch {
	case errors.Is(err, meet.ErrNoChange), errors.Is(err, meet.ErrNoMeet):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("engine: closing idle meet %s: %w", id, err)
	}
	if err := e.sayClosed(ctx, meetWriter{}, final, seq, meetIdleWord, closed); err != nil {
		log.WarnContext(ctx, "meet_word_unsent", "meet", id.String(), "error", err.Error())
	}
	return true, nil
}

// meetWorks reports whether a seat joined in m works on: its run may speak.
func (e *Engine) meetWorks(ctx context.Context, m meet.Meet) bool {
	return slices.ContainsFunc(m.Participants, func(p meet.Participant) bool {
		return p.State == meet.StateJoined && e.runSpeaks(ctx, p)
	})
}

// runSpeaks reports whether p's run may say something in its meet unasked: its
// row holds a slot of its seat and waits on nothing, neither a run nor a meet.
// A turn the meet started with no row yet is starting, so it may; a joined
// run whose row is gone ended, so it may not. A place naming no run, or a row
// this node could not read, may: nothing is refused or closed on a silence.
func (e *Engine) runSpeaks(ctx context.Context, p meet.Participant) bool {
	if p.TurnID == "" {
		return true
	}
	run, found, err := e.runSteers.store.Get(ctx, p.TurnID)
	switch {
	case err != nil:
		return true
	case !found:
		return p.How == meet.HowStarted
	}
	return run.Ending == nil && slices.Contains(sandbox.Holding, run.Status) && run.WaitsFor == nil &&
		run.MeetWait == nil
}

// leaveRunMeets is a run's ending's step for the meets its row still names
// ([sandbox.CoordinatorOptions.MeetsLeft]): the run leaves each meet it is a
// run participant of, and its seat each where the record names this run as
// the seat's, with how the run ended (stopped by a person, lost, or ended),
// and the engine tells the rest in it, closing it where fewer than two are
// left. From the row alone, on whichever node finishes
// the ending; repeated after a crash, a leave recorded already is no change and
// says nothing again.
func (e *Engine) leaveRunMeets(ctx context.Context, run sandbox.PendingRun) {
	why := meet.ReasonEnded
	switch {
	case run.Stop != nil:
		why = meet.ReasonStopped
	case run.Ending != nil && run.Ending.Reason != "":
		why = meet.ReasonLost
	}
	for _, id := range run.Meets {
		for _, key := range []string{meetRunKey(run), run.AgentHandle} {
			if !e.leaveMeetIf(ctx, id, key, why, func(p meet.Participant) bool {
				return p.TurnID == run.TurnID
			}) {
				log.WarnContext(ctx, "meet_leave_unrecorded", "seat", key, "turn_id", run.TurnID,
					"meet", id.String(), "detail", "the run ended and its meet still names it; the idle close "+
						"ends the meet if nobody else speaks")
			}
		}
	}
}
