package holderask

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/signedask"
)

// The answers every holder's channel gives alike, whatever else it answers,
// and the only ones the loop acts on: each channel's own list of answers
// declares them as these words.
const (
	// Moved is a seat the answering process does not hold, not yet or no
	// longer, or a request naming another process of its node: the ask
	// follows the seat's lease to the incarnation it names next.
	Moved = "moved"
	// Undeclared is a request of another build: a version, or a member,
	// the holder does not read.
	Undeclared = "undeclared"
	// Invalid is a request the holder found past one of its bounds.
	Invalid = "invalid"
)

// Broker is the broker's verb a seat's holder is asked with: internal/queue's
// AskEach.
type Broker interface {
	AskEach(ctx context.Context, subject string, request []byte, each func(reply []byte) bool) error
}

// Request is a channel's request as the loop asks it.
type Request[Q any] interface {
	signedask.Request
	// About is the seat whose holder the request is for, and the run it
	// asks about, which the ask's lines name.
	About() (seat uuid.UUID, turn string)
	// Bound is the request bound to one ask of a holder ([Binding]).
	Bound(Binding) Q
}

// Binding is what the loop sets on a request for each holder it asks: the
// version this build speaks on the channel, the id and deadline signedask
// binds it under (the deadline the budget's end), the wait its asker still
// waits, in whole milliseconds rounded up (signedask.WaitMS), and the
// incarnation asked, the only process that answers for the seat.
type Binding struct {
	V        int
	ID       string
	Deadline time.Time
	BudgetMS int64
	Holder   string
}

// Reply is a channel's reply as the loop reads it.
type Reply[R any] interface {
	signedask.Reply
	// Said is the reply in the loop's words.
	Said() Said
	// Foreign is the reply as another build's answer, saying why: answered
	// [Undeclared], and carrying nothing of this build's shape.
	Foreign(why string) R
}

// Said is a reply in the loop's words: the version it was sent in, the
// incarnation that answered, its answer and why.
type Said struct {
	V      int
	Holder string
	Answer string
	Why    string
}

// Heard is what asking a seat's holder came to: whom the seat's lease named,
// "" where nothing held the seat or its lease could not be read, and its node;
// and the holder's reply where one was believed, Answered false for silence.
type Heard[R any] struct {
	Holder, Node string
	Reply        R
	Answered     bool
}

// Options are what a node asks the holders of seats on one channel with.
// Every field is required, and the version and the budget above zero.
type Options[Q Request[Q], R Reply[R]] struct {
	// Broker carries the asks.
	Broker Broker
	// Leases are the coordination store's, which name each seat's holder.
	Leases coord.LeaseGetter
	// Wire signs the channel's requests and opens its replies.
	Wire *signedask.Channel[Q, R]
	// Version is the one this build speaks on the channel: each request is
	// sent in it, and a reply in another is read as another build's.
	Version int
	// Subject is the subject node answers the channel on.
	Subject func(node string) string
	// Budget bounds a whole ask, a move followed included.
	Budget time.Duration
	// Event is the stem of the ask's lines' names: Event+"_unasked",
	// "_unanswered", "_unreadable", "_reply_refused", "_undeclared" and
	// "_invalid".
	Event string
	// Log is the channel's package's logger, so the lines carry its
	// component.
	Log *slog.Logger
}

// errOptions is an asker asked for without what it asks with.
var errOptions = errors.New("holderask: an asker reads a seat's lease and asks its holder on a broker, " +
	"over a signed channel's subject, in its version, within its budget, logging under its event: " +
	"Options.Broker, Leases, Wire, Subject, Event and Log are all required, and Version and Budget above zero")

// Asker asks the holders of seats on one channel for one node. Safe for
// concurrent use.
type Asker[Q Request[Q], R Reply[R]] struct {
	o Options[Q, R]
}

// New is an asker on o's channel, refusing options that lack what it asks
// with.
func New[Q Request[Q], R Reply[R]](o Options[Q, R]) (*Asker[Q, R], error) {
	if o.Broker == nil || o.Leases == nil || o.Wire == nil || o.Subject == nil || o.Event == "" ||
		o.Log == nil || o.Version <= 0 || o.Budget <= 0 {
		return nil, errOptions
	}
	return &Asker[Q, R]{o: o}, nil
}

// Ask asks the holder of the seat q is about, within the channel's budget: the
// incarnation the seat's lease names, on its node's subject, believing only a
// reply bound to the request, and the incarnation's own over another process
// of its node. Where it says moved and the lease, read again, names another
// incarnation, that one is asked within what is left of the budget. An error
// is ctx ending; everything else the holder did or did not say is in what was
// heard.
func (a *Asker[Q, R]) Ask(ctx context.Context, q Q) (Heard[R], error) {
	seat, turn := q.About()
	askCtx, cancel := context.WithTimeout(ctx, a.o.Budget)
	defer cancel()
	var last Heard[R]
	for {
		holder, err := coord.Holder(askCtx, a.o.Leases, coord.SeatResource(seat))
		switch {
		case ctx.Err() != nil:
			return Heard[R]{}, ctx.Err()
		case err != nil:
			a.o.Log.WarnContext(ctx, a.o.Event+"_unasked", "turn_id", turn, "seat", seat.String(),
				"error", err.Error(), "detail", "the seat's lease could not be read, so nobody was asked")
			return Heard[R]{}, nil
		case holder == "":
			return Heard[R]{}, nil
		case holder == last.Holder:
			return last, nil
		}
		last = a.once(askCtx, turn, holder, q)
		if ctx.Err() != nil {
			return Heard[R]{}, ctx.Err()
		}
		if !last.Answered || last.Reply.Said().Answer != Moved || askCtx.Err() != nil {
			return last, nil
		}
	}
}

// readable is rep as this build reads it: a reply in another version than the
// one this build speaks on the channel is not read as this build's shape,
// whatever it says, but as another build's answer, undeclared, as a holder
// answers a request in another version.
func (a *Asker[Q, R]) readable(rep R) R {
	if v := rep.Said().V; v != a.o.Version {
		return rep.Foreign(fmt.Sprintf("v is %d, and this build reads %d", v, a.o.Version))
	}
	return rep
}

// once asks holder q, the one ask of [Asker.Ask]: each reply is judged as it
// arrives, and one not believed (not the fleet's, under a key this node does
// not hold, or bound to another request) is logged and passed over while the
// ask goes on, since the broker names no sender. The answer of another process
// of holder's node, which can serve its subject for a moment, is kept only
// where holder says nothing.
func (a *Asker[Q, R]) once(ctx context.Context, turn, holder string, q Q) Heard[R] {
	h := Heard[R]{Holder: holder, Node: config.IncarnationNode(holder)}
	deadline, _ := ctx.Deadline()
	wait := time.Until(deadline)
	if wait <= 0 {
		// NOTHING LEFT TO ASK WITH: a request carrying no wait is refused,
		// and the holder is silent to this ask, as it would be.
		a.o.Log.DebugContext(ctx, a.o.Event+"_unanswered", "turn_id", turn, "node", h.Node,
			"error", "the ask's budget was spent before it could be asked")
		return h
	}
	req := q.Bound(Binding{V: a.o.Version, ID: signedask.NewID(), Deadline: deadline,
		BudgetMS: signedask.WaitMS(wait), Holder: holder})
	sealed, err := a.o.Wire.SealRequest(req)
	if err != nil {
		a.o.Log.ErrorContext(ctx, a.o.Event+"_unasked", "turn_id", turn, "error", err.Error())
		return h
	}
	id, _ := req.Binding()
	var other R
	var otherHeard bool
	err = a.o.Broker.AskEach(ctx, a.o.Subject(h.Node), sealed, func(raw []byte) bool {
		rep, why, unreadable := a.o.Wire.OpenReply(raw, id)
		switch {
		case unreadable != nil:
			// THE FLEET SIGNED IT FOR THIS ASK and this build cannot read
			// it: a newer holder, whose answer nothing else replaces.
			a.o.Log.WarnContext(ctx, a.o.Event+"_unreadable", "turn_id", turn, "node", h.Node,
				"error", unreadable.Error())
			return false
		case why != "":
			a.o.Log.WarnContext(ctx, a.o.Event+"_reply_refused", "turn_id", turn, "node", h.Node,
				"detail", why+"; still waiting for the holder's own answer")
			return true
		case rep.Said().Holder != holder:
			other, otherHeard = a.readable(rep), true
			return true
		}
		h.Reply, h.Answered = a.readable(rep), true
		return false
	})
	if !h.Answered && otherHeard {
		h.Reply, h.Answered = other, true
	}
	if !h.Answered {
		a.o.Log.DebugContext(ctx, a.o.Event+"_unanswered", "turn_id", turn, "node", h.Node,
			"error", fmt.Sprint(err))
		return h
	}
	switch said := h.Reply.Said(); said.Answer {
	case Undeclared:
		a.o.Log.WarnContext(ctx, a.o.Event+"_undeclared", "turn_id", turn, "node", h.Node,
			"detail", "the holder is of another build: "+said.Why)
	case Invalid:
		a.o.Log.ErrorContext(ctx, a.o.Event+"_invalid", "turn_id", turn, "node", h.Node,
			"detail", "the holder found the request past a bound: "+said.Why)
	}
	return h
}
