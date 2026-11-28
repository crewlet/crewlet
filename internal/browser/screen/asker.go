package screen

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/signedask"
)

// The viewer's half of a watch's channel: a viewer's node asking the node
// holding a seat (the package doc's "A watch is asked of the seat's holder"),
// for the reader and the followers alike.

// askBudget is how long an ask waits for the seat's holder: the fleet's read
// budget, which every scatter answers inside (sandbox.TailReadBudget), for its
// reason. The request carries it, so the holder waits its share of it.
const askBudget = sandbox.TailReadBudget

// FleetBroker is the broker's verbs a viewer's node asks a seat's holder and
// hears a watched job's screen on: internal/queue's AskEach and Listen.
type FleetBroker interface {
	AskEach(ctx context.Context, subject string, request []byte, each func(reply []byte) bool) error
	Listen(ctx context.Context, pattern string, h queue.ListenFunc) (queue.Unsubscribe, error)
}

// FleetOptions are what a viewer's node asks the holders of seats with, and
// follows their screens with. Every field is required but Records, which only
// the followers read ([NewFollowers]).
type FleetOptions struct {
	// Node is this node's id, whose lease a watch takes.
	Node   string
	Broker FleetBroker
	// Leases are the coordination store's, which name each seat's holder.
	Leases coord.LeaseGetter
	Wires  *Wires
	// Records are the fleet's run records, which a follower reads at each
	// renewal.
	Records sandbox.PendingReader
}

// errFleetOptions is a reader or a follower asked for without what it asks
// with.
var errFleetOptions = errors.New("screen: a viewer's node asks the incarnation a seat's lease names, on its " +
	"broker, signed with its wires: FleetOptions.Node, Broker, Leases and Wires are all required, and " +
	"Records too for its followers")

// asker asks the holders of seats for one node.
type asker struct {
	node   string
	broker FleetBroker
	leases coord.LeaseGetter
	wires  *Wires
}

// newAsker is o's asker, refusing options that lack what it asks with.
func newAsker(o FleetOptions) (*asker, error) {
	if o.Node == "" || o.Broker == nil || o.Leases == nil || o.Wires == nil {
		return nil, errFleetOptions
	}
	return &asker{node: o.Node, broker: o.Broker, leases: o.Leases, wires: o.Wires}, nil
}

// ask is one question of a seat's holder: its mode, the number a watch or an
// unwatch was decided under ([Followers.draw]), and for a watch the people
// watching from this node, how many more, and what it last took.
type ask struct {
	mode     viewMode
	order    int64
	watchers []Watcher
	more     int
	after    after
}

// heard is what asking a seat's holder came to: whom the seat's lease named,
// "" where nothing held the seat or its lease could not be read, and its
// node; and the holder's word where one was believed, answered false for
// silence.
type heard struct {
	holder, node string
	reply        viewReply
	answered     bool
}

// shown is the outcome a person is shown of what asking came to, where the
// run's record left it to the holder, and the node a silent holder is on: the
// hub's own (ready or helper_silent); helper_silent for a holder serving no
// screen for a job the record says runs, which is the box's relay not
// reaching it yet; and owner_silent for silence, a seat moving or held by
// nobody, another build's answer, and a holder too busy to answer.
func (h heard) shown() (ViewOutcome, string) {
	if !h.answered {
		return OutcomeOwnerSilent, h.node
	}
	switch h.reply.Answer {
	case answerReady:
		return OutcomeReady, ""
	case answerHelperSilent, answerNoScreen, answerNotRunning:
		return OutcomeHelperSilent, ""
	}
	return OutcomeOwnerSilent, h.node
}

// servesNoScreen reports whether the holder said it holds the seat and serves
// no screen for the job: no opening of it, or one serving no browser, an
// opening that ended as it was asked among them.
func (h heard) servesNoScreen() bool {
	return h.answered && (h.reply.Answer == answerNotRunning || h.reply.Answer == answerNoScreen)
}

// ask asks the holder of run's seat q about launch, within [askBudget]: the
// incarnation the seat's lease names, on its node's view subject, believing
// only a reply bound to the request, and the incarnation's own over another
// process's of its node. Where it says moved and the lease, read again, names
// another incarnation, that one is asked within what is left of the budget.
// An error is ctx ending, or a record naming no seat; everything else the
// holder did or did not say is in what was heard.
func (a *asker) ask(ctx context.Context, run sandbox.PendingRun, launch uuid.UUID, q ask) (heard, error) {
	seat, err := uuid.Parse(run.AgentID)
	if err != nil {
		return heard{}, fmt.Errorf("screen: run %s's record names seat %q, which is no seat's id: %w", run.TurnID,
			run.AgentID, err)
	}
	askCtx, cancel := context.WithTimeout(ctx, askBudget)
	defer cancel()
	var last heard
	for {
		holder, err := coord.Holder(askCtx, a.leases, coord.SeatResource(seat))
		switch {
		case ctx.Err() != nil:
			return heard{}, ctx.Err()
		case err != nil:
			log.WarnContext(ctx, "executor_browser_view_unasked", "turn_id", run.TurnID, "seat", seat.String(),
				"error", err.Error(), "detail", "the seat's lease could not be read, so nobody was asked")
			return heard{}, nil
		case holder == "":
			return heard{}, nil
		case holder == last.holder:
			return last, nil
		}
		last = a.once(askCtx, run, seat, launch, holder, q)
		if ctx.Err() != nil {
			return heard{}, ctx.Err()
		}
		if !last.answered || last.reply.Answer != answerMoved || askCtx.Err() != nil {
			return last, nil
		}
	}
}

// readable is rep as this build reads it: a reply of another version than the
// one this build speaks is not read as this build's shape, whatever it says,
// but as an answer of another build, undeclared, as the holder answers a
// request of another version.
func readable(rep viewReply) viewReply {
	if rep.V == FleetWireVersion {
		return rep
	}
	return viewReply{V: rep.V, Request: rep.Request, Holder: rep.Holder, Answer: answerUndeclared,
		Why: fmt.Sprintf("v is %d, and this build reads %d", rep.V, FleetWireVersion)}
}

// once asks holder q about launch, the one ask of [asker.ask]: each reply is
// judged as it arrives, and one not believed (not the fleet's, under a key
// this node does not hold, or bound to another request) is logged and passed
// over while the ask goes on, since the broker names no sender. The answer of
// another process of holder's node, which can serve its subject for a moment,
// is kept only where holder says nothing.
func (a *asker) once(ctx context.Context, run sandbox.PendingRun, seat, launch uuid.UUID, holder string,
	q ask) heard {
	h := heard{holder: holder, node: config.IncarnationNode(holder)}
	deadline, _ := ctx.Deadline()
	wait := time.Until(deadline)
	if wait <= 0 {
		// NOTHING LEFT TO ASK WITH: a request carrying no wait is refused,
		// and the holder is silent to this ask, as it would be.
		log.DebugContext(ctx, "executor_browser_view_unanswered", "turn_id", run.TurnID, "node", h.node,
			"error", "the ask's budget was spent before it could be asked")
		return h
	}
	req := viewRequest{V: FleetWireVersion, ID: signedask.NewID(), Deadline: deadline,
		BudgetMS: signedask.WaitMS(wait), Holder: holder, Node: a.node, Seat: seat, TurnID: run.TurnID,
		LaunchID: launch, Mode: q.mode, Order: q.order, Watchers: q.watchers, More: q.more, After: q.after}
	sealed, err := a.wires.views.SealRequest(req)
	if err != nil {
		log.ErrorContext(ctx, "executor_browser_view_unasked", "turn_id", run.TurnID, "error", err.Error())
		return h
	}
	var other viewReply
	err = a.broker.AskEach(ctx, viewSubject(h.node), sealed, func(raw []byte) bool {
		rep, why, unreadable := a.wires.views.OpenReply(raw, req.ID)
		switch {
		case unreadable != nil:
			// THE FLEET SIGNED IT FOR THIS ASK and this build cannot read
			// it: a newer holder, whose answer nothing else replaces.
			log.WarnContext(ctx, "executor_browser_view_unreadable", "turn_id", run.TurnID, "node", h.node,
				"error", unreadable.Error())
			return false
		case why != "":
			log.WarnContext(ctx, "executor_browser_view_reply_refused", "turn_id", run.TurnID, "node", h.node,
				"detail", why+"; still waiting for the holder's own answer")
			return true
		case rep.Holder != holder:
			other = readable(rep)
			return true
		}
		h.reply, h.answered = readable(rep), true
		return false
	})
	if !h.answered && other.Request != "" {
		h.reply, h.answered = other, true
	}
	switch {
	case !h.answered:
		log.DebugContext(ctx, "executor_browser_view_unanswered", "turn_id", run.TurnID, "node", h.node,
			"error", fmt.Sprint(err))
	case h.reply.Answer == answerUndeclared:
		log.WarnContext(ctx, "executor_browser_view_undeclared", "turn_id", run.TurnID, "node", h.node,
			"detail", "the holder is of another build: "+h.reply.Why)
	case h.reply.Answer == answerInvalid:
		log.ErrorContext(ctx, "executor_browser_view_invalid", "turn_id", run.TurnID, "node", h.node,
			"detail", "the holder found the request past a bound: "+h.reply.Why)
	}
	return h
}
