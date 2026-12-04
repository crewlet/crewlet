package builtin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
)

// SteerTurnTool is the tool's wire name.
const SteerTurnTool = "steer_turn"

// SteerAskBudget is how long steer_turn waits for the node running the turn to
// answer, PER ASK: a note may take two (the probe naming the turn's seat, then
// the offer), so a person waits at most twice this.
//
// TWO SECONDS: one broker round trip (milliseconds on a healthy fleet) plus
// room for a node mid-GC or mid-heartbeat, the fleet's history scatter's
// budget, since a person is waiting on a button. Too tight shows rather than
// hides: a note cut short answers `unknown`, never a false refusal. UNMEASURED
// on a large fleet under load; raise it if `unknown` appears on a healthy one.
const SteerAskBudget = 2 * time.Second

// FleetAsker scatters one request on the queue's ephemeral verb — see
// [queue.EventQueue.Ask].
type FleetAsker interface {
	Ask(ctx context.Context, subject string, request []byte, want int) ([][]byte, error)
}

// SteerDeps are steer_turn's dependencies.
type SteerDeps struct {
	// Asker reaches every node, one of which runs a turn that has not
	// launched its executor yet. Nil omits the tool.
	Asker FleetAsker

	// Wire signs every request the tool scatters and verifies every reply
	// under the fleet keyring ([steer.Channel], internal/signedask), the
	// node's own. Required with Asker: the running node offers a note as the
	// person it names on this node's decision that they may, so an unverified
	// note could be anybody's on the broker, and an unverified reply could
	// name whichever seat the caller leads.
	Wire *signedask.Channel[steer.Request, steer.Reply]

	// Runs is where a turn's notes wait once it has launched its executor
	// ([RunSteers]). Required with Asker: asking only the scatter would send
	// every note for a launched turn to nobody.
	Runs RunSteers

	// Actor is who sends the note, off the caller's own credential as every
	// operator write resolves it ([PrincipalActor]), so a person bound to a
	// seat sends AS that seat, kind human, with their credential beside it.
	// Its operation key ([Actor.OperationSeed]) is the note's id. Required
	// with Asker.
	Actor func(ctx context.Context, turn *turnctx.Turn) (Actor, error)
}

// RunSteers is where a turn's notes wait from the launch of its executor to
// the turn's end: the run's own record in the coordination store, sealed
// (internal/engine, runsteer.go, and ADR-0067). Declared here, by the consumer.
type RunSteers interface {
	// Seat is the seat the turn's run serves, as the record's sealed anchor
	// names it. Found false where the turn has no run record — it has not
	// launched one, or it has ended. An error is a record that could not be
	// read, which decides nothing.
	Seat(ctx context.Context, turnID string) (RunSeat, bool, error)

	// File files the note on the turn's run record and answers what became
	// of it. An error is a filing that may not have landed; a retry is the
	// same note, so it is never taken twice.
	File(ctx context.Context, turnID string, note steer.Note) (RunFiled, error)
}

// RunSeat is the seat a turn's run serves, as its record names it or, before
// the turn has one, the node running it: its derived agent id, which a
// person's authority is decided on ([RunSeat.Owner]), and its handle, a label.
type RunSeat struct {
	Agent  string
	Handle string

	// Unverified is set, and the seat empty, where the anchor names no seat
	// anybody can vouch for: [steer.ErrSeatUnnamed], [steer.ErrSeatUnverified],
	// or [steer.ErrSeatKeyUnknown] for one sealed under a key this node does
	// not hold. A VERDICT, NEVER A SENTENCE: the tool words it per reader
	// ([unopenedRefusal]). No authority is decided on it.
	Unverified error
}

// Owner is the handle a person's authority over the turn is decided on (its
// [authz.Object.Owner]): the one rule naming a run's seat, for every reader.
// The agent id decides, the handle being a label, so it is the seat's handle in
// company, the running org. Where company holds no seat under that id, it is
// the named handle, else the id: a seat retired since, which nobody leads, so
// only admin would have passed, or any seat once the company is renamed, which
// gives every seat a new id and keeps its handle. False where no seat is named
// at all, an unverified one among them.
func (s RunSeat) Owner(company *org.Organization) (string, bool) {
	id, err := uuid.Parse(s.Agent)
	if err != nil || id == uuid.Nil {
		return "", false
	}
	if company != nil {
		if seat := company.AgentSeatByID(id); seat != nil {
			return seat.Handle(), true
		}
	}
	if s.Handle != "" {
		return s.Handle, true
	}
	return id.String(), true
}

// RunFiled is what became of a note filed on a turn's run record.
type RunFiled struct {
	Status      steer.Status
	Reads       steer.Reads
	AgentHandle string
}

// steerTurn sends a note to a running turn (internal/agent/steer). Once the
// turn has launched its executor the note is filed on the RUN'S RECORD, which
// every node reads; before that it is SCATTERED to the fleet ([steer.Request])
// and the node holding the turn's box answers. That node files what it held,
// and any late offer, on the record at launch, so a note that just missed the
// record still lands. Only the seat's lead or an admin steers
// ([steerTurn.maySteer]).
//
// It answers `pending` with `reads` (`next_step` or `after_answer`; its fate is
// recorded as `agent_turn_steered`); `unknown` where no node answered an offer
// in time, safe to resend as the retry carries the same request id; the turn's
// `not_running`, `notes_full` or `notes_spent`; else [nodeFailure]'s answer.
type steerTurn struct {
	deps      SteerDeps
	authorize Authorizer

	// org resolves the seat a record or a probe names by its id
	// ([RunSeat.Owner]), per call because a config apply replaces the chart.
	org func() *org.Organization
}

var _ tools.SeatCallable = (*steerTurn)(nil)

func (t *steerTurn) Name() string { return SteerTurnTool }

func (t *steerTurn) Description() string {
	return "Send a short note to an agent's turn while it is running. The turn " +
		"reads it at its next step, as a correction or addition to the work it " +
		"has in hand, and keeps to it for the rest of the turn: a note sent while " +
		"the turn's executor works in its box reaches it between its steps, and is read by " +
		"the review that judges its work and by every launch the turn makes after it; one " +
		"sent while the executor waits on a person's answer is read once the turn resumes. " +
		"Use it to " +
		"redirect work you can see going the wrong way; for anything longer than " +
		"a paragraph, or for work the turn has not started, write on the work " +
		"item instead. Find running turns and their ids on the live view. Only " +
		"the seat's lead, or an admin, may steer its turn."
}

func (t *steerTurn) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"turn_id": map[string]any{
				"type":        "string",
				"description": "The running turn's id — its `turn_id` on the live view.",
			},
			"note": map[string]any{
				"type": "string",
				"description": fmt.Sprintf("What the turn should take into account, "+
					"as its agent should read it. At most %d characters.", steer.MaxNoteRunes),
			},
		},
		"required": []any{"turn_id", "note"},
	}
}

func (t *steerTurn) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *steerTurn) CallForTurn(ctx context.Context, turn *turnctx.Turn,
	args map[string]any) (tools.Result, error) {

	if t.deps.Asker == nil || t.deps.Actor == nil || t.deps.Wire == nil || t.deps.Runs == nil {
		return refusedBy(tools.RefusalUnavailable, waitless(), SteerTurnTool+
			" is unavailable: this surface was built without a way to reach the fleet."), nil
	}
	actor, err := t.deps.Actor(ctx, turn)
	if err != nil {
		//nolint:nilerr // A tool failure is a RESULT the caller reads.
		return refused(tools.RefusalForbidden, SteerTurnTool+
			" sends a note as the person whose credential calls it, and this call carries none."), nil
	}
	turnID := strings.TrimSpace(argString(args, "turn_id"))
	if turnID == "" {
		return failed(SteerTurnTool + " needs a `turn_id` — the running turn's id."), nil
	}
	note := strings.TrimSpace(argString(args, "note"))
	if invalid := steer.Validate(note); invalid != nil {
		var long *steer.TooLongError
		if errors.As(invalid, &long) {
			return failed(fmt.Sprintf("That `note` is %d characters and a note may be "+
				"at most %d: a turn reads it between two steps, beside its task. "+
				"Put the detail on the work item and send a note saying where it is.",
				long.Runes, steer.MaxNoteRunes)), nil
		}
		return failed(SteerTurnTool + " needs a `note` — what the running turn should take into account."), nil
	}
	// THE RUN'S RECORD FIRST: where it exists it is where the note goes, and
	// the seat it names is the one authority is decided on.
	seat, recorded, refusal := t.runSeat(ctx, turnID)
	if refusal != nil {
		return *refusal, nil
	}
	if denied := t.maySteer(ctx, turnID, seat, recorded); denied != nil {
		return *denied, nil
	}

	// THE NOTE'S IDENTITY IS THE REQUEST'S, so a person's retry is one note.
	// The actor's seed ([Actor.OperationSeed]) is, on the act route, the
	// dashboard's per-gesture `Idempotency-Key` scoped to its sender
	// (internal/api/opkey), which that route answers as `op_id`, so the note
	// in `agent_turn_steered` names the request the person's surface holds.
	// NOT [Actor.Operation]: only a WORK tool binds one
	// ([WorkDeps.bindOperation]), so here it is empty and every retry would be
	// a new note read twice. A transport naming no operation (an operator's
	// assistant over MCP) sends a new note every call, which is what it is.
	noteID := actor.OperationSeed()
	if noteID == "" {
		noteID = uuid.NewString()
	}
	if recorded {
		return t.file(ctx, turnID, steer.Note{
			ID: noteID, Text: note, By: actor.Handle, ByKind: iam.ActorKind(actor.Kind),
			OperatorID: actor.OperatorID,
		})
	}
	reply, answered, refusal := t.ask(ctx, steer.Request{
		Version: steer.WireVersion, TurnID: turnID, NoteID: noteID, Note: note,
		By: actor.Handle, ByKind: iam.ActorKind(actor.Kind), OperatorID: actor.OperatorID,
	})
	if refusal != nil {
		return *refusal, nil
	}
	if answered && reply.Unverified != nil {
		return unverifiedRefusal(ctx, turnID, reply), nil
	}
	if !answered {
		log.WarnContext(ctx, "steer_turn_unanswered",
			"turn_id", turnID, "note_id", noteID, "budget", SteerAskBudget.String())
		return jsonResult(map[string]any{
			"turn_id": turnID, "note_id": noteID, "outcome": string(statelog.OutcomeUnknown),
		})
	}
	reads := reply.Reads
	if reads == "" {
		reads = steer.ReadsNextStep
	}
	return t.answered(turnID, noteID, reply.Status, reads, reply.AgentHandle)
}

// file files a note on the turn's run record — see [RunSteers.File].
func (t *steerTurn) file(ctx context.Context, turnID string, note steer.Note) (tools.Result, error) {
	fileCtx, cancel := context.WithTimeout(ctx, SteerAskBudget)
	defer cancel()
	filed, err := t.deps.Runs.File(fileCtx, turnID, note)
	if err != nil {
		// A CONDITION IS LOGGED HERE, with the turn and the note id, since
		// [nodeFailure] logs only a fault: the store may have taken the note
		// anyway, and its id tells a later delivery from a second note.
		if _, condition := Condition(err); condition {
			log.WarnContext(ctx, "steer_turn_unfiled", "turn_id", turnID, "note_id", note.ID,
				"error", err.Error())
		}
		return nodeFailure(ctx, SteerTurnTool, err, fmt.Sprintf("Could not file the note on "+
			"the record of turn %s's executor", clip(turnID)), ""), nil
	}
	return t.answered(turnID, note.ID, filed.Status, filed.Reads, filed.AgentHandle)
}

// answered is what the turn said of the note, each in the class the person's
// surface acts on — a note accepted, refused or answered with a status this
// build does not know.
func (t *steerTurn) answered(turnID, noteID string, status steer.Status, reads steer.Reads,
	handle string,
) (tools.Result, error) {
	switch status {
	case steer.StatusAccepted:
		return jsonResult(map[string]any{
			"turn_id": turnID, "note_id": noteID, "agent_handle": handle,
			"outcome": string(statelog.OutcomePending), "reads": string(reads),
		})
	case steer.StatusClosed:
		return refused(tools.RefusalNotRunning, fmt.Sprintf("Turn %s is not running: "+
			"it has ended, so nothing will read a note. Nothing was sent.",
			clip(turnID))), nil
	case steer.StatusFull:
		// THE TURN'S STATE, which clears on its own: it reads its notes
		// at its next step.
		return refused(tools.RefusalNotesFull, fmt.Sprintf("This turn already has %d "+
			"notes it hasn't read yet, so nothing was sent. Send it again once it "+
			"reads them, at its next step.", steer.MaxPendingNotes)), nil
	case steer.StatusSpent:
		return refused(tools.RefusalNotesSpent, fmt.Sprintf("Turn %s has been sent the %d "+
			"notes a turn takes. Nothing was sent: put the rest on the work item, where "+
			"this turn and every later one can read it.", clip(turnID), steer.MaxTurnNotes)), nil
	}
	// A STATUS THIS BUILD DOES NOT KNOW, from a newer peer. Whether the note
	// was taken is exactly what this node cannot tell.
	return jsonResult(map[string]any{
		"turn_id": turnID, "note_id": noteID, "agent_handle": handle,
		"outcome": string(statelog.OutcomeUnknown),
	})
}

// runSeat reads the turn's run record for the seat it names. recorded is false
// where the turn has none; a refusal is a record that could not be read, which
// decides nothing and sends nothing.
func (t *steerTurn) runSeat(ctx context.Context, turnID string) (RunSeat, bool, *tools.Result) {
	readCtx, cancel := context.WithTimeout(ctx, SteerAskBudget)
	defer cancel()
	seat, recorded, err := t.deps.Runs.Seat(readCtx, turnID)
	if err != nil {
		// A CONDITION IS WRITTEN HERE, with the turn, since [nodeFailure]
		// logs only a fault.
		if _, condition := Condition(err); condition {
			log.WarnContext(ctx, "steer_turn_record_unread", "turn_id", turnID,
				"error", err.Error())
		}
		return RunSeat{}, false, refusalOf(nodeFailure(ctx, SteerTurnTool, err,
			fmt.Sprintf("Could not read the record of turn %s's executor", clip(turnID)),
			"Nothing was sent."))
	}
	return seat, recorded, nil
}

// maySteer decides whether the caller may steer turnID: the turn's seat's lead
// or an admin ([authz.ActionTurnSteer]), never any reader, since everybody
// reads the overview. Nil admits. It decides first on the turn as named,
// unresolved ([authz.Object.Unresolved]): admin admits, and a caller who leads
// nobody gets exactly the refusal of a seat they do not lead. Only then is the
// seat read: off the run record's SEALED ANCHOR, written at launch so nobody
// who can rewrite the record in the clear moves authority onto another seat,
// or, with no record, from a fleet PROBE, which offers nothing. The decision is
// taken again on that seat, as [RunSeat.Owner] names it; a turn's seat never
// changes, so read and filing agree.
func (t *steerTurn) maySteer(ctx context.Context, turnID string, seat RunSeat, recorded bool) *tools.Result {
	if t.authorize == nil {
		refusal := authorityRefusal(SteerTurnTool, ErrNoAuthorizer)
		return &refusal
	}
	// THE TURN AS NAMED, so its owner is one no login or seat handle can equal
	// ([unresolvedName]); not the turn's id, which has a seat handle's shape.
	err := t.authorize(ctx, authz.ActionTurnSteer, authz.Object{
		Kind: authz.KindPerson, ID: turnID, Owner: unresolvedName, Unresolved: true,
	})
	switch {
	case err == nil:
		return nil
	case !errors.Is(err, authz.ErrUnresolved):
		refusal := authorityRefusal(SteerTurnTool, err)
		return &refusal
	}
	if recorded {
		// THE RECORD'S ANCHOR, and nothing else: no scatter is asked about a
		// turn whose run record already names its seat.
		if seat.Unverified != nil {
			return refusalOf(unopenedRefusal(turnID, seat.Unverified))
		}
		owner, named := seat.Owner(t.company())
		if !named {
			return refusalOf(refusedBy(tools.RefusalUnavailable, waitless(), fmt.Sprintf("The "+
				"record of turn %s's executor names no seat, so whether you may steer it "+
				"cannot be decided. Nothing was sent.", clip(turnID))))
		}
		return askAuthority(ctx, t.authorize, authz.ActionTurnSteer,
			authz.Object{Kind: authz.KindPerson, ID: turnID, Owner: owner})
	}
	reply, answered, refusal := t.ask(ctx, steer.Request{
		Version: steer.WireVersion, TurnID: turnID, Probe: true,
	})
	switch {
	case refusal != nil:
		return refusal
	case !answered:
		// NOTHING WAS OFFERED, so this is not the offer's `unknown`: no
		// note is in flight to be uncertain about.
		return refusalOf(refusedBy(tools.RefusalUnavailable, waits(), fmt.Sprintf("No node "+
			"answered for turn %s within %s: it is not running anywhere, or the node "+
			"running it did not answer in time. Nothing was sent; try again.",
			clip(turnID), SteerAskBudget)))
	case reply.Unverified != nil:
		return refusalOf(unverifiedRefusal(ctx, turnID, reply))
	}
	owner, named := RunSeat{Agent: reply.Agent, Handle: reply.AgentHandle}.Owner(t.company())
	if !named {
		return refusalOf(refusedBy(tools.RefusalUnavailable, waits(), fmt.Sprintf("The node "+
			"running turn %s could not name the seat it runs for, so whether you may "+
			"steer it cannot be decided. Nothing was sent; try again shortly.",
			clip(turnID))))
	}
	return askAuthority(ctx, t.authorize, authz.ActionTurnSteer,
		authz.Object{Kind: authz.KindPerson, ID: turnID, Owner: owner})
}

// company is the running org a seat is named in ([RunSeat.Owner]), nil where
// this surface was built without one.
func (t *steerTurn) company() *org.Organization {
	if t.org == nil {
		return nil
	}
	return t.org()
}

// ask scatters one request and returns the reply that answers for its turn.
// answered is false when no node did within [SteerAskBudget]; a refusal is
// the ask itself failing, which sent nothing anywhere.
//
// SIGNED AND BOUND, every time: a fresh id per ask (a probe and its offer are
// two requests) and the ask's own deadline, which is how long a node
// remembers the id; a reply is believed only where it verifies and answers it.
func (t *steerTurn) ask(ctx context.Context, req steer.Request) (steer.Reply, bool, *tools.Result) {
	askCtx, cancel := context.WithTimeout(ctx, SteerAskBudget)
	defer cancel()
	req.ID = signedask.NewID()
	req.Deadline, _ = askCtx.Deadline()
	request, err := t.deps.Wire.SealRequest(req)
	if err != nil {
		// A FAULT: the request is this build's own struct, bound here, so
		// a seal that fails fails the same way every time.
		return steer.Reply{}, false, refusalOf(faulted(ctx, SteerTurnTool, err,
			SteerTurnTool+" could not sign its request: "+faultSaid+". Nothing was sent."))
	}
	replies, err := t.deps.Asker.Ask(askCtx, topics.SeatSteer, request, 1)
	if err != nil {
		// THE ASK COULD NOT BE MADE, so nothing was sent: `unavailable`, not
		// `unknown`, since no note is in flight.
		return steer.Reply{}, false, refusalOf(nodeFailure(ctx, SteerTurnTool, err,
			SteerTurnTool+" could not reach the fleet", "Nothing was sent."))
	}
	reply, answered := t.replyFor(ctx, replies, req)
	return reply, answered, nil
}

// replyFor is the reply that answers req, if any did. A reply the fleet did
// not sign, one signed for another request, one this build cannot read and
// one about another turn are each a node that did not answer — never an
// answer: a reply nobody can vouch for that named the caller's own report as
// the turn's seat would be the authority deciding on a forgery.
func (t *steerTurn) replyFor(ctx context.Context, replies [][]byte, req steer.Request) (steer.Reply, bool) {
	for _, raw := range replies {
		reply, why, err := t.deps.Wire.OpenReply(raw, req.ID)
		switch {
		case err != nil:
			log.WarnContext(ctx, "steer_turn_reply_unread", "turn_id", req.TurnID,
				"error", err.Error())
			continue
		case why != "":
			log.WarnContext(ctx, "steer_turn_reply_refused", "turn_id", req.TurnID,
				"detail", why)
			continue
		case reply.TurnID != req.TurnID:
			continue
		}
		return reply, true
	}
	return steer.Reply{}, false
}

// unverifiedRefusal is the running node saying it took nothing because it
// could not verify the request: unavailable on [steer.ErrUnverified], which no
// wait clears; only an operator agreeing the two nodes' keyrings does.
//
// A CONDITION, SO EACH READER HAS WORDS OF THEIR OWN: the person's sentence
// says the note was not taken and who fixes it ([ConditionSentence]); the
// calling assistant is told the same and that retrying won't help. On the act
// route, whose catalog words no condition (ADR-0060), the person gets the
// `unavailable` code's no-wait sentence and the tool's goes to the model alone.
// The running node, its keys and the turn go to this node's log, for whoever
// administers the keyring, as fields the node answered rather than its
// sentence, whose "this node" would read here as this one.
func unverifiedRefusal(ctx context.Context, turnID string, reply steer.Reply) tools.Result {
	log.WarnContext(ctx, "steer_turn_unverified", "turn_id", turnID,
		"running_node", reply.Unverified.Node, "held_keys", reply.Unverified.HeldKeys,
		"detail", "the node running the turn holds none of the keys the note is "+
			"signed under; add the key the fleet signs with to its secrets.keys")
	return refusedBy(tools.RefusalUnavailable, steer.ErrUnverified, "The node running "+
		"this turn couldn't verify the note, so it took nothing, and sending it again "+
		"won't change that. Tell the person steering that an administrator needs to "+
		"give the fleet's nodes the same keys.")
}

// unopenedRefusal is a run's record whose sealed anchor names no seat anybody
// can vouch for ([RunSeat.Unverified]): unavailable, and no wait clears any of
// them, since the launch sealed the anchor once.
//
// ONE UNDER A KEY THIS NODE DOES NOT HOLD IS THE FLEET'S NODES NOT HOLDING THE
// SAME KEYS, the fact [unverifiedRefusal] answers on the scatter, so it is told
// the same way: a condition no wait clears ([steer.ErrSeatKeyUnknown]), worded
// per reader from the one condition table. The keys and the turn are in the
// log (steer_seat_key_unknown, internal/engine). A record naming no seat, or
// an anchor that does not verify, is one no keyring opens, and says so.
func unopenedRefusal(turnID string, unverified error) tools.Result {
	switch {
	case errors.Is(unverified, steer.ErrSeatKeyUnknown):
		return refusedBy(tools.RefusalUnavailable, unverified, "Whose turn this is cannot "+
			"be decided: its executor's record names its seat under a key this node "+
			"doesn't hold, so nothing was sent, and sending it again won't change that. "+
			"Tell the person steering that an administrator needs to give the fleet's "+
			"nodes the same keys.")
	case errors.Is(unverified, steer.ErrSeatUnnamed):
		return refusedBy(tools.RefusalUnavailable, waitless(), fmt.Sprintf("Whose turn %s "+
			"is cannot be decided: its executor's record names no seat. Nothing was sent.",
			clip(turnID)))
	}
	return refusedBy(tools.RefusalUnavailable, waitless(), fmt.Sprintf("Whose turn %s is "+
		"cannot be decided: the seat its executor's record names does not verify. Nothing was "+
		"sent.", clip(turnID)))
}
