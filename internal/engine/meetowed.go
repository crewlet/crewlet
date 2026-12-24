package engine

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/maintenance"
	"github.com/crewlet/crewlet/internal/meet"
)

// CREWLET'S OWN WORDS IN A MEET ARE SENT FROM ITS RECORD, by [Engine.sendOwed]
// alone. The write that makes a change numbers its word and owes it
// ([meet.Word]), so a word outlives its writer: the writer sends it whatever its
// write answered, then whoever decides a member's message of the meet
// ([Engine.meetOf]), then the sweep ([meetSweep]).
//
// SENT TWICE IS HEARD ONCE: a wake's id and a row's id and instant are made from
// the meet and the word's number, whichever node sends them.

// changeMeet writes change's answer on meet id and returns the record as it then
// stands: as written, as a refusal found it, or, where the write's own answer
// was lost, as read again, which is a success where landed recognises the
// change on it. The caller hands the record to [Engine.sayOwed] in every case.
func (e *Engine) changeMeet(ctx context.Context, id uuid.UUID, change func(meet.Meet) (meet.Meet, error),
	landed func(meet.Meet) bool) (meet.Meet, error) {

	var (
		seen    meet.Meet
		refused error
	)
	m, err := e.meets.Update(ctx, id, func(cur meet.Meet) (meet.Meet, error) {
		next, err := change(cur)
		seen, refused = cur, err
		return next, err
	})
	switch {
	case err == nil:
		return m, nil
	case refused != nil && errors.Is(err, refused):
		return seen, err
	case errors.Is(err, meet.ErrNoMeet):
		return meet.Meet{}, err
	}
	cur, readErr := e.meets.Get(context.WithoutCancel(ctx), id)
	switch {
	case readErr != nil:
		return meet.Meet{}, err
	case landed(cur):
		return cur, nil
	}
	return cur, err
}

// changedAt recognises a participant's own change on the record: key in state
// since at.
func changedAt(key string, state meet.State, at time.Time) func(meet.Meet) bool {
	return func(m meet.Meet) bool {
		p, in := m.Participant(key)
		return in && p.State == state && p.At.Equal(at)
	}
}

// closedAt recognises a close on the record: by's, since at.
func closedAt(by string, at time.Time) func(meet.Meet) bool {
	return func(m meet.Meet) bool { return !m.Open() && m.ClosedBy == by && m.ClosedAt.Equal(at) }
}

// wordSaid is what only the writer of the change made at an instant knows of its
// word: the turn it is recorded under and, for a close, its outcome, which no record
// holds. The zero value is anybody else sending the word.
type wordSaid struct {
	at      time.Time
	by      meetWriter
	outcome string
}

// sayOwed is [Engine.sendOwed] for a writer, carried through whatever cuts its
// call: what is not sent now stays owed.
func (e *Engine) sayOwed(ctx context.Context, m meet.Meet, said wordSaid) {
	if err := e.sendOwed(context.WithoutCancel(ctx), m, said); err != nil {
		log.WarnContext(ctx, "meet_word_unsent", "meet", m.ID.String(), "error", err.Error(), "detail",
			"sent again when a member's next message in the meet is decided, and by each maintenance sweep")
	}
}

// sendOwed sends every word m still owes, oldest first, its rows and then a wake
// to each participant it is owed to, and takes what was sent off the record in one
// write. An error is what stays owed.
func (e *Engine) sendOwed(ctx context.Context, m meet.Meet, said wordSaid) error {
	var (
		sent []meet.Sent
		errs []error
	)
	for _, w := range m.Unsent {
		text, known := meetWordText(m, w)
		if !known {
			continue // A LATER BUILD'S WORD, which that build sends.
		}
		by := wordSaid{}
		if w.At.Equal(said.at) {
			by = said
		}
		s := meet.Sent{Seq: w.Seq}
		if !w.Recorded && e.closeMayRecord(ctx, m, w, by) {
			err := e.recordWord(ctx, m, w, by)
			s.Recorded, errs = err == nil, append(errs, err)
		}
		for _, key := range w.To {
			msg := m.Message(w.Seq, "", "", nil, text, false, false)
			if w.Kind == meet.WordClosing {
				msg = closingWord(m, key)
			}
			_, err := e.deliverMeet(ctx, m, msg, meetWriter{}, []string{key})
			if err != nil && !e.meetSeatGone(key, w) {
				errs = append(errs, err)
				continue
			}
			s.To = append(s.To, key)
		}
		if s.Recorded || len(s.To) > 0 {
			sent = append(sent, s)
		}
	}
	if len(sent) > 0 {
		_, err := e.meets.Update(ctx, m.ID, func(cur meet.Meet) (meet.Meet, error) { return cur.Told(sent) })
		if err != nil && !errors.Is(err, meet.ErrNoChange) && !errors.Is(err, meet.ErrNoMeet) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// meetWordText is what w says, read off m; false for a kind this build does not
// know. A closing word adds what its reader owes ([closingWord]).
func meetWordText(m meet.Meet, w meet.Word) (string, bool) {
	switch w.Kind {
	case meet.WordLeft:
		return meetLeftWord(w.About, w.Reason), true
	case meet.WordDeclined:
		return meetDeclinedWord(w.About, w.Reason), true
	case meet.WordFreshSession:
		return meetFreshSessionWord(w.About), true
	case meet.WordClosing:
		return meetCloseSaid(m), true
	}
	return "", false
}

// meetSeatGone reports that key's seat is no seat of the company any more: it has
// no inbox and no run, so nobody is left to tell. Judged only on a word a sweep
// old, since a node still on the revision before the seat's does not know it yet.
func (e *Engine) meetSeatGone(key string, w meet.Word) bool {
	c := e.Company()
	seat, _, err := meet.ParseKey(key)
	if err != nil || c == nil || c.Org == nil || e.runSteers.now().Sub(w.At) < maintenance.Interval {
		return false
	}
	_, seated := c.Org.AgentIDFor(c.Org.AgentSeatByHandle(seat))
	return !seated
}

// closeMayRecord reports whether w's rows may be published by whoever sends it. A
// close with an outcome is its closer's to record while its run is there, since
// the outcome is on that row alone and the closer's next close brings it.
func (e *Engine) closeMayRecord(ctx context.Context, m meet.Meet, w meet.Word, by wordSaid) bool {
	if w.Kind != meet.WordClosing || m.CloseReason != meet.CloseOutcome || by.at.Equal(w.At) {
		return true
	}
	p, _ := m.Participant(m.ClosedBy)
	run, found, err := e.runSteers.store.Get(ctx, p.TurnID)
	return err == nil && (!found || run.Ending != nil)
}

// recordWord publishes w's rows: who is out by it, the word itself and, for the
// closing word, the close.
func (e *Engine) recordWord(ctx context.Context, m meet.Meet, w meet.Word, said wordSaid) error {
	publish := func(by meetWriter, row events.Payload) error {
		id := uuid.NewSHA1(meetRowNamespace, []byte(m.ID.String()+"/"+strconv.Itoa(w.Seq)+"/"+row.EventType()))
		return e.sendMeetRow(ctx, by, row, id, w.At)
	}
	var errs []error
	if p, out := m.Out(w); out {
		var row events.Payload = &types.MeetLeft{MeetID: m.ID, Seat: p.Seat, Run: p.Run, Reason: string(p.Reason)}
		if p.State == meet.StateDeclined {
			row = &types.MeetDeclined{MeetID: m.ID, Seat: p.Seat, Run: p.Run, Reason: string(p.Reason)}
		}
		errs = append(errs, publish(said.by, row))
	}
	text, _ := meetWordText(m, w)
	word := meet.MessageSent(m.ID, w.Seq, "", nil, text, false, w.Kind == meet.WordClosing)
	errs = append(errs, publish(meetWriter{}, &word))
	if w.Kind == meet.WordClosing {
		by := said.by
		if m.ClosedBy == "" {
			by = meetWriter{} // THE ENGINE'S CLOSE, whoever's going it followed.
		}
		closed := m.ClosedRow()
		closed.Outcome = said.outcome
		errs = append(errs, publish(by, &closed))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("engine: recording word %d of meet %s: %w", w.Seq, m.ID, err)
	}
	return nil
}

// meetRowNamespace derives the id of a word's row from its meet, number and type.
var meetRowNamespace = uuid.NewSHA1(uuid.NameSpaceOID, []byte("crewlet.meet.row"))

// sweepOwed sends what each of meets still owes, one meet's failure holding up no
// other's, and says a failing meet in the log once, not at every sweep it fails:
// unsent is what this node's last sweep could not send.
func (s *meetSweep) sweepOwed(ctx context.Context, meets []meet.Meet) {
	failing := map[uuid.UUID]bool{}
	for _, m := range meets {
		err := s.e.sendOwed(ctx, m, wordSaid{})
		if err == nil {
			continue
		}
		if failing[m.ID] = true; s.unsent[m.ID] {
			continue
		}
		log.WarnContext(ctx, "meet_word_unsent", "meet", m.ID.String(), "error", err.Error(), "detail",
			"tried again by every maintenance sweep, and said once; what is owed is lost once the closed "+
				"meet's record is deleted")
	}
	s.unsent = failing
}
