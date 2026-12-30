package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/named"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/panics"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/tracing"
	"github.com/crewlet/crewlet/internal/worklet"
)

// THE CALL, ON THE CALLER'S NODE (meetclaim.go for the holder's half). What needs
// no holder is answered first: the depth cap, the chart, a run of the caller's own
// seat, and whether a session it names is its seat's (meettopic.go). While the call can
// still start, the seats that decide what they take on are asked whether they stay out
// (meetintake.go). Each holder is then asked
// once, at once, for its seats. A needed seat declined, or nobody able to join,
// gives every claim back and writes nothing; otherwise the meet is written and
// each claimed seat started on its control topic.

// meetInvite is one seat a call asks into the meet, or one run of the
// caller's own seat (Run, its turn id), and whether the meet needs it: a
// needed one that cannot join stops the whole call. Session is the turn of the
// seat whose session the meet is about, "" for the caller's own work (meettopic.go).
type meetInvite struct {
	Seat    string
	Run     string
	Session string
	Needed  bool
}

// key is the participant in names ([meet.Participant.Key]).
func (in meetInvite) key() string { return meet.Participant{Seat: in.Seat, Run: in.Run}.Key() }

// meetCalling is a call as the calling run's tool makes it: its turn, the
// meet's title, its first message, and the seats and runs it calls.
type meetCalling struct {
	Turn       string
	Summary    string
	Message    string
	AsksAnswer bool
	Seats      []meetInvite
}

// meetCalled is the call's answer: the meet, nil where nothing started, and
// every seat's and run's answer, by key, in the order it was asked. Closed is a
// meet over before the call answered ([Engine.closedAtCall]); Unheard is who is in it
// and may not have been handed its first message.
type meetCalled struct {
	Meet    *meet.Meet
	Seats   []meetSeatAnswer
	Closed  bool
	Unheard []string
}

// meetCallOf is the call caller's run makes as the meet's record holds it.
func meetCallOf(caller sandbox.PendingRun, id uuid.UUID, summary string) meet.Call {
	return meet.Call{
		Caller:       meet.Caller{Seat: caller.AgentHandle, TurnID: caller.TurnID, LaunchID: caller.LaunchID},
		Summary:      summary,
		Work:         meetWorkOf(caller),
		Conversation: meetConversation(caller, id),
		Depth:        caller.DelegationDepth,
	}
}

// meetWorkOf is the work a meet links to: the caller's Worklet task, the one
// kind of item a run is charged to that a sentence names ([named.WorkItem]);
// the zero reference otherwise, another tracker's item riding the meet's
// WorkItem with its own link.
func meetWorkOf(caller sandbox.PendingRun) meet.Ref {
	if item := caller.WorkItem; item != nil && item.Backend == types.WorkWorklet {
		ref := named.Item(item.ID, item.Key)
		return meet.Ref{Kind: ref.Kind, ID: ref.ID}
	}
	return meet.Ref{}
}

// meetConversation is the conversation a started seat's turn continues: the
// caller's, where it is one two seats share (never a schedule's, which each
// seat it fans out to works alone, nor an event's own fallback); else its
// Worklet task's; else the meet's own, `meet:<id>`, for a meet tied to no
// work. The seat's session for that key is continued, a new one where it has
// none (docs/concepts/conversation-sessions.md).
func meetConversation(caller sandbox.PendingRun, id uuid.UUID) string {
	if kind := conversationKind(caller.ConversationKey); kind != "" && kind != "schedule" {
		return caller.ConversationKey
	}
	if item := caller.WorkItem; item != nil && item.Backend == types.WorkWorklet && item.ID != "" {
		return worklet.ItemConversation(item.ID)
	}
	return "meet:" + id.String()
}

// meetInvitesOf is the seats and runs a call asks, each once, refusing a call
// that asks none, more than [meet.MaxColleagues] together, the caller's own
// seat, or the calling run.
func meetInvitesOf(caller sandbox.PendingRun, seats []meetInvite) ([]meetInvite, error) {
	out := make([]meetInvite, 0, len(seats))
	for _, s := range seats {
		s.Seat, s.Run, s.Session = strings.TrimSpace(s.Seat), strings.TrimSpace(s.Run), strings.TrimSpace(s.Session)
		switch i := slices.IndexFunc(out, func(o meetInvite) bool { return o.key() == s.key() }); {
		case s.Seat == "":
			return nil, fmt.Errorf("engine: a meet's seat is named by its handle; one is empty")
		case s.Run == "" && s.Seat == caller.AgentHandle:
			return nil, fmt.Errorf("engine: %s is the calling seat, already in the meet it calls", s.Seat)
		case s.Run != "" && s.Seat != caller.AgentHandle:
			return nil, fmt.Errorf("engine: run %s is named as %s's, and a meet calls only the calling seat's "+
				"own runs", s.Run, s.Seat)
		case s.Run != "" && s.Run == caller.TurnID:
			return nil, fmt.Errorf("engine: run %s is the calling run, already in the meet it calls", s.Run)
		case s.Run != "" && s.Session != "":
			return nil, fmt.Errorf("engine: run %s is met in itself; it names the session of turn %s", s.Run, s.Session)
		case i >= 0 && out[i].Session != s.Session:
			return nil, fmt.Errorf("engine: %s is named twice, for two sessions of theirs; a seat is met in one", s.Seat)
		case i >= 0:
			out[i].Needed = out[i].Needed || s.Needed
		default:
			out = append(out, s)
		}
	}
	switch {
	case len(out) == 0:
		return nil, fmt.Errorf("engine: a meet calls at least one seat or run")
	case len(out) > meet.MaxColleagues:
		return nil, fmt.Errorf("engine: a meet calls at most %d seats and runs; %d were named", meet.MaxColleagues,
			len(out))
	}
	return out, nil
}

// errMeetRunRefused refuses a call naming a run that is not one of the caller's seat's
// runs still running, or a session that is not one the seat it calls may be met in
// ([meetRunRefused]).
var errMeetRunRefused = errors.New("engine: a meet names a run or a session it may not")

// meetRunRefused is a run or a session a call named that it may not: why, said as the
// run is told it, naming what to name instead.
type meetRunRefused struct{ said string }

func (r *meetRunRefused) Error() string { return errMeetRunRefused.Error() + ": " + r.said }
func (r *meetRunRefused) Unwrap() error { return errMeetRunRefused }

// meetRunAnswers answers each run invite of the caller's seat on the caller's
// node, with no holder asked, nothing claimed and nothing started. One it may not
// name refuses the call; read AGAIN, it was there as the call was made and has
// ended since, so it is declined for that and the call goes by it like any other.
func (e *Engine) meetRunAnswers(ctx context.Context, caller sandbox.PendingRun, invites []meetInvite,
	answers map[string]meetSeatAnswer, again bool) error {

	for _, in := range invites {
		if in.Run == "" {
			continue
		}
		answer, err := e.meetRunAnswer(ctx, caller, in)
		switch {
		case err != nil && !again:
			return err
		case err != nil:
			answer = declined(in.key(), meet.ReasonEnded)
		}
		answers[in.key()] = answer
	}
	return nil
}

// meetRunAnswer is the answer of the run in names, from its row: joined in that run
// where it is live and takes a note now, or goes on in the meet from a wait and may
// ([Engine.meetMayCarryOn], asked again as the first message lands, with nothing claimed
// till then), else declined, and why, busy on its work or unavailable where its row could
// not be read. A run no row names, another seat's, one ending or one the caller's work
// may not join ([mayJoinFor]) is refused ([meetRunRefused]).
func (e *Engine) meetRunAnswer(ctx context.Context, caller sandbox.PendingRun, in meetInvite) (meetSeatAnswer,
	error) {

	key := in.key()
	run, found, err := e.runSteers.store.Get(ctx, in.Run)
	switch {
	case err != nil:
		log.WarnContext(ctx, "meet_run_unread", "seat", caller.AgentHandle, "turn_id", in.Run,
			"error", err.Error(), "detail", "the run is answered unavailable")
		return declined(key, meet.ReasonUnavailable), nil
	case !found:
		return meetSeatAnswer{}, &meetRunRefused{said: "No run has the turn id " + in.Run + ": name a run of your " +
			"seat as `" + builtin.ListRunsTool + "` shows it."}
	case run.AgentHandle != caller.AgentHandle:
		return meetSeatAnswer{}, &meetRunRefused{said: "Run " + in.Run + " is " + run.AgentHandle + "'s, and `runs` " +
			"names your own seat's: call its seat in `colleagues` instead, with this `turn_id` where the meet is " +
			"about that run's work."}
	case run.Ending != nil:
		return meetSeatAnswer{}, &meetRunRefused{said: "Run " + in.Run + " has ended, so it meets nobody: name a run `" +
			builtin.ListRunsTool + "` shows still running."}
	case !mayJoinFor(runsFor(caller), runsFor(run)):
		return meetSeatAnswer{}, &meetRunRefused{said: "Run " + in.Run + " does not meet this one: " + apartLine +
			". Go on without it."}
	case goesOnInMeet(run):
		if why := e.meetMayCarryOn(ctx, run); why != "" {
			return declined(key, why), nil
		}
	case run.LaunchID == "" || !(&runsDesk{engine: e}).takesMessages(run):
		return declined(key, meet.ReasonBusyOnWork), nil
	}
	return meetSeatAnswer{Seat: key, State: meet.StateJoined, How: meet.HowRun, LaunchID: run.LaunchID,
		TurnID: run.TurnID}, nil
}

// meetGuards is each seat's answer the caller's node gives without asking
// anybody: every seat `depth` where the started turns would pass the company's
// delegation cap, else `not_reachable` for a seat the chart keeps from the
// caller ([reachesIn]). A seat with no entry is asked of its holder.
func (e *Engine) meetGuards(ctx context.Context, caller sandbox.PendingRun,
	invites []meetInvite) map[string]meetSeatAnswer {

	out := map[string]meetSeatAnswer{}
	// A RUN OF THE CALLER'S SEAT starts no turn and needs no chart's leave:
	// [Engine.meetRunAnswers] answers it.
	invites = slices.DeleteFunc(slices.Clone(invites), func(in meetInvite) bool { return in.Run != "" })
	c := e.Company()
	if c == nil || c.Org == nil {
		for _, in := range invites {
			out[in.Seat] = declined(in.Seat, meet.ReasonUnavailable)
		}
		return out
	}
	// THE STARTED TURNS' DEPTH, one hop past the caller's, held to the cap
	// every turn is ([turn.CheckDepth]): a meet is no way round it.
	if turn.CheckDepth(caller.DelegationDepth+1, c.Config.TurnEngine.DelegationDepthLimit) != nil {
		for _, in := range invites {
			out[in.Seat] = declined(in.Seat, meet.ReasonDepth)
		}
		return out
	}
	for _, in := range invites {
		ok, err := reachesIn(ctx, c.Org, caller.AgentHandle, in.Seat, e.FleetTime())
		if err != nil {
			log.WarnContext(ctx, "meet_reach_undecided", "seat", caller.AgentHandle, "target", in.Seat,
				"error", err.Error(), "detail", "whether the seat may call the other could not be decided, "+
					"so the other is not called")
		}
		if !ok {
			out[in.Seat] = declined(in.Seat, meet.ReasonNotReachable)
		}
	}
	return out
}

// meetAsked is the seats one holder is asked for, and its incarnation, "" for this
// process, which then answers with no message sent.
type meetAsked struct {
	owner string
	seats []string
}

// meetHolders groups seats by the incarnation holding each, this process's
// under "", answering `no_node` for a seat no node holds and `unavailable` for
// one whose lease could not be read. A node with no broker is the fleet, and
// holds every seat.
func (e *Engine) meetHolders(ctx context.Context, seats []string,
	answers map[string]meetSeatAnswer) []meetAsked {

	if e.backends == nil || e.backends.Queue == nil || e.backends.Coord == nil || e.node == nil ||
		e.meetClaims == nil {
		return []meetAsked{{seats: seats}}
	}
	self := e.meetClaims.owner
	var out []meetAsked
	add := func(owner, seat string) {
		if owner == self {
			owner = ""
		}
		i := slices.IndexFunc(out, func(a meetAsked) bool { return a.owner == owner })
		if i < 0 {
			out, i = append(out, meetAsked{owner: owner}), len(out)
		}
		out[i].seats = append(out[i].seats, seat)
	}
	for _, seat := range seats {
		id, err := e.seatID(seat)
		if err != nil {
			answers[seat] = declined(seat, meet.ReasonNotReachable)
			continue
		}
		switch owner, err := coord.Holder(ctx, e.backends.Coord, coord.SeatResource(id)); {
		case err != nil:
			answers[seat] = declined(seat, meet.ReasonUnavailable)
		case owner == "":
			answers[seat] = declined(seat, meet.ReasonNoNode)
		default:
			add(owner, seat)
		}
	}
	return out
}

// nodeHolding is the node that holds a's seats.
func (e *Engine) nodeHolding(a meetAsked) string {
	if a.owner == "" {
		return e.id
	}
	return incarnation.Node(a.owner)
}

// askMeetHolders puts q, about the call caller's run makes, to every holder at
// once for its seats: each one's reply, in asked's order, empty for one that said
// nothing within [meetClaimAsk.budget].
func (e *Engine) askMeetHolders(ctx context.Context, caller sandbox.PendingRun, q meetClaimAsk,
	asked []meetAsked) []meetClaimReply {

	replies := make([]meetClaimReply, len(asked))
	atOnce(ctx, len(asked), func(i int) { replies[i] = e.askMeetHolder(ctx, caller, q, asked[i]) })
	return replies
}

// atOnce runs do for each index below n at once, and waits for them all. A panic
// in one is contained here, since no guard of its caller's covers the goroutine,
// and what that one was to answer stays unanswered.
func atOnce(ctx context.Context, n int, do func(i int)) {
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					contained := panics.Recovered(panics.ScopeQueue, r)
					log.ErrorContext(ctx, "meet_answer_panicked", "panic", r, "stack", contained.Stack)
				}
			}()
			do(i)
		})
	}
	wg.Wait()
}

// askMeetHolder is one holder's reply to q for a's seats: given here where a names
// nobody, over the claim channel otherwise.
func (e *Engine) askMeetHolder(ctx context.Context, caller sandbox.PendingRun, q meetClaimAsk,
	a meetAsked) meetClaimReply {

	q.Owner, q.Seats = a.owner, a.seats
	if a.owner == "" {
		return e.answerMeetCall(ctx, caller, q)
	}
	reply, err := e.askMeetClaim(ctx, q)
	if err != nil {
		detail := "its seats are answered unavailable"
		if q.decides() > 0 {
			detail = "the seat is taken to have decided nothing, so its room answers the call"
		}
		log.WarnContext(ctx, "meet_holder_unanswered", "node", e.nodeHolding(a), "seats", strings.Join(a.seats, ","),
			"error", err.Error(), "detail", detail)
	}
	return reply
}

// askMeetClaim seals q to its holder and reads the holder's answer.
func (e *Engine) askMeetClaim(ctx context.Context, q meetClaimAsk) (meetClaimReply, error) {
	q.Version, q.ID = meetClaimWireVersion, signedask.NewID()
	q.Deadline = e.meetClaims.now().Add(q.budget())
	sealed, err := e.meetClaims.wire.SealRequest(q)
	if err != nil {
		return meetClaimReply{}, fmt.Errorf("engine: the meet claim could not be sealed: %w", err)
	}
	askCtx, cancel := context.WithTimeout(ctx, q.budget())
	defer cancel()
	bodies, err := e.backends.Queue.Ask(askCtx, q.subject(), sealed, 1)
	if err != nil {
		return meetClaimReply{}, fmt.Errorf("engine: the holder could not be asked: %w", err)
	}
	for _, body := range bodies {
		reply, _, err := e.meetClaims.wire.OpenReply(body, q.ID)
		if err == nil && reply.Owner == q.Owner {
			return reply, nil
		}
	}
	return meetClaimReply{}, fmt.Errorf("engine: the holder said nothing within %s", q.budget())
}

// releaseMeet gives back every claim answers hold, each on the node it was
// claimed on, whatever the call's context: a claim given back late still
// lapses at [sandbox.MeetClaimLife], but holds its seat's slot till then.
func (e *Engine) releaseMeet(ctx context.Context, id uuid.UUID, answers map[string]meetSeatAnswer,
	asked []meetAsked) {

	ctx = context.WithoutCancel(ctx)
	for _, a := range asked {
		var claims []uuid.UUID
		for _, seat := range a.seats {
			if answer := answers[seat]; answer.Claim != uuid.Nil {
				claims = append(claims, answer.Claim)
			}
		}
		switch {
		case len(claims) == 0:
		case a.owner == "":
			e.releaseMeetClaims(claims)
		default:
			if _, err := e.askMeetClaim(ctx, meetClaimAsk{Owner: a.owner, Meet: id, Release: claims}); err != nil {
				log.WarnContext(ctx, "meet_claims_not_released", "node", incarnation.Node(a.owner),
					"claims", len(claims), "error", err.Error(),
					"detail", "they lapse on their own within "+sandbox.MeetClaimLife.String())
			}
		}
	}
}

// meetProceeds reports whether a call goes on with answers: no needed seat or
// run declined, and somebody able to join.
func meetProceeds(invites []meetInvite, answers map[string]meetSeatAnswer) bool {
	anyone := false
	for _, in := range invites {
		switch answers[in.key()].State {
		case meet.StateDeclined:
			if in.Needed {
				return false
			}
		default:
			anyone = true
		}
	}
	return anyone
}

// neededOf is the seats of invites the meet does not start without.
func neededOf(invites []meetInvite) []string {
	var out []string
	for _, in := range invites {
		if in.Run == "" && in.Needed {
			out = append(out, in.Seat)
		}
	}
	return out
}

// inOrder is answers in the order invites asked them.
func inOrder(invites []meetInvite, answers map[string]meetSeatAnswer) []meetSeatAnswer {
	out := make([]meetSeatAnswer, 0, len(invites))
	for _, in := range invites {
		out = append(out, answers[in.key()])
	}
	return out
}

// standingCall is a call as it stands: the caller's row, the seats and runs it
// asks, each one's answer so far, by key, and the holders of the seats still to
// answer.
type standingCall struct {
	caller  sandbox.PendingRun
	invites []meetInvite
	answers map[string]meetSeatAnswer
	asked   []meetAsked
}

// proceeds is [meetProceeds] of the answers so far.
func (c standingCall) proceeds() bool { return meetProceeds(c.invites, c.answers) }

// called is what the caller is answered: m, nil where nothing started, and every
// seat's and run's answer.
func (c standingCall) called(m *meet.Meet) meetCalled {
	return meetCalled{Meet: m, Seats: inOrder(c.invites, c.answers)}
}

// standingCall is the call in as it stands now, with nobody asked. It is refused
// where its run ended or is in as many meets as it may be, and, unless read again,
// where it names a run or a session it may not ([errMeetRunRefused]). A seat nothing here
// answers is asked WHATEVER THE OTHERS' ANSWERS SAY OF THE CALL: a caller told
// somebody it needs cannot join chooses its next step by who else can.
func (e *Engine) standingCall(ctx context.Context, in meetCalling, again bool) (standingCall, error) {
	caller, err := e.callerRun(ctx, in.Turn)
	if err != nil {
		return standingCall{}, err
	}
	invites, err := meetInvitesOf(caller, in.Seats)
	if err != nil {
		return standingCall{}, err
	}
	if len(caller.Meets) >= sandbox.MaxRunMeets {
		return standingCall{}, fmt.Errorf("engine: the calling run is in %d meets: %w", len(caller.Meets),
			sandbox.ErrRunMeetsFull)
	}
	c := standingCall{caller: caller, invites: invites, answers: e.meetGuards(ctx, caller, invites)}
	if err = e.meetRunAnswers(ctx, caller, invites, c.answers, again); err != nil {
		return standingCall{}, err
	}
	if err = e.checkMeetSessions(ctx, caller, invites, c.answers, again); err != nil {
		return standingCall{}, err
	}
	var rest []string
	for _, inv := range invites {
		if _, decided := c.answers[inv.key()]; !decided {
			rest = append(rest, inv.Seat)
		}
	}
	c.asked = e.meetHolders(ctx, rest, c.answers)
	return c, nil
}

// claimedCall is the call in with every seat and run it asks answered, each seat
// that is to start a turn claimed for meet id, and the node of each claim. While
// the call can go on, the seats that decide what they take on are asked first
// (meetintake.go), and it is then READ AGAIN, up to [meetDecideBudget] later: its
// run may have ended, or one it names, and a seat moved to another node.
func (e *Engine) claimedCall(ctx context.Context, id uuid.UUID, in meetCalling) (standingCall,
	map[string]string, error) {

	c, err := e.standingCall(ctx, in, false)
	if err != nil {
		return standingCall{}, nil, err
	}
	claim := meetClaimAsk{Meet: id, CallerTurn: c.caller.TurnID, Sessions: sessionsNamed(c.invites)}
	if deciding := e.decidingSeats(c.asked); len(deciding) > 0 && c.proceeds() {
		// The holders are told the title as the record will hold it, redacted;
		// [meet.Open] redacts the caller's own words again as it writes them.
		question := claim
		question.DecideSeconds, question.Needed = int(meetDecideBudget.Seconds()), neededOf(c.invites)
		question.Summary = redact.Secrets(strings.TrimSpace(in.Summary))
		for _, reply := range e.askMeetHolders(ctx, c.caller, question, deciding) {
			claim.Said = append(claim.Said, reply.Said...)
		}
		if c, err = e.standingCall(ctx, in, true); err != nil {
			return standingCall{}, nil, err
		}
		claim.Said = append(claim.Said, e.neverAsked(c.asked, deciding)...)
	}
	nodes := map[string]string{}
	for i, reply := range e.askMeetHolders(ctx, c.caller, claim, c.asked) {
		for _, seat := range c.asked[i].seats {
			c.answers[seat], nodes[seat] = reply.of(seat), e.nodeHolding(c.asked[i])
		}
	}
	return c, nodes, nil
}

// callMeet is a meet's call from the calling run in.Turn: every seat and run
// answered before it returns, and the meet started only where no needed one was
// declined and somebody can join. Nothing of a call that does not go on is
// written, and every claim it took is given back. A run it may not name is
// refused ([errMeetRunRefused]) before anybody is asked.
func (e *Engine) callMeet(ctx context.Context, in meetCalling) (meetCalled, error) {
	if err := meetWords(in); err != nil {
		return meetCalled{}, err
	}
	id := uuid.New()
	c, nodes, err := e.claimedCall(ctx, id, in)
	if err != nil {
		return meetCalled{}, err
	}
	if !c.proceeds() {
		e.releaseMeet(ctx, id, c.answers, c.asked)
		return c.called(nil), nil
	}
	m, msg, err := e.openMeet(ctx, id, c.caller, in, c.invites, c.answers, nodes)
	if err != nil {
		e.releaseMeet(ctx, id, c.answers, c.asked)
		return meetCalled{}, err
	}
	// WRITTEN, THE MEET IS CARRIED THROUGH WHATEVER CUTS THE CALL: nobody else tells
	// or starts the seats its record now names.
	return e.beginMeet(context.WithoutCancel(ctx), m, c, msg), nil
}

// beginMeet joins and starts everybody c called in m, just written, msg its first
// message, and answers the call.
func (e *Engine) beginMeet(ctx context.Context, m meet.Meet, c standingCall, msg types.MeetMessage) meetCalled {
	// THE FIRST MESSAGE TO EVERY RUN THAT JOINED, before any start can fail
	// and say so in the meet: a run reads message 1 before the engine's word
	// on another seat.
	m = e.joinMeetRuns(ctx, m, c)
	joined := meetAddressees(m, c.caller.AgentHandle, nil).To
	unheard, err := e.deliverMeet(ctx, m, msg, meetWriterOf(c.caller), joined)
	if err != nil {
		log.WarnContext(ctx, "meet_first_message_undelivered", "meet", m.ID.String(), "to", unheard,
			"error", err.Error(), "detail", "the call's answer names them, so its caller says it again")
	}
	e.startMeetSeats(ctx, m, c, msg)
	closed := e.closedAtCall(ctx, m, c)
	called := c.called(&m)
	called.Closed = closed
	called.Unheard = slices.DeleteFunc(unheard, func(key string) bool {
		return c.answers[key].State == meet.StateDeclined
	})
	return called
}

// closedAtCall reports whether nobody the call c named is left in its meet before the
// call answers, which closes it (one whose close is not on the record yet is closed
// by [Engine.sweepLostMeetStarts]), and puts right the answer of each one out of it
// since. The caller's run is told by the call itself, so it leaves the meet here. A
// record that does not answer is judged on the answers alone.
func (e *Engine) closedAtCall(ctx context.Context, m meet.Meet, c standingCall) bool {
	if now, err := e.meets.Get(ctx, m.ID); err == nil {
		m = now
	}
	for _, p := range m.Participants {
		if p.State != meet.StateDeclined && p.State != meet.StateLeft {
			continue
		}
		if _, asked := c.answers[p.Key()]; asked {
			c.answers[p.Key()] = declined(p.Key(), p.Reason)
		}
	}
	if slices.ContainsFunc(c.invites, func(in meetInvite) bool {
		return c.answers[in.key()].State != meet.StateDeclined
	}) {
		return false
	}
	e.dropMeet(ctx, c.caller, m.ID)
	return true
}

// meetWords refuses a call whose title or first message is empty or past its
// bound: the title [meet.MaxSummaryRunes], every list's one line; the message
// [steer.MaxWakeRunes], the one bound every meet message is held to, so any of
// them can take any route to a seat.
func meetWords(in meetCalling) error {
	switch summary, message := strings.TrimSpace(in.Summary), strings.TrimSpace(in.Message); {
	case summary == "":
		return fmt.Errorf("engine: a meet's summary names what it is about; it is empty")
	case utf8.RuneCountInString(summary) > meet.MaxSummaryRunes:
		return fmt.Errorf("engine: a meet's summary is at most %d characters; it is %d", meet.MaxSummaryRunes,
			utf8.RuneCountInString(summary))
	case message == "":
		return fmt.Errorf("engine: a meet opens with a message to its seats; it is empty")
	case utf8.RuneCountInString(message) > steer.MaxWakeRunes:
		return fmt.Errorf("engine: a meet's message is at most %d characters; it is %d", steer.MaxWakeRunes,
			utf8.RuneCountInString(message))
	}
	return nil
}

// openMeet writes the meet in one create: every seat and run called, each seat with
// the session it is met in, a claimed one under the node and epoch that claimed it, then
// each run's join and each declined one's decline, then the first message, numbered one.
// Each transition's row is published once the create has landed, never before.
// It answers the first message as the started seats are handed it.
func (e *Engine) openMeet(ctx context.Context, id uuid.UUID, caller sandbox.PendingRun, in meetCalling,
	invites []meetInvite, answers map[string]meetSeatAnswer, nodes map[string]string) (meet.Meet,
	types.MeetMessage, error) {

	at := time.Now().UTC()
	participants := make([]meet.Participant, 0, len(invites))
	for _, inv := range invites {
		answer := answers[inv.key()]
		p := meet.Participant{Seat: inv.Seat, Run: inv.Run, Needed: inv.Needed, State: meet.StateCalled,
			Session: answer.Session, At: at}
		if answer.State == meet.StateCalled {
			p.ClaimedBy = &meet.Claim{Node: nodes[inv.Seat], Epoch: answer.Epoch}
		}
		participants = append(participants, p)
	}
	m, called, err := meet.Open(id, meetCallOf(caller, id, in.Summary), participants, at)
	if err != nil {
		return meet.Meet{}, types.MeetMessage{}, fmt.Errorf("engine: the meet could not be opened: %w", err)
	}
	m.WorkItem, m.Basis, m.WorkingFor = itemCopy(caller.WorkItem), types.BasisCalledBy, sandbox.CarrierOf(caller)
	var (
		joined   []types.MeetJoined
		declines []types.MeetDeclined
		to       []string
	)
	for _, inv := range invites {
		key := inv.key()
		switch answer := answers[key]; answer.State {
		case meet.StateJoined:
			var row types.MeetJoined
			if m, row, err = m.Join(key, meet.HowRun, answer.LaunchID, answer.TurnID, at); err != nil {
				return meet.Meet{}, types.MeetMessage{}, fmt.Errorf("engine: %s's join: %w", key, err)
			}
			joined, to = append(joined, row), append(to, key)
		case meet.StateDeclined:
			var row types.MeetDeclined
			if m, row, err = m.Decline(key, answer.Reason, at); err != nil {
				return meet.Meet{}, types.MeetMessage{}, fmt.Errorf("engine: %s's decline: %w", key, err)
			}
			declines = append(declines, row)
		default:
			to = append(to, key)
		}
	}
	m, seq, err := m.Send(caller.AgentHandle, to, in.AsksAnswer, "", at)
	if err != nil {
		return meet.Meet{}, types.MeetMessage{}, fmt.Errorf("engine: the meet's first message: %w", err)
	}
	if err := e.meets.Create(ctx, m); err != nil {
		return meet.Meet{}, types.MeetMessage{}, fmt.Errorf("engine: the meet could not be written: %w", err)
	}
	ctx = context.WithoutCancel(ctx) // Written, it is carried through ([Engine.callMeet]).
	by := meetWriterOf(caller)
	e.publishMeetRow(ctx, by, &called)
	for _, row := range joined {
		e.publishMeetRow(ctx, by, &row)
	}
	for _, row := range declines {
		e.publishMeetRow(ctx, by, &row)
	}
	text := strings.TrimSpace(in.Message)
	sent := meet.MessageSent(m.ID, seq, caller.AgentHandle, to, text, in.AsksAnswer, "")
	e.publishMeetRow(ctx, by, &sent)
	return m, m.Message(seq, caller.AgentHandle, caller.TurnID, to, text, in.AsksAnswer, ""), nil
}

// joinMeetRuns writes m into the row of each run its record names joined: the
// caller's, each seat's run on the work and each run of the caller's seat it
// called, so the seat's holder hands the meet's messages to it
// ([sandbox.PendingRun.Meets]). A run in as many meets as it may be leaves
// this one busy on its work, a slot claimed for it given back; a row that could not
// be written is said, and its seat's messages then find the run on the work, a run's
// its run by turn.
func (e *Engine) joinMeetRuns(ctx context.Context, m meet.Meet, c standingCall) meet.Meet {
	full := map[string]meetSeatAnswer{}
	for _, p := range m.Participants {
		if p.State != meet.StateJoined || p.How != meet.HowRun || p.TurnID == "" {
			continue
		}
		_, err := e.runSteers.store.JoinMeet(ctx, p.TurnID, m.ID)
		switch {
		case err == nil:
		case errors.Is(err, sandbox.ErrRunMeetsFull) && p.Key() != c.caller.AgentHandle:
			full[p.Key()] = c.answers[p.Key()]
			e.leaveMeet(ctx, m.ID, p.Key(), meet.ReasonBusyOnWork)
			if left, readErr := e.meets.Get(ctx, m.ID); readErr == nil {
				m = left
			}
		default:
			log.WarnContext(ctx, "meet_run_unjoined", "meet", m.ID.String(), "seat", p.Seat,
				"turn_id", p.TurnID, "error", err.Error())
		}
	}
	e.releaseMeet(ctx, m.ID, full, c.asked)
	return m
}

// startMeetSeats publishes the start of m, which c called, to each claimed seat on
// its control topic, which every holder of an agent seat attaches and never
// holds: one start per seat, its id fixed by the meet and the seat, so a copy is
// the same start. A seat whose start the broker did not take is declined
// `unavailable`, on the record and in c's answers, and its claim given back,
// rather than recorded called with nothing to start it.
func (e *Engine) startMeetSeats(ctx context.Context, m meet.Meet, c standingCall, msg types.MeetMessage) {
	unstarted := map[string]meetSeatAnswer{}
	for _, p := range m.Participants {
		answer := c.answers[p.Key()]
		if p.Run != "" || p.State != meet.StateCalled || answer.State != meet.StateCalled {
			continue
		}
		err := e.publishMeetStart(ctx, m, c.caller, msg, p, answer.Claim)
		if err == nil {
			continue
		}
		log.WarnContext(ctx, "meet_start_unpublished", "meet", m.ID.String(), "seat", p.Seat,
			"error", err.Error(), "detail", "the seat is declined, unless the start reached it regardless")
		stood, err := e.declineMeetSeat(ctx, meetWriterOf(c.caller), m.ID, p.Seat, meet.ReasonUnavailable)
		switch {
		case err != nil:
			log.WarnContext(ctx, "meet_decline_unrecorded", "meet", m.ID.String(), "seat", p.Seat,
				"error", err.Error(), "detail", "the seat stays called on the record, and nothing starts it")
		case !stood:
			// THE START REACHED ITS SEAT, whatever its publish answered.
			continue
		}
		unstarted[p.Seat], c.answers[p.Seat] = answer, declined(p.Seat, meet.ReasonUnavailable)
	}
	e.releaseMeet(ctx, m.ID, unstarted, c.asked)
}

// publishMeetStart publishes p's start of m, about the work p is met on ([Engine.metWork]):
// one hop past the caller, on the caller's chain, under the caller's turn. A session that
// cannot be found starts nothing: its slot was claimed for it, and the call says so.
func (e *Engine) publishMeetStart(ctx context.Context, m meet.Meet, caller sandbox.PendingRun,
	msg types.MeetMessage, p meet.Participant, claim uuid.UUID) error {

	id, err := e.seatID(p.Seat)
	if err != nil {
		return err
	}
	if e.backends == nil || e.backends.Queue == nil {
		return fmt.Errorf("engine: no broker to start %s on", p.Seat)
	}
	conversation, item, err := e.metWork(ctx, m, p)
	if err != nil {
		return err
	}
	msg.Conversation, msg.WorkItem = conversation, itemCopy(item)
	ev := events.New(m.Start(claim, p.Seat, msg), tracing.TraceOf(ctx))
	ev.ID = uuid.NewSHA1(m.ID, []byte(types.MeetStartType+":"+p.Seat))
	ev.Source = caller.AgentHandle
	ev.DelegationDepth = caller.DelegationDepth + 1
	ev.DelegationChain = chainWith(caller.DelegationChain, caller.AgentHandle)
	ev.ParentTurnID = caller.TurnID
	// THE CONVERSATION THE SEAT IS MET IN, as the partition and the identity both:
	// the started turn continues the seat's session for it.
	notify.Stamp(ev, conversation, conversation)
	return e.backends.Queue.Publish(ctx, topics.AgentControl(id), ev)
}

// chainWith is chain with handle at its end, a copy: the caller's chain is its
// row's, and appending into its spare capacity would rewrite it.
func chainWith(chain []string, handle string) []string {
	if handle == "" || slices.Contains(chain, handle) {
		return slices.Clone(chain)
	}
	return append(slices.Clone(chain), handle)
}

// declineMeetSeat records the participant key names declined in meet id for
// why, its row as by's, and tells the rest in the meet, which closes where fewer
// than two are left in it ([meet.Meet.DeclineSaid]). False where it is no longer
// called, and is left as it is.
func (e *Engine) declineMeetSeat(ctx context.Context, by meetWriter, id uuid.UUID, seat string,
	why meet.Reason) (bool, error) {

	at := e.runSteers.now().UTC()
	m, err := e.changeMeet(ctx, id, func(m meet.Meet) (meet.Meet, error) {
		if p, ok := m.Participant(seat); !ok || p.State != meet.StateCalled {
			return m, meet.ErrNoChange
		}
		return m.DeclineSaid(seat, why, at)
	}, changedAt(seat, meet.StateDeclined, at))
	e.sayOwed(ctx, m, wordSaid{at: at, by: by})
	switch {
	case errors.Is(err, meet.ErrNoChange):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("engine: %s could not be recorded declined in meet %s: %w", seat, id, err)
	}
	return true, nil
}

// itemCopy is a copy of item, which holds no reference: the caller's row and
// the meet's record each keep their own.
func itemCopy(item *types.WorkItem) *types.WorkItem {
	if item == nil {
		return nil
	}
	c := *item
	return &c
}
