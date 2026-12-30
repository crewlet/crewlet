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
	// waits is the seat's run on it that works no job now and is met there in its next
	// ([meetHolder.joinedIn]), the zero run for none.
	waits sandbox.PendingRun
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
// the conversation its turns are in, the item it is charged to, and whom it works for.
type seatSession struct {
	turn         string
	conversation string
	item         *types.WorkItem
	works        types.WorkingFor
	// ended says no run of it is in flight.
	ended bool
}

// sharedWith reports whether caller's run may meet s: what an outsider asked for is shared
// with a run for the same person alone, while it runs ([mayJoinFor]) and as it is gone on
// with, since what the session knows is somebody's in the company. One an outsider's run
// ended is anybody's in the company to go on with, as a message in its conversation does.
func (s seatSession) sharedWith(caller sandbox.PendingRun) bool {
	whom := runsFor(caller)
	return mayJoinFor(whom, s.works) || s.ended && whom.Kind != types.WorkingForOutsider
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

// errNoSuchSession is a turn that names no session of the seat's.
var errNoSuchSession = errors.New("engine: the seat keeps no session by that turn")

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
		return seatSession{turn: run.TurnID, conversation: run.ConversationKey, item: run.WorkItem,
			works: runsFor(run), ended: run.Ending != nil}, nil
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
			return seatSession{turn: turn, conversation: read.Session.ConversationKey, item: item,
				works: worksForOf(read.Session), ended: true}, nil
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

// worksForOf is whom s worked for, as far as its end says: an outsider has no name there,
// so nobody's work is shared with one ([mayJoinFor]).
func worksForOf(s executordomain.Session) types.WorkingFor {
	if s.WorkedFor != nil && s.WorkedFor.Kind == executorkeep.WorkedForOutsider {
		return types.WorkingFor{Kind: types.WorkingForOutsider}
	}
	return types.WorkingFor{Kind: types.WorkingForNobody}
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
	return t, nil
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
// keeps of those it ended on t's item. t as it is where the seat never worked on it, whose
// turn starts a session of its own; where the call named one; where the record says where
// the seat is met already; and for an outsider's work, which no other session of the seat
// is opened to. A log that cannot be read leaves the meet's own conversation, and says so.
func (h meetHolder) resumed(ctx context.Context, seat string, t meetTopic, runs []sandbox.PendingRun) meetTopic {
	if t.session != "" || h.recorded || t.on.Item == "" || h.e.executorSessions == nil ||
		runsFor(h.caller).Kind == types.WorkingForOutsider {
		return t
	}
	ctx, cancel := context.WithDeadline(ctx, h.readBy)
	defer cancel()
	ended, err := h.e.executorSessions.EndedSince(ctx, executordomain.EndedSinceAsk{Handle: seat,
		ConversationKey: h.conversation, WorkItem: t.on.Item}, executordomain.RelaunchRead())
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
		if found == nil && s.HasObject() && worksForOf(s).Kind != types.WorkingForOutsider &&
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
// ([meet.Participant.Session]), else m's own.
func (e *Engine) metWork(ctx context.Context, m meet.Meet, p meet.Participant) (string, *types.WorkItem, error) {
	if p.Session == "" {
		return m.Conversation, m.WorkItem, nil
	}
	s, err := e.seatSession(ctx, p.Seat, p.Session)
	if err != nil {
		return m.Conversation, m.WorkItem, fmt.Errorf("engine: the session %s is met in could not be found: %w",
			p.Seat, err)
	}
	return s.conversation, s.item, nil
}

// aboutWork is msg about the work p of m is met on ([Engine.metWork]). One whose session
// cannot be found is about m's own: a run of p takes the message whatever it is about, and
// where none is there to, a turn on the meet's own work is better than none.
func (e *Engine) aboutWork(ctx context.Context, m meet.Meet, p meet.Participant,
	msg types.MeetMessage) types.MeetMessage {

	conversation, item, err := e.metWork(ctx, m, p)
	if err != nil {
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
// before any holder is asked. One that is no session of the seat's, or whose work the
// caller's is not shared with, refuses the call ([meetRunRefused]), as a run it may not name
// does ([Engine.meetRunAnswers]); read AGAIN it was the seat's as the call was made, so the
// seat is `unavailable`, as it is where the session cannot be read.
func (e *Engine) checkMeetSessions(ctx context.Context, caller sandbox.PendingRun, invites []meetInvite,
	answers map[string]meetSeatAnswer, again bool) error {

	for _, in := range invites {
		if _, answered := answers[in.key()]; in.Session == "" || answered {
			continue
		}
		s, err := e.seatSession(ctx, in.Seat, in.Session)
		var said string
		switch {
		case errors.Is(err, errNoSuchSession):
			said = in.Seat + " has no session by the turn id " + in.Session + ": name one as `" +
				builtin.ListRunsTool + "` shows it with their `handle`, or leave `turn_id` out and they join in " +
				"their session on your own work, or a new one."
		case err != nil:
			log.WarnContext(ctx, "meet_session_unread", "seat", in.Seat, "turn_id", in.Session,
				"error", err.Error(), "detail", "the seat is answered unavailable")
		case !s.sharedWith(caller):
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
