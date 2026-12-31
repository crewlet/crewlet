package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/maintenance"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/words"
)

// A meet closes on its outcome, once everyone in it is done with it
// ([meet.Meet.Settled]) or one of them closes it on the rest ([meetDesk.CloseNow]); with
// its messages spent ([Engine.sendMeet]); with nothing said in it for [meet.IdleClose]
// ([meetSweep]); or with fewer than two seats left in it ([meet.Meet.LeaveSaid],
// [meet.Meet.DeclineSaid]). Each is the engine's closing word and the close in ONE write
// ([meet.Meet.CloseSaid]), the word owed on the record until it is sent
// ([Engine.sendOwed]), so every other run still in the meet hears the close: a held wait
// returns it, a parked run is carried on by it, and a note of it takes the meet off the
// run's row (docs/concepts/event-system.md, "A meet's message reaches a run"). THE WORD IS
// READ OFF THE CLOSED RECORD ([closingWord]), so a run whose own call closed the meet, or
// found it closed before the word reached it, as a held wait watching the record does, is
// told the same ([Engine.toldClosed]).

// toldClosed tells run, whose own call found m over, m's closing word as the
// participant key names is told it, and takes m off run's row, as the word's
// delivery would.
func (e *Engine) toldClosed(ctx context.Context, run sandbox.PendingRun, m meet.Meet, key string) types.MeetMessage {
	e.dropMeet(ctx, run, m.ID)
	return closingWord(m, key)
}

// closingWord is Crewlet's word closing m, m's last message, as the participant
// key names is told it.
func closingWord(m meet.Meet, key string) types.MeetMessage {
	return m.Message(m.Seq, "", "", nil, meetCloseSaid(m, key), false, types.MeetKindClosing)
}

// meetCloseSaid is how m closed, off its record, and what is left to do, as the
// participant key names is told it, or anybody where key is empty: on whose outcome,
// who was not done with it, and who posts it.
func meetCloseSaid(m meet.Meet, key string) string {
	var left []words.Said
	for _, of := range m.NotDone() {
		if of == key {
			of = "you"
		}
		left = append(left, words.Said(of))
	}
	closer := m.ClosedBy
	if closer == key {
		closer = "You"
	}
	var how string
	switch {
	case m.CloseReason != meet.CloseOutcome || m.Outcome == nil:
		how = meetClosedFor(m)
		if m.Outcome != nil {
			how += fmt.Sprintf(" The outcome in message %d stands", m.Outcome.Seq)
			if len(left) > 0 {
				how += "; not done with it: " + words.And(left)
			}
			how += "."
		}
	case m.ClosedBy == "":
		how = meetGoneSaid(m) + fmt.Sprintf("Everyone in this meet is done with the outcome in message %d, so "+
			"the engine closed it.", m.Outcome.Seq)
	default:
		how = fmt.Sprintf("%s closed this meet on the outcome in message %d, without waiting for %s.", closer,
			m.Outcome.Seq, words.And(left))
	}
	return how + " " + meetPostSaid(m, key, len(left) > 0)
}

// meetClosedFor is why the engine closed m, for every reason but its outcome.
func meetClosedFor(m meet.Meet) string {
	switch m.CloseReason {
	case meet.CloseBudget:
		return "This meet's messages are spent, so the engine closed it."
	case meet.CloseIdle:
		return "Nothing was said in this meet for " + idleSaid(meet.IdleClose) + ", so the engine closed it."
	case meet.CloseEveryoneLeft:
		return meetGoneSaid(m) + "Nobody else is left in this meet, so the engine closed it."
	}
	// A CLOSE THIS BUILD CANNOT SAY MORE OF, for a reason a later one wrote.
	return "This meet is closed."
}

// meetGoneSaid is who went as m closed, by its key, and why, before the rest of the
// closing word: "" where nobody's going closed it ([meet.Meet.LastOut]).
func meetGoneSaid(m meet.Meet) string {
	switch p, out := m.LastOut(); {
	case !out:
		return ""
	case p.State == meet.StateDeclined:
		return meetDeclinedWord(p.Key(), p.Reason) + " "
	default:
		return meetLeftWord(p.Key(), p.Reason) + " "
	}
}

// meetPostSaid is who posts what the closed m came to where the work lives, as the
// participant key names is told it. ONE OF THEM IS ASKED TO ([meet.Meet.Poster]), so the
// work never holds one meet's outcome from each of its members; left is whether
// somebody was not done with it.
func meetPostSaid(m meet.Meet, key string, left bool) string {
	poster, what := m.Poster(), "it"
	if m.Outcome == nil {
		what = "what it settled, and what is still open,"
	}
	if poster != key {
		return poster + " posts " + what + " where the work lives."
	}
	said := "Post " + what + " once where the work lives (its work item, change or page, or chat where it has " +
		"none), citing meet " + m.ID.String()
	if left {
		said += " and saying who was not done with it"
	}
	if m.Outcome != nil && m.Outcome.By != key {
		said = m.Outcome.By + ", who put it, has left. " + said
	}
	return said + ", unless it is there already."
}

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
// the idle close, the words still owed and the purge of closed meets past
// [meet.Retention].
type meetSweep struct {
	e *Engine
	// unsent is the meets whose words the last sweep could not send.
	unsent map[uuid.UUID]bool
}

var _ maintenance.Meets = (*meetSweep)(nil)

// Sweep closes, idle, every open meet whose last message came before
// cutoff, but one a seat in it works on ([Engine.meetWorks]): it may still speak, and
// the meet is left for its word. Then it sends every word a meet still owes
// ([meetSweep.sweepOwed]). It answers how many it closed; a meet whose record or
// close failed is the next tick's, and its error is the sweep's.
func (s *meetSweep) Sweep(ctx context.Context, cutoff time.Time) (int, error) {
	unsettled, err := s.e.meets.UnsettledMeets(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, m := range unsettled {
		if !m.Open() || !m.LastAt.Before(cutoff) || s.e.meetWorks(ctx, m) {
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
	s.sweepOwed(ctx, unsettled)
	return n, errors.Join(errs...)
}

// Purge deletes every meet closed before cutoff ([meet.Store.Purge]).
func (s *meetSweep) Purge(ctx context.Context, cutoff time.Time) (int64, error) {
	return s.e.meets.Purge(ctx, cutoff)
}

// closeIdleMeet closes meet id, idle, with the engine's word, where it is still
// open and nobody has spoken in it since cutoff: decided again in the write, so
// a message numbered after the sweep read the meet keeps it open.
func (e *Engine) closeIdleMeet(ctx context.Context, id uuid.UUID, cutoff time.Time) (bool, error) {
	at := e.runSteers.now().UTC()
	m, err := e.changeMeet(ctx, id, func(m meet.Meet) (meet.Meet, error) {
		if !m.Open() || !m.LastAt.Before(cutoff) {
			return m, meet.ErrNoChange
		}
		return m.CloseSaid("", meet.CloseIdle, "", at)
	}, closedAt("", at))
	e.sayOwed(ctx, m, wordSaid{})
	switch {
	case errors.Is(err, meet.ErrNoChange), errors.Is(err, meet.ErrNoMeet):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("engine: closing idle meet %s: %w", id, err)
	}
	return true, nil
}

// leaveRunMeets is a run's ending's step for the meets its row still names
// ([sandbox.CoordinatorOptions.MeetsLeft]): the run leaves each meet it is a
// run participant of, and its seat each where the record names this run as
// the seat's, with how the run ended (stopped by a person, lost, or ended),
// and the engine tells the rest in it, closing it where fewer than two are
// left. From the row alone, on whichever node finishes
// the ending; repeated after a crash, a leave recorded already is no change and
// says nothing again. One that has not ended waits for its person, and the meets it leaves
// are those no job of it could go on in beside the question.
func (e *Engine) leaveRunMeets(ctx context.Context, run sandbox.PendingRun) {
	why := meet.ReasonEnded
	switch {
	case run.Stop != nil:
		why = meet.ReasonStopped
	case run.Ending == nil:
		why = meet.ReasonBusyOnWork
	case run.Ending.Reason != "":
		why = meet.ReasonLost
	}
	for _, id := range run.Meets {
		e.leaveMeetAs(ctx, run, id, why)
	}
}

// leaveMeetAs takes each place of meet id that its record names run in, as the run or as
// its seat, out of it for why.
func (e *Engine) leaveMeetAs(ctx context.Context, run sandbox.PendingRun, id uuid.UUID, why meet.Reason) {
	for _, key := range []string{meetRunKey(run), run.AgentHandle} {
		e.leaveMeetOf(ctx, id, key, run.TurnID, why)
	}
}

// leaveMeetOf takes key's place of meet id out of it for why where its record names the turn
// turnID there.
func (e *Engine) leaveMeetOf(ctx context.Context, id uuid.UUID, key, turnID string, why meet.Reason) {
	if !e.leaveMeetIf(ctx, id, key, why, func(p meet.Participant) bool { return p.TurnID == turnID }) {
		log.WarnContext(ctx, "meet_leave_unrecorded", "seat", key, "turn_id", turnID, "meet", id.String(),
			"reason", string(why), "detail", "the run is out of the meet and its record still names it; the "+
				"idle close ends the meet if nobody else speaks")
	}
}
