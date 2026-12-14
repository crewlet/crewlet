package screen

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser/holderask"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// The viewer's half of a watch's channel: a viewer's node asking the node
// holding a seat (the package doc's "A watch is asked of the seat's holder"),
// for the reader and the followers alike, through internal/browser/holderask.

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

// asker asks the holders of seats on the view channel for one node.
type asker struct {
	node  string
	views *holderask.Asker[viewRequest, viewReply]
}

// newAsker is o's asker, refusing options that lack what it asks with.
func newAsker(o FleetOptions) (*asker, error) {
	if o.Node == "" || o.Broker == nil || o.Leases == nil || o.Wires == nil {
		return nil, errFleetOptions
	}
	views, err := holderask.New(holderask.Options[viewRequest, viewReply]{Broker: o.Broker, Leases: o.Leases,
		Wire: o.Wires.views, Version: FleetWireVersion, Subject: viewSubject, Budget: askBudget,
		Event: "executor_browser_view", Log: log})
	if err != nil {
		return nil, fmt.Errorf("screen: the asker of the view channel: %w", err)
	}
	return &asker{node: o.Node, views: views}, nil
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

// heard is what asking a seat's holder on the view channel came to.
type heard holderask.Heard[viewReply]

// word is the holder's word on what asking came to, where the run's record
// left the outcome to it ([tell]): the hub's own (ready or helper_silent);
// helper_silent for a holder serving no screen for a job the record says runs,
// which is the box's relay not reaching it yet; and owner_silent, naming the
// node asked, for silence, a seat moving or held by nobody, another build's
// answer, and a holder too busy to answer.
func (h heard) word() word {
	if !h.Answered {
		return word{outcome: OutcomeOwnerSilent, node: h.Node}
	}
	switch h.Reply.Answer {
	case answerReady:
		return word{outcome: OutcomeReady, own: true}
	case answerHelperSilent:
		return word{outcome: OutcomeHelperSilent, own: true}
	case answerNoScreen, answerNotRunning:
		return word{outcome: OutcomeHelperSilent}
	}
	return word{outcome: OutcomeOwnerSilent, node: h.Node}
}

// servesNoScreen reports whether the holder said it holds the seat and serves
// no screen for the job: no opening of it, or one serving no browser, an
// opening that ended as it was asked among them.
func (h heard) servesNoScreen() bool {
	return h.Answered && (h.Reply.Answer == answerNotRunning || h.Reply.Answer == answerNoScreen)
}

// ask asks the holder of run's seat q about launch, on the view channel
// ([holderask.Asker.Ask]). An error is ctx ending, or a record naming no seat;
// everything else the holder did or did not say is in what was heard.
func (a *asker) ask(ctx context.Context, run sandbox.PendingRun, launch uuid.UUID, q ask) (heard, error) {
	seat, err := uuid.Parse(run.AgentID)
	if err != nil {
		return heard{}, fmt.Errorf("screen: run %s's record names seat %q, which is no seat's id: %w", run.TurnID,
			run.AgentID, err)
	}
	h, err := a.views.Ask(ctx, viewRequest{Node: a.node, Seat: seat, TurnID: run.TurnID, LaunchID: launch,
		Mode: q.mode, Order: q.order, Watchers: q.watchers, More: q.more, After: q.after})
	return heard(h), err
}
