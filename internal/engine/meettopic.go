package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A MEET IS ABOUT ONE SESSION'S WORK (ADR-0169, "a called seat is met in its own session
// on the work"): the caller's, unless its call names a session of the seat it calls. Each
// called seat is met in its own session on that work: in the run that works there now,
// which starts nothing and takes no slot, else in the session it ended there, which a turn
// of its own goes on with, else in a new one. A run that is only near the work, on an item
// linked to it or on another task that one of the two commented on, is listed to a run
// (runsaround.go) and met for this work by nobody: it would bring a colleague in from work
// of its own.

// meetTopic is the work one called seat is met on.
type meetTopic struct {
	// session is the turn whose session of the seat's it is, "" where the call names none
	// and the seat keeps none but the meet's own conversation's.
	session string
	// conversation is what a turn started for the meet goes on in, and item what that turn
	// is charged to, nil for none.
	conversation string
	item         *types.WorkItem
	// on is the work as a run is found on it ([sandbox.RunsOn.Near]).
	on sandbox.RunsOn
	// apart says that no turn for the meet's work may go on in the session the call names
	// ([meetSight.goesOn]), so the seat is met there only by a run at work.
	apart bool
}

// topicOfCall is the caller's work, which a meet is about where its call names no session:
// in conversation, the meet's own ([meetConversation]).
func topicOfCall(caller sandbox.PendingRun, conversation string) meetTopic {
	t := meetTopic{conversation: conversation, item: caller.WorkItem,
		on: sandbox.RunsOn{Conversation: conversation, Wrote: caller.WroteKeys}}
	if caller.WorkItem != nil && caller.WorkItem.ID != "" {
		t.on.Item = caller.WorkItem.Ref()
	}
	return t
}

// seatSession is a session of a seat as a meet goes on with it: the turn that names it,
// the conversation its turns are in, the item it is charged to, and whom it works for, as
// a run says it and as an end does.
type seatSession struct {
	turn         string
	conversation string
	item         *types.WorkItem
	works        types.WorkingFor
	worked       *executorkeep.WorkedFor
	// emails is what it holds of its agent's emails.
	emails executorkeep.EmailHeld
	// ended says no run of it is in flight.
	ended bool
}

// sessionOfRun is the session run works in, off its row.
func sessionOfRun(run sandbox.PendingRun) seatSession {
	_, worked := sandbox.WorkedOn(run)
	return seatSession{turn: run.TurnID, conversation: run.ConversationKey, item: run.WorkItem,
		works: runsFor(run), worked: worked, emails: run.EmailsHeld(), ended: run.Ending != nil}
}

// sessionKept is s, a session its turn ended, charged to item.
func sessionKept(s executordomain.Session, item *types.WorkItem) seatSession {
	return seatSession{turn: s.Turn, conversation: s.ConversationKey, item: item,
		works: worksForOf(s.WorkedFor), worked: s.WorkedFor, emails: s.Emails, ended: true}
}

// worksForOf is whom a turn worked for as its end says it, for [mayMeet]: an outsider by
// their thread, and nobody in particular else, with whose words came with that. One whose
// end could not say may have had anybody's.
func worksForOf(worked *executorkeep.WorkedFor) types.WorkingFor {
	switch {
	case worked == nil:
		return types.WorkingFor{Kind: types.WorkingForNobody, WordsOf: types.WordsUntold}
	case worked.Kind == executorkeep.WorkedForOutsider:
		return types.WorkingFor{Kind: types.WorkingForOutsider, Login: worked.WordsOf}
	}
	return types.WorkingFor{Kind: types.WorkingForNobody, WordsOf: worked.WordsOf}
}

// meetSight is which sessions of a seat a meet may be about: what the call, the list a run
// chooses one from and every message that may start a turn go by.
type meetSight struct {
	// whom is whom the meet's work is for.
	whom types.WorkingFor
	// seen is what a turn of the seat for that work goes on with, wherever that is.
	seen executordomain.HeadSight
}

// meetSight is which of seat's sessions a meet for whom may be about. ONE THAT NAMES NOBODY
// is a stranger's there: a run with no carrier is its seat's own work, which sees all.
func (e *Engine) meetSight(ctx context.Context, seat string, whom *types.WorkingFor) meetSight {
	works := whomOf(whom)
	return meetSight{whom: works,
		seen: e.goesOnWithRun(ctx, sandbox.PendingRun{AgentHandle: seat, WorkingFor: &works})}
}

// opens reports whether the meet may be about s. A run at work is met wherever the two may
// talk ([mayMeet]), since it keeps its own permissions and says what it judges.
func (m meetSight) opens(s seatSession) bool {
	if s.ended {
		return m.goesOn(s)
	}
	return mayMeet(m.whom, s.works)
}

// goesOn reports whether a turn for the meet's work may go on with s once no run of it is in
// flight. IT THEN HAS ALL THAT STANDS IN THE SESSION, so only where that work came with the
// same outsider's words, and may see what the session holds of its agent's emails. And in no
// email's conversation, which every turn there sees, whoever it is for (internal/agent/builtin's
// EmailSightOf).
func (m meetSight) goesOn(s seatSession) bool {
	return mayMeet(m.whom, s.works) && !types.InEmail(s.conversation) && m.seen.Shows(s.turn, s.emails, s.worked)
}

// sessionReader is what a meet reads of the sessions a seat keeps on the executor log:
// the router's on every node ([estate.ExecutorReads]), a case's own in a test.
type sessionReader interface {
	Session(ctx context.Context, handle, turn string,
		fresh statelog.Freshness) (executordomain.SessionRead, error)
	Sessions(ctx context.Context, handle, cursor string, limit int,
		fresh statelog.Freshness) (executordomain.Page, error)
	EndedSince(ctx context.Context, ask executordomain.EndedSinceAsk,
		fresh statelog.Freshness) (executordomain.EndedSince, error)
}

// errNoSuchSession is a turn that names no session of the seat's, and errSessionApart one
// whose session a turn for the meet's work may not go on with ([meetSight.goesOn]).
var (
	errNoSuchSession = errors.New("engine: the seat keeps no session by that turn")
	errSessionApart  = errors.New("engine: the meet's work may not go on in that session")
)

// sessionCarries is how many times [Engine.seatSession] follows a session to the turn that
// carries it on now. One read answers the newest; THREE, since that turn may end, and be
// taken up in its place, between two reads.
const sessionCarries = 3

// seatSession is the session handle's turn names: off its run's row while one stands, else
// off the executor log, where a turn whose row a later one's end took is that later turn's
// session now. [errNoSuchSession] for a turn that is no turn of handle's, and for one that
// ended in no conversation, which no turn can go on with.
func (e *Engine) seatSession(ctx context.Context, handle, turn string) (seatSession, error) {
	run, found, err := e.runSteers.store.Get(ctx, turn)
	switch {
	case err != nil:
		return seatSession{}, fmt.Errorf("engine: the run of %s's turn %s could not be read: %w", handle, turn, err)
	case found && (run.AgentHandle != handle || run.Ending != nil && run.ConversationKey == ""):
		return seatSession{}, errNoSuchSession
	case found:
		return sessionOfRun(run), nil
	case e.executorSessions == nil:
		return seatSession{}, errNoSuchSession
	}
	for range sessionCarries {
		read, err := e.executorSessions.Session(ctx, handle, turn, executordomain.RelaunchRead())
		var taken *executordomain.TakenError
		switch {
		case err == nil && read.Session.ConversationKey == "":
			return seatSession{}, errNoSuchSession
		case err == nil:
			item, _ := e.itemOfRef(ctx, read.Session.WorkItem)
			return sessionKept(read.Session, item), nil
		case errors.As(err, &taken) && taken.CarriedIn != "":
			turn = taken.CarriedIn
		case errors.Is(err, executordomain.ErrNotFound), errors.Is(err, executordomain.ErrInvalid):
			return seatSession{}, errNoSuchSession
		default:
			return seatSession{}, fmt.Errorf("engine: the session of %s's turn %s could not be read: %w", handle,
				turn, err)
		}
	}
	return seatSession{}, fmt.Errorf("engine: the session of %s's turn %s is taken up as it is read", handle, turn)
}

// itemOfRef is the item ref names ([types.WorkItem.Ref]), nil for none, with its key and
// project, and its title, where Worklet, whose reader this node holds, has it: a turn is
// charged to an item by its id, and what it is called is for whoever reads the charge.
func (e *Engine) itemOfRef(ctx context.Context, ref string) (item *types.WorkItem, title string) {
	backend, id, _ := strings.Cut(ref, ":")
	item = &types.WorkItem{Backend: types.WorkBackend(backend), ID: id}
	if id == "" || !item.Backend.Valid() {
		return nil, ""
	}
	halves, ok := e.trackerUsedOrNot()
	if item.Backend != types.WorkWorklet || !ok {
		return item, ""
	}
	detail, err := halves.reader.Task(ctx, id, worklet.DetailWants{},
		statelog.Freshness{Level: statelog.DefaultReadLevel(statelog.SurfaceSeat)})
	if err != nil {
		log.WarnContext(ctx, "meet_item_unread", "item", ref, "error", err.Error(),
			"detail", "the task goes by its id where its key would name it")
		return item, ""
	}
	item.Key, item.Project = detail.Task.Key, detail.Task.Project
	return item, detail.Task.Title
}

// meetSessionReads bounds the reads of the seats' kept sessions one answer to a call makes,
// all together: TWO SECONDS of the five its caller waits ([meetClaimAskBudget]), many times
// what a healthy log takes and leaving the seats' claims their time.
const meetSessionReads = 2 * time.Second

// topicOf is the work seat is met on, before its runs and its ended sessions are looked at:
// the session the call names ([meetHolder.sessions]), else the caller's.
func (h meetHolder) topicOf(ctx context.Context, seat string) (meetTopic, error) {
	turn := h.sessions[seat]
	if turn == "" {
		return topicOfCall(h.caller, h.conversation), nil
	}
	ctx, cancel := context.WithDeadline(ctx, h.readBy)
	defer cancel()
	s, err := h.e.seatSession(ctx, seat, turn)
	if err != nil {
		return meetTopic{}, err
	}
	t := meetTopic{session: s.turn, conversation: s.conversation, item: s.item,
		on: sandbox.RunsOn{Conversation: s.conversation}}
	if s.item != nil {
		t.on.Item = s.item.Ref()
	}
	if t.conversation == "" { // A run with no conversation of its own is met in the meet's.
		t.conversation = h.conversation
	}
	// IN THE MEET'S OWN a turn starts as any does there, whose read of that conversation's
	// past says what it goes on with ([Engine.goesOnWith]).
	t.apart = t.conversation != h.conversation && !h.sight(ctx, seat).goesOn(s)
	return t, nil
}

// sight is which sessions of seat's the meet may be about.
func (h meetHolder) sight(ctx context.Context, seat string) meetSight {
	return h.e.meetSight(ctx, seat, sandbox.CarrierOf(h.caller))
}

// near is how run, one of the called seat's, is on t: the named session's own run and one
// that read a message of t's conversation as one in that conversation, which the seat may
// start no other run in ([sandbox.ErrConversationBusy]). WHAT WAS WRITTEN TIES A RUN TO THE
// CALLER'S WORK ALONE: a call that names a session has said which one it is about.
func (h meetHolder) near(ctx context.Context, t meetTopic, run sandbox.PendingRun) sandbox.Nearness {
	if run.TurnID == t.session || slices.Contains(h.e.runSteers.served(ctx, run), t.conversation) {
		return sandbox.InItsConversation
	}
	near := t.on.Near(run)
	if near == sandbox.ByWriting && t.session != "" {
		return sandbox.NotOnIt
	}
	return near
}

// resumed is t in the session a turn of seat's goes on with, none of its runs being on t:
// the meet's own conversation where the seat has worked in it, else the newest session it
// keeps of those it ended on t's item, that a turn for the meet's work may go on with
// ([meetSight.goesOn]). t as it is where the seat ended none, whose turn starts a session of
// its own; where the call named one; and where the record says where the seat is met already.
// A log that cannot be read leaves the meet's own conversation, and says so.
func (h meetHolder) resumed(ctx context.Context, seat string, t meetTopic, runs []sandbox.PendingRun) meetTopic {
	if t.session != "" || h.recorded || t.on.Item == "" || h.e.executorSessions == nil {
		return t
	}
	ctx, cancel := context.WithDeadline(ctx, h.readBy)
	defer cancel()
	sight := h.sight(ctx, seat)
	ended, err := h.e.executorSessions.EndedSince(ctx, executordomain.EndedSinceAsk{Handle: seat,
		ConversationKey: h.conversation, WorkItem: t.on.Item, Seen: sight.seen}, executordomain.RelaunchRead())
	if err != nil {
		log.WarnContext(ctx, "meet_sessions_unread", "seat", seat, "meet", h.id.String(), "error", err.Error(),
			"detail", "whether the seat keeps a session on the meet's item in another conversation is not known, "+
				"so it is met in the meet's own")
		return t
	}
	var found *executordomain.Session
	for _, s := range slices.Backward(ended.Turns) {
		if s.ConversationKey == h.conversation || s.WorkItem != t.on.Item {
			// IN THE MEET'S OWN CONVERSATION, or having read a message of it: a turn there
			// goes on with that session.
			return t
		}
		if found == nil && s.HasObject() && sight.goesOn(sessionKept(s, t.item)) &&
			!h.worksIn(ctx, s.ConversationKey, runs) {
			found = &s
		}
	}
	if found == nil {
		return t
	}
	return meetTopic{session: found.Turn, conversation: found.ConversationKey, item: t.item, on: t.on}
}

// worksIn reports whether one of runs works in conversation or read a message of it, on
// other work by now: the seat may start no other run there.
func (h meetHolder) worksIn(ctx context.Context, conversation string, runs []sandbox.PendingRun) bool {
	return slices.ContainsFunc(runs, func(run sandbox.PendingRun) bool {
		return run.ConversationKey == conversation || slices.Contains(h.e.runSteers.served(ctx, run), conversation)
	})
}

// metIn is a, naming the session seat is met in where that is in another conversation than
// the meet's ([meet.Participant.Session]), and the item it is on where that is not the
// caller's, as the caller is told it.
func (h meetHolder) metIn(a meetSeatAnswer, turn, conversation string, item *types.WorkItem) meetSeatAnswer {
	if conversation != "" && conversation != h.conversation {
		a.Session = turn
	}
	if item != nil && !sameItem(item, h.caller.WorkItem) {
		a.On = itemName(item)
	}
	return a
}

// metWork is where a turn started for p of m goes on: its session's conversation and item
// ([meet.Participant.Session]), else m's own. [errSessionApart] where that session holds by
// now what the meet's work may not go on with ([meetSight.goesOn]), as one that p is met in by
// its run may: judged as a session that is over, which it is by the time a turn starts there.
func (e *Engine) metWork(ctx context.Context, m meet.Meet, p meet.Participant) (string, *types.WorkItem, error) {
	if p.Session == "" {
		return m.Conversation, m.WorkItem, nil
	}
	s, err := e.seatSession(ctx, p.Seat, p.Session)
	if err != nil {
		return m.Conversation, m.WorkItem, fmt.Errorf("engine: the session %s is met in could not be found: %w",
			p.Seat, err)
	}
	if !e.meetSight(ctx, p.Seat, m.WorkingFor).goesOn(s) {
		return m.Conversation, m.WorkItem, errSessionApart
	}
	return s.conversation, s.item, nil
}

// aboutWork is msg about the work p of m is met on ([Engine.metWork]). One whose session
// cannot be found, or is apart from the meet's work, is about m's own: a run of p takes the
// message whatever it is about, and where none is there to, a turn on the meet's own work is
// better than none.
func (e *Engine) aboutWork(ctx context.Context, m meet.Meet, p meet.Participant,
	msg types.MeetMessage) types.MeetMessage {

	conversation, item, err := e.metWork(ctx, m, p)
	if err != nil && !errors.Is(err, errSessionApart) {
		log.WarnContext(ctx, "meet_session_unread", "meet", m.ID.String(), "seat", p.Seat, "turn_id", p.Session,
			"error", err.Error(), "detail", "the message is sent as one about the meet's own work")
	}
	msg.Conversation, msg.WorkItem = conversation, itemCopy(item)
	return msg
}

// sessionsNamed is the session invites name of each seat, by its turn, nil for none.
func sessionsNamed(invites []meetInvite) map[string]string {
	var out map[string]string
	for _, in := range invites {
		if in.Session == "" {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[in.Seat] = in.Session
	}
	return out
}

// checkMeetSessions reads each session the call names of a seat answers holds nothing of,
// before any holder is asked. One that is no session of the seat's, or that the meet may not
// be about ([meetSight.opens]), refuses the call ([meetRunRefused]), as a run it may not name
// does ([Engine.meetRunAnswers]); read AGAIN it was the seat's as the call was made, so the
// seat is `unavailable`, as it is where the session cannot be read. ONE THAT HOLDS EMAILS THE
// CALLER'S WORK MAY NOT SEE is answered as a turn the seat never had, in the same words, as
// the seat's own turns are ([executordomain.Reader.SeenSession]).
func (e *Engine) checkMeetSessions(ctx context.Context, caller sandbox.PendingRun, invites []meetInvite,
	answers map[string]meetSeatAnswer, again bool) error {

	for _, in := range invites {
		if _, answered := answers[in.key()]; in.Session == "" || answered {
			continue
		}
		s, err := e.seatSession(ctx, in.Seat, in.Session)
		sight := e.meetSight(ctx, in.Seat, sandbox.CarrierOf(caller))
		var said string
		switch {
		case errors.Is(err, errNoSuchSession), err == nil && !sight.opens(s) && mayMeet(sight.whom, s.works):
			said = in.Seat + " has no session by the turn id " + in.Session + ": name one as `" +
				builtin.ListRunsTool + "` shows it with their `handle`, or leave `turn_id` out and they join in " +
				"their session on your own work, or a new one."
		case err != nil:
			log.WarnContext(ctx, "meet_session_unread", "seat", in.Seat, "turn_id", in.Session,
				"error", err.Error(), "detail", "the seat is answered unavailable")
		case !sight.opens(s):
			said = "The session of " + in.Seat + "'s turn " + in.Session + " does not meet this run: " + apartLine +
				". Leave `turn_id` out, or go on without it."
		default:
			continue
		}
		if said != "" && !again {
			return &meetRunRefused{said: said}
		}
		answers[in.key()] = declined(in.key(), meet.ReasonUnavailable)
	}
	return nil
}
