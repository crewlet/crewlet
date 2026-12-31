package engine

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A run listens in a meet it is joined in in one of two ways, and the delivery
// order hands a meet's message to either before it files a note (CONTRACT's
// rules 2 and 3; meetroute.go calls [Engine.heardInMeet]):
//   - HELD: the wait tool's call is held, at most [builtin]'s waitCallBound,
//     registered here, and handed the message in this process: the call and
//     the seat's inbox are both on the seat's holder.
//   - PARKED: the run asked to be carried on by the next message and ended its
//     turn ([sandbox.MeetWait]); the message is written on its row
//     ([sandbox.PendingStore.HearInMeet]) and carries it on in its own session.

// meetListens is this node's held waits, by seat handle and meet.
type meetListens struct {
	mu   sync.Mutex
	held map[string]map[uuid.UUID][]*meetListen
}

// meetListen is one held wait: the run and job holding it, and where each
// message it hears is handed, buffered so a hand-off never blocks the router.
type meetListen struct {
	turn, job string
	heard     chan meetHeardMsg
}

// meetHeardMsg is one message a held wait heard: the meet's message, which
// the call answers, and the wake stamped for its run, which a cut call files
// as the run's note.
type meetHeardMsg struct {
	msg  types.MeetMessage
	wake steer.Wake
}

// meetHeardBuffer is how many messages one held wait takes before its call
// returns them: one from each other seat a meet holds ([sandbox.MaxRunsAround]
// is eight). One past it goes to the order's later rules, as a note.
const meetHeardBuffer = sandbox.MaxRunsAround

// listen registers a held wait of job of turn's run in meet id on handle's seat,
// and returns it with what takes it out: every message handed to it, taken
// out of the registry first, so none is handed after the drain.
func (l *meetListens) listen(handle string, id uuid.UUID, turn, job string) (*meetListen,
	func() []meetHeardMsg) {

	in := &meetListen{turn: turn, job: job, heard: make(chan meetHeardMsg, meetHeardBuffer)}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.held == nil {
		l.held = map[string]map[uuid.UUID][]*meetListen{}
	}
	if l.held[handle] == nil {
		l.held[handle] = map[uuid.UUID][]*meetListen{}
	}
	l.held[handle][id] = append(l.held[handle][id], in)
	return in, func() []meetHeardMsg {
		l.drop(handle, id, in)
		var out []meetHeardMsg
		for {
			select {
			case w := <-in.heard:
				out = append(out, w)
			default:
				return out
			}
		}
	}
}

// drop takes in out of the registry, once.
func (l *meetListens) drop(handle string, id uuid.UUID, in *meetListen) {
	l.mu.Lock()
	defer l.mu.Unlock()
	byMeet := l.held[handle]
	byMeet[id] = slices.DeleteFunc(byMeet[id], func(x *meetListen) bool { return x == in })
	if len(byMeet[id]) == 0 {
		delete(byMeet, id)
	}
	if len(byMeet) == 0 {
		delete(l.held, handle)
	}
}

// hand hands msg to the first held wait in its meet of handle's seat whose
// run and job are one of runs, stamped for that run, with room in its buffer:
// the run that heard it, or false where no listed run holds such a wait. A
// wait of a job runs no longer lists hears nothing: its run moved on.
func (l *meetListens) hand(handle string, msg types.MeetMessage, runs []sandbox.PendingRun,
	stamp func(sandbox.PendingRun) steer.Wake) (sandbox.PendingRun, bool) {

	l.mu.Lock()
	defer l.mu.Unlock()
	for _, in := range l.held[handle][msg.MeetID] {
		i := slices.IndexFunc(runs, func(run sandbox.PendingRun) bool {
			return run.TurnID == in.turn && run.LaunchID == in.job
		})
		if i < 0 {
			continue
		}
		select {
		case in.heard <- meetHeardMsg{msg: msg, wake: stamp(runs[i])}:
			return runs[i], true
		default:
		}
	}
	return sandbox.PendingRun{}, false
}

// heardInMeet is the delivery order's rules 2 and 3 for msg to handle's seat,
// runs being the seat's whole active listing, parked rows included, and stamp
// the message as the run it reaches reads it: handed to a held wait of a
// listed run, else carrying on a run parked in its meet, which its closing
// word takes out of the meet in the same write. heard is
// whether the message is the run's now, durably where it was parked; false
// and no error is the order's next rule's; an error is a write that did not land, but for
// [sandbox.ErrHeardPending], which names the run another message or mail already
// carries on: this one is for the job that opens. Offered the
// same delivery again (one id per meet, place and recipient), it answers
// heard by the run that holds it.
func (e *Engine) heardInMeet(ctx context.Context, handle string, runs []sandbox.PendingRun,
	msg types.MeetMessage, stamp func(sandbox.PendingRun) steer.Wake) (heardBy sandbox.PendingRun, heard bool,
	err error) {

	if run, ok := e.meetListens.hand(handle, msg, runs, stamp); ok {
		return run, true, nil
	}
	for _, run := range runs {
		wait := run.MeetWait
		if wait == nil || wait.Meet != msg.MeetID || wait.Job != run.LaunchID {
			continue
		}
		sealed, err := e.runSteers.sealWake(run.TurnID, run.LaunchID, stamp(run))
		if err != nil {
			return sandbox.PendingRun{}, false, err
		}
		outcome, err := e.hearInMeet(ctx, handle, run, sandbox.Hearing{Launch: run.LaunchID, Meet: msg.MeetID,
			Wake: &sealed, Closing: msg.Kind == types.MeetKindClosing})
		switch {
		case err != nil:
			return run, false, err
		case outcome != sandbox.HeardNotParked:
			return run, true, nil
		}
	}
	return sandbox.PendingRun{}, false, nil
}

// meetHold is how a held wait in a meet ended ([Engine.holdInMeet]).
type meetHold string

const (
	// meetHeard is a hold handed the meet's messages.
	meetHeard meetHold = "heard"
	// meetOtherMail is a hold ended by other mail for its job: a person's
	// note, or a wake item for it, which reaches the run at its next step
	// ([waitMail]).
	meetOtherMail meetHold = "other_mail"
	// meetNothingYet is a hold that reached its bound with nothing heard.
	meetNothingYet meetHold = "no_message_yet"
	// meetHoldLeft is a hold whose seat the meet's record says declined or left
	// the meet: nothing more is said to it there.
	meetHoldLeft meetHold = "left"
	// meetHoldNotIn is a hold whose seat the meet's record does not have in the
	// meet, though it neither declined nor left ([outOfMeet]).
	meetHoldNotIn meetHold = "not_in"
)

// errHoldCut is a hold whose job moved on under it: the run's record ended,
// its ending was decided, or it names another job.
var errHoldCut = errors.New("engine: the job holding the wait moved on")

// holdInMeet holds job of turn's run, on handle's seat, waiting as key's
// participant, in meet id for at most bound: until the meet's next messages are
// handed to it ([meetListens]), its job has other mail ([waitMail]), or the meet's
// record says the seat is out of it, or that it closed, heard as its closing word
// ([closingWord]): the record is written before the word is sent. Registered before
// the first view, so no message falls between the two. A hold cut, its call's
// context ended or its job moved on, files what it was handed as notes for the job,
// each once by its id, and tells the writer of one the job's record has no room for
// that it was not delivered ([Engine.tellNotDelivered]), so no message a delivery
// acknowledged as heard is lost unsaid to a call nobody returned.
func (e *Engine) holdInMeet(ctx context.Context, handle, key, turn, job string, id uuid.UUID,
	bound time.Duration) ([]meetHeardMsg, meetHold, error) {

	// THE HOLD ENDS ITS OWN WATCHES, since nothing else does: the bridge runs a tool's call
	// under a context that never ends.
	watch, stop := context.WithCancel(ctx)
	defer stop()
	listened, take := e.meetListens.listen(handle, id, turn, job)
	e.handBackWords(ctx, handle, turn)
	// cut is the hold cut for why, its call answered nothing, and what it was handed filed
	// for its job.
	cut := func(why error, handed []meetHeardMsg) ([]meetHeardMsg, meetHold, error) {
		for _, h := range handed {
			w := h.wake
			refused := e.runSteers.fileWake(context.WithoutCancel(ctx), turn, job, w)
			if h.msg.Kind == types.MeetKindClosing {
				// THE MEET IS OVER for the run, whether its job takes the word or not.
				e.dropMeet(ctx, sandbox.PendingRun{TurnID: turn}, id)
			}
			switch {
			case refused == nil:
			case errors.Is(refused, sandbox.ErrWakesSpent), errors.Is(refused, sandbox.ErrWakeTooLarge):
				// ITS WRITER SENDS IT AGAIN: the delivery is spent. The engine's own
				// word has none, and the run's next call in the meet says it.
				if err := e.tellNotDelivered(context.WithoutCancel(ctx), &h.msg, key, meetRunFull); err != nil {
					log.WarnContext(ctx, "seat_meet_message_lost", "seat", handle, "turn_id", turn, "job", job,
						"meet_id", id.String(), "wake_id", w.ID, "error", errors.Join(refused, err).Error(),
						"detail", "a held wait was cut with a message handed to it, its job has no room for "+
							"it, and nobody was told")
				}
			default:
				log.WarnContext(ctx, "seat_meet_message_lost", "seat", handle, "turn_id", turn, "job", job,
					"meet_id", id.String(), "wake_id", w.ID, "error", refused.Error(),
					"detail", "a held wait was cut with a message handed to it, and its job took no note of it")
			}
		}
		return nil, "", why
	}
	mail := e.runSteers.mailFor(turn, job)
	// end is the hold over and its call answered: with what it heard, the
	// message in hand ahead of the rest, else with how it ended. NOBODY READS THE ANSWER
	// OF A CALL CUT BY THEN: asked once no more messages can be handed to the hold, so
	// each is answered or filed.
	end := func(how meetHold, heard ...meetHeardMsg) ([]meetHeardMsg, meetHold, error) {
		heard = append(heard, take()...)
		if ctx.Err() != nil {
			return cut(ctx.Err(), heard)
		}
		mail.answered()
		if len(heard) > 0 {
			return heard, meetHeard, nil
		}
		return nil, how, nil
	}
	// over is the hold ended by the record of m, closed: what it was handed, the
	// closing word last, off the record unless it came itself. THE MEET LEAVES THE
	// RUN'S ROW BEFORE THE HOLD STOPS LISTENING, so the word on its way is handed to
	// it or finds the run out of the meet, and is never heard twice.
	over := func(m meet.Meet) ([]meetHeardMsg, meetHold, error) {
		if ctx.Err() != nil {
			// THE RUN HEARS NO CLOSE HERE, so its row keeps the meet for the word to find.
			return cut(ctx.Err(), take())
		}
		e.dropMeet(ctx, sandbox.PendingRun{TurnID: turn}, id)
		heard, _, err := end(meetHeard)
		if err != nil {
			return nil, "", err
		}
		if !slices.ContainsFunc(heard, func(h meetHeardMsg) bool { return h.msg.Kind == types.MeetKindClosing }) {
			heard = append(heard, meetHeardMsg{msg: closingWord(m, key)})
		}
		return heard, meetHeard, nil
	}
	// THE END OF A WATCH IS NOT THE END OF THE HOLD: the notes and the meet's record are
	// each watched again beside it ([rewatch]), on channels nobody closes, while it hears
	// its messages, its bound and its call's end.
	views, states := make(chan sandbox.NotesView), make(chan meet.Meet)
	go e.runSteers.followNotes(watch, turn, handTo(watch, views))
	go e.followMeet(watch, handle, id, handTo(watch, states))
	timer := time.NewTimer(bound)
	defer timer.Stop()
	for {
		select {
		case first := <-listened.heard:
			return end(meetHeard, first)
		case view := <-views:
			switch {
			case !view.Found || view.EndingDecided || view.LaunchID != job:
				return cut(errHoldCut, take())
			case mail.ends(view):
				return end(meetOtherMail)
			}
		case m := <-states:
			switch out := outOfMeet(m, key); {
			case errors.Is(out, errMeetLeft):
				return end(meetHoldLeft)
			case errors.Is(out, meet.ErrClosed):
				return over(m)
			case out != nil:
				return end(meetHoldNotIn)
			}
		case <-timer.C:
			return end(meetNothingYet)
		case <-ctx.Done():
			return cut(ctx.Err(), take())
		}
	}
}

// followMeet hands take each state of meet id's record until ctx ends, for a hold of
// handle's seat ([rewatch]). A MEET THAT IS GONE IS WATCHED NO MORE, since nothing writes
// it again: the notes and the bound still end the hold.
func (e *Engine) followMeet(ctx context.Context, handle string, id uuid.UUID, take func(meet.Meet)) {
	rewatch(ctx, func(ctx context.Context) (<-chan meet.Meet, error) {
		return e.meets.Watch(ctx, id)
	}, func(err error) bool {
		log.DebugContext(ctx, "meet_wait_unwatched", "seat", handle, "meet", id.String(), "error", err.Error())
		return !errors.Is(err, meet.ErrNoMeet)
	}, take)
}

// handTo hands each state on to out, but for one still in hand as ctx ends.
func handTo[T any](ctx context.Context, out chan<- T) func(T) {
	return func(state T) {
		select {
		case out <- state:
		case <-ctx.Done():
		}
	}
}

// waitMail is a run's mail as one held wait of its job reads it: what the job's
// inbox hands over ([runSteers.waiting]). No step of the job ends while the call
// is held, so mail its model lacks ends the wait: what comes while it holds, and
// what it began with that a step is still to hand over
// ([sandbox.RunNote.AwaitsStep]).
//
// A MESSAGE ENDS ONE WAIT THAT BEGINS WITH IT, and another only once the run was
// handed mail since, which may have left it over. The step that wait's answer
// ends hands it over if any step does, and nothing says that none will: a poll
// queued it already, the harness asks for no mail, or a subagent waits, whose
// steps are handed none. One that ended every wait would let the run hear nobody.
type waitMail struct {
	steers    *runSteers
	turn, job string

	// began is what the wait began with, nil before its first view, and last
	// what the job's last wait to be answered did ([runInbox.waited]).
	began *waitBegan
	last  *atomic.Pointer[waitBegan]
}

// waitBegan is the mail a held wait began with, by message id, true where a step
// was still to hand it over, and the record's count of reads
// ([sandbox.RunSteer.Reads]) as the wait last saw it.
type waitBegan struct {
	mail  map[string]bool
	reads int
}

// mailFor is the mail of job, of turn's run, for a wait that begins now. One of a
// job whose session is over has no wait before it, and is none to a later one.
func (s *runSteers) mailFor(turn, job string) *waitMail {
	kept, _ := s.waited.Load(job)
	last, bound := kept.(*atomic.Pointer[waitBegan])
	if !bound {
		last = new(atomic.Pointer[waitBegan])
	}
	return &waitMail{steers: s, turn: turn, job: job, last: last}
}

// ends reports whether view, the record as the wait next reads it, holds mail
// that ends the wait.
func (m *waitMail) ends(view sandbox.NotesView) bool {
	first := m.began == nil
	if first {
		m.began = &waitBegan{mail: map[string]bool{}}
	}
	m.began.reads = view.Steer.Reads
	ended := false
	for _, o := range m.steers.waiting(m.turn, view.Steer.Notes, m.job) {
		awaits := o.held.AwaitsStep(m.job)
		for _, id := range o.messageIDs() {
			if first {
				m.began.mail[id] = awaits
			}
			if _, began := m.began.mail[id]; !began || awaits && !m.waited(id, view.Steer.Reads) {
				ended = true
			}
		}
	}
	return ended
}

// waited reports whether message id ended the job's last wait to be answered,
// which began with it, and the record, at its reads now, handed over nothing since.
func (m *waitMail) waited(id string, reads int) bool {
	last := m.last.Load()
	return last != nil && last.mail[id] && last.reads == reads
}

// owes is the number of each message of meet id on the record that ends a wait
// beginning now: a step of the job is still to hand it over ([waitMail.ends]).
func (m *waitMail) owes(id uuid.UUID, record sandbox.RunSteer) []int {
	var seqs []int
	for _, o := range m.steers.waiting(m.turn, record.Notes, m.job) {
		if !o.held.AwaitsStep(m.job) {
			continue
		}
		for _, w := range o.wakes {
			if w.Meet == id.String() && !m.waited(w.ID, record.Reads) {
				seqs = append(seqs, w.Seq)
			}
		}
	}
	return seqs
}

// answered is the wait's call answered: what it began with has ended the one
// wait it ends.
func (m *waitMail) answered() {
	if m.began != nil {
		m.last.Store(m.began)
	}
}

// messageIDs is the messages o hands its job, by id: a person's note, or each
// wake of an item, which another may join while nothing has served it. None for
// a late call's result, in which nobody says anything.
func (o openedNote) messageIDs() []string {
	switch {
	case o.call != nil:
		return nil
	case o.wakes == nil:
		return []string{o.held.ID}
	}
	ids := make([]string, 0, len(o.wakes))
	for _, w := range o.wakes {
		ids = append(ids, w.ID)
	}
	return ids
}
