package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/nodelog"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/selfprofile"
	"github.com/crewlet/crewlet/internal/settingsfile"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/words"
)

// ANY NODE TAKES AN ORDER for any other (nodeorder.go) and passes it on as a signed ask
// (internal/signedask), so telling a node to restart needs neither its address nor an
// account on its machine. The ask names the PROCESS it is for, as it runs now: one heard
// twice, or after the restart it asked for, is for a process that is gone, and does
// nothing. A node asked about itself decides in process, so one whose broker is in
// trouble can still be told at its own address (ADR-3395).

// nodeOrderSubjectPrefix prefixes the subject each node takes its orders on.
const nodeOrderSubjectPrefix = "crewlet.fleet.node"

// nodeOrderChannel is the orders' channel, and so the stem of the two key domains its
// envelopes are signed under.
const nodeOrderChannel = "fleet.node"

// nodeOrderClockAllowance is how far the channel lets an asking node's clock and the
// asked one's stand apart, as [fleetBrokerClockAllowance] does.
const nodeOrderClockAllowance = 2 * objstore.AssumedClockSkew

// nodeOrderSubject is the subject node takes its orders on.
func nodeOrderSubject(node string) string {
	return nodeOrderSubjectPrefix + "." + coord.DocumentKey(node)
}

const (
	// nodeJudgeWait is how long a node may take to judge an order. A broker that is
	// well answers at once. At worst the copies are compared three times, for four seconds each
	// ([jetstream.Queue.OthersLack]): for who may be gone past, for what the broker needs and, where
	// that couldn't be told, for what forcing the node could lose. The members are asked three
	// times how a stream's copies stand, each up to one second ([jetstream.Queue.StreamCopies]), two
	// pauses of one second between them. That is 17 s for an order that is refused. One that is
	// taken needs no third comparison, and a change of the settings reads who the others are in its
	// place ([placeWait]). What is left writes the record, through an election of the store that keeps it
	// if need be. The node's next start is checked meanwhile ([startsAgainWait]).
	nodeJudgeWait = 20 * time.Second

	// nodeReplyMargin is what the asker waits beyond that for the answer to cross.
	nodeReplyMargin = 2 * time.Second

	// nodeServedWait is how long an order is asked again while no process is subscribed to its
	// node's subject. A broker member hears of a subscription made on another a moment after it is
	// made: at most 48 ms on a loaded machine, measured, so this leaves forty times that.
	nodeServedWait = 2 * time.Second

	// nodeServedAgain is the pause between two such asks, which cost a round trip each.
	nodeServedAgain = 50 * time.Millisecond

	// nodeDetailMax bounds the words a reply carries, as [boxArchiveDetailMax] does its
	// own: a sentence, or an error of the coordination store's at length.
	nodeDetailMax = 1 << 10
)

// NodeOrderWait bounds a whole order, asked of whichever node: the surfaces waiting on
// it wait longer still.
func NodeOrderWait() time.Duration { return nodeJudgeWait + nodeReplyMargin }

// nodeOrderWire is the orders' envelopes: one per node, both halves.
type nodeOrderWire = signedask.Channel[nodeRequest, nodeReply]

func newNodeOrderWire(ring recordseal.Source) (*nodeOrderWire, error) {
	wire, err := signedask.New[nodeRequest, nodeReply](nodeOrderChannel, ring, nodeOrderClockAllowance)
	if err != nil {
		return nil, fmt.Errorf("engine: the envelopes of the orders to nodes: %w", err)
	}
	return wire, nil
}

// nodeRequest is one order as it crosses to the node it is for, a question ([nodeSaysSettings], or one of [nodeLooks]), a
// change of the node's settings ([nodeChangesSettings]), or the word that one stays ([nodeKeepsSettings]).
type nodeRequest struct {
	// ID and Deadline bind the request ([signedask.Request]), and WaitMS is the same
	// wait for the asked node to count on its own clock ([signedask.Due]).
	ID       string    `json:"id"`
	Deadline time.Time `json:"deadline"`
	WaitMS   int64     `json:"wait_ms"`

	// To is the process the order is for (incarnation.New).
	To string `json:"to"`

	Op      NodeOp `json:"op"`
	Now     bool   `json:"now,omitempty"`
	Force   bool   `json:"force,omitempty"`
	Removes bool   `json:"removes,omitempty"`

	// Change is what to change, for [nodeChangesSettings], and Trusted whether By may change what only a person may,
	// for that and for [nodeKeepsSettings].
	Change  *settingsRequest `json:"change,omitempty"`
	Trusted bool             `json:"trusted,omitempty"`

	// Log is what is asked, for [nodeSaysLog].
	Log *nodelog.Query `json:"log,omitempty"`

	// Growth is what is asked, for [nodeSaysFleetGrowth].
	Growth *growAsked `json:"growth,omitempty"`

	// Plan is what to take part in, for [nodeGrows].
	Plan *growPlan `json:"plan,omitempty"`

	// By, ByKind and OperatorID are who asked ([NodeOrder.By]), and From the node
	// that took the request, for the asked one's log.
	By         string        `json:"by"`
	ByKind     iam.ActorKind `json:"by_kind"`
	OperatorID string        `json:"operator_id"`
	From       string        `json:"from"`
}

// Binding is the request's id and deadline ([signedask.Request]).
func (r nodeRequest) Binding() (string, time.Time) { return r.ID, r.Deadline }

func (r nodeRequest) order() NodeOrder {
	return NodeOrder{Op: r.Op, Now: r.Now, Force: r.Force, Removes: r.Removes,
		By: iam.Actor{Name: r.By, Kind: r.ByKind, OperatorID: r.OperatorID}}
}

// orderRequest is the request that says o ([nodeRequest.order]).
func orderRequest(o NodeOrder) nodeRequest {
	return nodeRequest{Op: o.Op, Now: o.Now, Force: o.Force, Removes: o.Removes,
		By: o.By.Name, ByKind: o.By.Kind, OperatorID: o.By.OperatorID}
}

// nodeReply is a node's answer to an order: what it says of itself from then on, or why
// it does nothing.
type nodeReply struct {
	Node    string `json:"node"`
	Request string `json:"request,omitempty"`

	Entry *coord.NodeAway `json:"entry,omitempty"`
	// Settings is the answer to [nodeSaysSettings], Changed that to [nodeChangesSettings], beside Entry where the node
	// restarts for it, and Kept that to [nodeKeepsSettings].
	Settings *NodeSettings        `json:"settings,omitempty"`
	Changed  *settingsOutcome     `json:"changed,omitempty"`
	Kept     *settingsfile.Change `json:"kept,omitempty"`
	// Log is the answer to [nodeSaysLog], Programs that to [nodeSaysPrograms], Profile that to [nodeSaysProfile], and Growth that to
	// [nodeSaysFleetGrowth].
	Log      *nodelog.Answer      `json:"log,omitempty"`
	Programs *machine.Programs    `json:"programs,omitempty"`
	Profile  *selfprofile.Profile `json:"profile,omitempty"`
	Growth   *growSays            `json:"growth,omitempty"`

	Code   nodeOrderCode `json:"code,omitempty"`
	Detail string        `json:"detail,omitempty"`

	// Others, Needs, Roles and Fails are who and what a refusal names.
	Others []coord.NodeAway `json:"others,omitempty"`
	Needs  *BrokerNeedsNode `json:"needs,omitempty"`
	Roles  *RolesNeedNode   `json:"roles,omitempty"`
	Fails  *WouldNotStart   `json:"fails,omitempty"`
	// HoldsMore is whether the refusal is a [HoldsMore], and Lacking, Likely and FirstStart what that says. Unwritten is
	// a [ListUnwritten], of this node. Last is the last copies of any of those, or the refusal itself.
	HoldsMore  bool        `json:"holds_more,omitempty"`
	Lacking    []string    `json:"lacking,omitempty"`
	Likely     bool        `json:"likely,omitempty"`
	FirstStart []string    `json:"first_start,omitempty"`
	Unwritten  bool        `json:"unwritten,omitempty"`
	Last       *LastCopies `json:"last,omitempty"`

	// Unchanged, Moves and Problems are what a refusal of a change of its settings names.
	Unchanged *SettingsRefusal     `json:"unchanged,omitempty"`
	Moves     []config.SettingMove `json:"moves,omitempty"`
	Problems  []config.Problem     `json:"problems,omitempty"`
}

// Answers is the id of the request this reply answers ([signedask.Reply]).
func (r nodeReply) Answers() string { return r.Request }

// nodeOrderCode is why a node does nothing it was told.
type nodeOrderCode string

const (
	nodeCodeInvalid       nodeOrderCode = "invalid"
	nodeCodeStarting      nodeOrderCode = "starting"
	nodeCodeRestarting    nodeOrderCode = "restarting"
	nodeCodeRunning       nodeOrderCode = "running"
	nodeCodeDrained       nodeOrderCode = "drained"
	nodeCodeStopping      nodeOrderCode = "stopping"
	nodeCodeStopped       nodeOrderCode = "stopped"
	nodeCodeKeptRunning   nodeOrderCode = "kept_running"
	nodeCodeOthersAway    nodeOrderCode = "others_away"
	nodeCodeNeeded        nodeOrderCode = "needed"
	nodeCodeLastCopies    nodeOrderCode = "last_copies"
	nodeCodeWouldNotStart nodeOrderCode = "would_not_start"
	nodeCodeUndecided     nodeOrderCode = "undecided"
	nodeCodeFailed        nodeOrderCode = "failed"
	nodeCodeNotRunning    nodeOrderCode = "not_running"

	// The refusals of a change of its settings: [SettingsRefusal], [config.ProcedureError], [config.FleetSettingError],
	// [PersonOnly], [SettingsInvalid] and [ErrSettingsMoved].
	nodeCodeSettingsKept      nodeOrderCode = "settings_kept"
	nodeCodeSettingsProcedure nodeOrderCode = "settings_procedure"
	nodeCodeSettingsFleet     nodeOrderCode = "settings_fleet"
	nodeCodeSettingsPerson    nodeOrderCode = "settings_person"
	nodeCodeSettingsInvalid   nodeOrderCode = "settings_invalid"
	nodeCodeSettingsMoved     nodeOrderCode = "settings_moved"
	// nodeCodeNothingToKeep is [ErrNothingToKeep].
	nodeCodeNothingToKeep nodeOrderCode = "nothing_to_keep"
	// nodeCodeNoLog is [nodelog.ErrNotKept], and nodeCodeNoEngine is [ErrNoEngine].
	nodeCodeNoLog    nodeOrderCode = "no_log"
	nodeCodeNoEngine nodeOrderCode = "no_engine"

	// nodeCodeAnotherProcess is an ask for a process that has gone since: the node
	// restarted.
	nodeCodeAnotherProcess nodeOrderCode = "another_process"
	// nodeCodeUntaken is an ask the node couldn't verify or that was past taking.
	nodeCodeUntaken nodeOrderCode = "untaken"
)

// nodeOrderRefusals are the refusals that cross as a code and are one sentinel at each
// end.
var nodeOrderRefusals = map[nodeOrderCode]error{
	nodeCodeInvalid:        ErrInvalidNodeOrder,
	nodeCodeStarting:       ErrNodeStarting,
	nodeCodeRestarting:     ErrNodeRestarting,
	nodeCodeRunning:        ErrNodeRunning,
	nodeCodeDrained:        ErrNodeDrained,
	nodeCodeStopping:       ErrNodeStopping,
	nodeCodeStopped:        ErrNodeStopped,
	nodeCodeKeptRunning:    ErrNodeKeptRunning,
	nodeCodeUndecided:      ErrNodeUndecided,
	nodeCodeNotRunning:     ErrNodeNotRunning,
	nodeCodeSettingsMoved:  ErrSettingsMoved,
	nodeCodeNothingToKeep:  ErrNothingToKeep,
	nodeCodeNoLog:          nodelog.ErrNotKept,
	nodeCodeNoEngine:       ErrNoEngine,
	nodeCodeAnotherProcess: ErrNodeRestarted,
	nodeCodeUntaken:        ErrNodeNotAsked,
}

var (
	// ErrNodeNotRunning is an order for a node no process answers for.
	ErrNodeNotRunning = errors.New("engine: the node isn't running")

	// ErrNodeRestarted is an order for a process that has ended since: the node runs as
	// another one, which was told nothing.
	ErrNodeRestarted = errors.New("engine: the node has restarted since it was asked")

	// ErrNodeNotAsked is an order that didn't reach its node, or that the node didn't
	// take: nothing was done.
	ErrNodeNotAsked = errors.New("engine: the node wasn't reached")

	// ErrNodeUnanswered is an order passed on that nobody answered in time, or answered
	// with what can't be believed: whether the node took it isn't known.
	ErrNodeUnanswered = errors.New("engine: the node gave no answer")
)

// nodeReplyFor is the reply that says err.
func nodeReplyFor(err error) nodeReply {
	reply := nodeReply{Code: nodeCodeFailed, Detail: err.Error()}
	if more, is := errors.AsType[*HoldsMore](err); is {
		reply.HoldsMore, reply.Lacking, reply.Likely = true, more.Lacking, more.Likely
		reply.FirstStart, reply.Last = more.FirstStart, more.Last
	}
	var away *OthersAway
	var needs *BrokerNeedsNode
	var roles *RolesNeedNode
	var fails *WouldNotStart
	var unwritten *ListUnwritten
	var last *LastCopies
	var kept *SettingsRefusal
	var steps *config.ProcedureError
	var fleet *config.FleetSettingError
	var persons *PersonOnly
	var invalid *SettingsInvalid
	switch {
	case errors.As(err, &last):
		reply.Code, reply.Last = nodeCodeLastCopies, last
	case errors.As(err, &unwritten):
		reply.Code, reply.Unwritten, reply.Last = nodeCodeNeeded, true, unwritten.Last
	case errors.As(err, &kept):
		reply.Code, reply.Unchanged = nodeCodeSettingsKept, kept
	case errors.As(err, &steps):
		reply.Code, reply.Moves = nodeCodeSettingsProcedure, steps.Moves
	case errors.As(err, &fleet):
		reply.Code, reply.Moves = nodeCodeSettingsFleet, fleet.Moves
	case errors.As(err, &persons):
		reply.Code, reply.Moves = nodeCodeSettingsPerson, persons.Moves
	case errors.As(err, &invalid):
		reply.Code, reply.Problems = nodeCodeSettingsInvalid, invalid.Problems
	case errors.As(err, &away):
		reply.Code, reply.Others = nodeCodeOthersAway, away.Nodes
	case errors.As(err, &needs):
		reply.Code, reply.Needs = nodeCodeNeeded, needs
	case errors.As(err, &roles):
		reply.Code, reply.Roles = nodeCodeNeeded, roles
	case errors.As(err, &fails):
		reply.Code, reply.Fails = nodeCodeWouldNotStart, fails
	default:
		for code, refusal := range nodeOrderRefusals {
			if errors.Is(err, refusal) {
				reply.Code = code
			}
		}
	}
	return reply
}

// result is what the node says of itself once it does what it was told, or why it doesn't.
func (r nodeReply) result() (coord.NodeAway, error) {
	if r.Code == "" && r.Entry != nil {
		return *r.Entry, nil
	}
	return coord.NodeAway{}, r.refusal()
}

// refusal is the reply as the error it was made of, so a caller tells refusals apart whichever
// node judged the order.
func (r nodeReply) refusal() error {
	refused := r.refused()
	if !r.HoldsMore {
		return refused
	}
	more := &HoldsMore{Refusal: refused, Lacking: r.Lacking, Likely: r.Likely, FirstStart: r.FirstStart, Last: r.Last}
	if r.Unwritten {
		more.Last = nil // They are the refusal's own.
	}
	return more
}

// refused is [nodeReply.refusal] without what the node's copies hold.
func (r nodeReply) refused() error {
	refusal, known := nodeOrderRefusals[r.Code]
	switch {
	case r.Code == nodeCodeOthersAway && len(r.Others) > 0:
		return &OthersAway{Nodes: r.Others}
	case r.Code == nodeCodeLastCopies && r.Last != nil:
		return r.Last
	case r.Code == nodeCodeNeeded && r.Unwritten:
		return &ListUnwritten{Node: r.Node, Last: r.Last}
	case r.Code == nodeCodeNeeded && r.Needs != nil:
		return r.Needs
	case r.Code == nodeCodeNeeded && r.Roles != nil:
		return r.Roles
	case r.Code == nodeCodeWouldNotStart && r.Fails != nil:
		return r.Fails
	case r.Code == nodeCodeSettingsKept && r.Unchanged != nil:
		return r.Unchanged
	case r.Code == nodeCodeSettingsProcedure && len(r.Moves) > 0:
		return &config.ProcedureError{Moves: r.Moves}
	case r.Code == nodeCodeSettingsFleet && len(r.Moves) > 0:
		return &config.FleetSettingError{Moves: r.Moves}
	case r.Code == nodeCodeSettingsPerson && len(r.Moves) > 0:
		return &PersonOnly{Moves: r.Moves}
	case r.Code == nodeCodeSettingsInvalid && len(r.Problems) > 0:
		return &SettingsInvalid{Problems: r.Problems}
	case known && r.Detail == refusal.Error(): // Which is all that it says.
		return fmt.Errorf("%w (%s)", refusal, r.Node)
	case known:
		return fmt.Errorf("%w (%s: %s)", refusal, r.Node, r.Detail)
	}
	return fmt.Errorf("engine: %s refused: %s", r.Node, r.Detail)
}

// nodeOrderDesk takes the orders the fleet passes to one process of a node: the engine that
// runs it, or what stands in for one that is down (downnode.go).
type nodeOrderDesk struct {
	node, process string
	wire          *nodeOrderWire
	// held counts the ids of the orders it took.
	held signedask.Meter
	// take judges an order and carries it out, and answers what the node says of itself from
	// then on. from is the node that passed it.
	take func(ctx context.Context, order NodeOrder, from string) (coord.NodeAway, error)
	// settings is what the node's settings file says, change changes it, as take does an order, and keep has the change
	// that the node tries stay.
	settings func(ctx context.Context) (NodeSettings, error)
	change   func(ctx context.Context, c SettingsChange, from string) (settingsOutcome, error)
	keep     func(ctx context.Context, keep SettingsKeep, from string) (*settingsfile.Change, error)
	// grow has the node take part in a growth, nil for what stands in for an engine: one that is down has no agents' work to finish,
	// and somebody has to see to it first.
	grow func(ctx context.Context, plan growPlan, order NodeOrder, from string) (coord.NodeAway, error)
	// looks answer what goes on inside the node.
	looks nodeLooks
}

// does is the answer to req, which is for this process and in time.
func (d nodeOrderDesk) does(ctx context.Context, req nodeRequest) (nodeReply, error) {
	if says, asked, err := d.looks.answer(ctx, req); asked {
		return says, err
	}
	switch req.Op {
	case nodeSaysSettings:
		says, err := d.settings(ctx)
		return nodeReply{Settings: &says}, err
	case nodeChangesSettings:
		out, err := d.change(ctx, req.change(), req.From)
		return nodeReply{Changed: &out, Entry: out.entry}, err
	case nodeKeepsSettings:
		kept, err := d.keep(ctx, SettingsKeep{Trusted: req.Trusted, By: req.order().By}, req.From)
		return nodeReply{Kept: kept}, err
	case nodeGrows:
		if d.grow == nil || req.Plan == nil {
			return nodeReply{}, ErrNoEngine
		}
		entry, err := d.grow(ctx, *req.Plan, req.order(), req.From)
		return nodeReply{Entry: &entry}, err
	}
	entry, err := d.take(ctx, req.order(), req.From)
	return nodeReply{Entry: &entry}, err
}

// nodeOrderServer is the broker client a desk takes its orders on.
type nodeOrderServer interface {
	Serve(ctx context.Context, subject string, answers int, h queue.AnswerFunc) (queue.Unsubscribe, error)
}

// serve has the desk take its node's orders from broker, until what it returns is called.
func (d nodeOrderDesk) serve(ctx context.Context, broker nodeOrderServer) (queue.Unsubscribe, error) {
	taken := d.wire.Guard(d.held)
	stop, err := broker.Serve(ctx, nodeOrderSubject(d.node), queue.ConcurrentAnswers,
		func(ctx context.Context, raw []byte) ([]byte, error) {
			reply := d.answer(ctx, raw, taken, time.Now())
			reply.Node, reply.Detail = d.node, textcut.Within(reply.Detail, nodeDetailMax)
			return d.wire.SealReply(reply)
		})
	if err != nil {
		return nil, fmt.Errorf("engine: serve the orders to this node: %w", err)
	}
	return stop, nil
}

// serveNodeOrders has this node take the orders other nodes pass it.
func (e *Engine) serveNodeOrders(ctx context.Context) (err error) {
	e.stopNodeOrders, err = nodeOrderDesk{node: e.id, process: e.incarnation, wire: e.nodeWire,
		held: idsHeld(e.metrics), take: e.orderSelf, settings: e.ownSettings, change: e.changeSettings,
		keep: e.keepSettings, grow: e.takesFleetGrowth, looks: e.looks()}.serve(ctx, e.backends.Queue)
	return err
}

// stopServingNodeOrders withdraws this node's subject. Nil-safe.
func (e *Engine) stopServingNodeOrders(ctx context.Context) {
	if e.stopNodeOrders == nil {
		return
	}
	if err := e.stopNodeOrders(context.WithoutCancel(ctx)); err != nil {
		log.WarnContext(ctx, "node_orders_not_withdrawn", "error", err.Error())
	}
	e.stopNodeOrders = nil
}

// answer takes one order and ALWAYS answers: an asker that hears nothing can't tell
// whether the node goes.
func (d nodeOrderDesk) answer(ctx context.Context, raw []byte, taken *signedask.Guard, now time.Time) nodeReply {
	arrived := queue.Arrived(ctx)
	admitted := d.wire.AdmitTo(raw, taken, now, func(req nodeRequest) bool { return req.To == d.process })
	refused := func(code nodeOrderCode, why string) nodeReply {
		log.WarnContext(ctx, "node_order_refused", "node", d.node, "disposition", string(admitted.Disposition),
			"op", string(admitted.Request.Op), "asked_by", admitted.Request.From, "detail", why)
		return nodeReply{Request: admitted.ID, Code: code, Detail: why}
	}
	switch admitted.Disposition {
	case signedask.Admitted:
	case signedask.Tampered:
		// NOT THE FLEET'S: nothing in it is believed, not even its id.
		log.ErrorContext(ctx, "node_order_refused", "node", d.node, "disposition", string(admitted.Disposition),
			"detail", admitted.Why+"; the node does nothing it says")
		return nodeReply{Code: nodeCodeUntaken, Detail: "the order is not signed by this fleet"}
	case signedask.KeyUnknown:
		return refused(nodeCodeUntaken, "it doesn't hold the key the order is signed under (it holds "+
			words.And(d.wire.HeldKeys())+")")
	case signedask.NotAddressed:
		if to, _, ok := incarnation.Split(admitted.Request.To); ok && to == d.node {
			return refused(nodeCodeAnotherProcess, "the order is for the process it ran as before")
		}
		return refused(nodeCodeUntaken, "the order is for "+admitted.Request.To)
	default:
		return refused(nodeCodeUntaken, admitted.Why)
	}
	req := admitted.Request
	due, nobody := signedask.Due(arrived, req.WaitMS, time.Now())
	if nobody != "" {
		return refused(nodeCodeUntaken, nobody)
	}
	judgeCtx, cancel := context.WithDeadline(ctx, due.Add(-nodeReplyMargin))
	defer cancel()
	reply, err := d.does(judgeCtx, req)
	if err != nil {
		log.WarnContext(ctx, "node_order_refused", "node", d.node, "op", string(req.Op), "by", req.By,
			"asked_by", req.From, "detail", err.Error())
		reply = nodeReplyFor(err)
	}
	reply.Request = req.ID
	return reply
}

// FleetNodes is the fleet's nodes as an operator tells them what to do ([NodeOps]).
type FleetNodes struct{ e *Engine }

// FleetNodes is this engine's side of it. Every node has one.
func (e *Engine) FleetNodes() *FleetNodes { return &FleetNodes{e: e} }

// AwayNode is a node that takes no work now, as the operator surfaces say it.
type AwayNode struct {
	Node string `json:"node"`
	// Peer is what the fleet's broker counts it by where it is a voter
	// ([BrokerNode.Peer]).
	Peer   string           `json:"peer"`
	Reason coord.AwayReason `json:"reason"`
	State  coord.AwayState  `json:"state"`

	// By, ByKind and OperatorID are who asked, and empty where nobody did: the node
	// was stopped or started by what runs it, or its engine failed.
	By         string        `json:"by,omitempty"`
	ByKind     iam.ActorKind `json:"by_kind,omitempty"`
	OperatorID string        `json:"operator_id,omitempty"`

	// Since is when the node was told, its engine first failed, or what runs it started it.
	Since time.Time `json:"since"`

	// InFlight is how much work a draining node waits for, and Waits says what a
	// drained one waits for before it goes.
	InFlight int    `json:"in_flight"`
	Waits    string `json:"waits,omitempty"`

	// Failed is what keeps its engine from running, absent where nothing is known to.
	Failed *AwayFailure `json:"failed,omitempty"`

	// Overdue is a node that was to be back by now, which holds nobody up any longer, or a
	// stopped one that nobody answers for: starting it is up to its machine.
	Overdue bool `json:"overdue"`

	// Warning is what its next start can cost, in a sentence's words, for whoever stops it or starts it
	// ([coord.LastCopies]), and empty where nothing is known to.
	Warning string `json:"warning,omitempty"`
}

// AwayFailure is an engine that couldn't start, or go on ([coord.NodeFailure]).
type AwayFailure struct {
	// Error is what it ended on, and Version its release, empty where no process of one
	// could be started or one was killed before it could say.
	Error   string `json:"error" untrusted:"fence"`
	Version string `json:"version,omitempty"`

	// Tries is how many failed in a row, and Since when the first of them did.
	Tries int       `json:"tries"`
	Since time.Time `json:"since"`

	// NextTry is when the node starts the next one, absent where what runs the node does.
	NextTry time.Time `json:"next_try,omitzero"`
}

func awayNode(n coord.NodeAway, now fleettime.Clock) AwayNode {
	out := AwayNode{Node: n.Node, Peer: raftpeer.IDOf(n.Node), Reason: n.Reason, State: n.State, By: n.By,
		ByKind: n.ByKind, OperatorID: n.OperatorID, Since: n.Since, InFlight: n.InFlight, Waits: n.Waits,
		Overdue: !n.Standing(now), Warning: lastCopiesWarning(n)}
	if f := n.Failed; f != nil {
		out.Failed = &AwayFailure{Error: f.Error, Version: f.Version, Tries: f.Tries, Since: f.Since, NextTry: f.NextTry}
	}
	return out
}

// Away is the nodes that take no work, in the order they were told.
func (f *FleetNodes) Away(ctx context.Context) ([]AwayNode, error) {
	away, err := f.e.nodesAway(ctx)
	if err != nil {
		return nil, err
	}
	return awayNodes(away, f.e.FleetTime()), nil
}

func awayNodes(away coord.NodesAway, now fleettime.Clock) []AwayNode {
	out := []AwayNode{}
	for _, n := range away.Now(now) {
		out = append(out, awayNode(n, now))
	}
	return out
}

// nodesAway is the fleet's record of the nodes away, empty for an engine that has no fleet store.
func (e *Engine) nodesAway(ctx context.Context) (coord.NodesAway, error) {
	if e.backends.Fleet == nil {
		return coord.NodesAway{}, nil
	}
	away, err := e.backends.Fleet.NodesAway(ctx)
	if err != nil {
		return coord.NodesAway{}, fmt.Errorf("engine: read the nodes away: %w", err)
	}
	return away, nil
}

// Order tells node to do what order says, and answers what the node says of itself once
// it does.
func (f *FleetNodes) Order(ctx context.Context, node string, order NodeOrder) (AwayNode, error) {
	entry, err := f.order(ctx, node, order)
	if err != nil {
		return AwayNode{}, err
	}
	return awayNode(entry, f.e.FleetTime()), nil
}

func (f *FleetNodes) order(ctx context.Context, node string, order NodeOrder) (coord.NodeAway, error) {
	if err := order.check(); err != nil {
		return coord.NodeAway{}, err
	}
	if order.Op == NodeStart || order.Op == NodeRestart {
		// NOBODY STARTS WHAT IS TO STAY OUT: it would end as it starts.
		if err := f.staysOut(ctx, node); err != nil {
			return coord.NodeAway{}, err
		}
	}
	if node == f.e.id {
		judged, cancel := context.WithTimeout(ctx, nodeJudgeWait)
		defer cancel()
		return f.e.orderSelf(judged, order, f.e.id)
	}
	reply, err := f.passOn(ctx, node, orderRequest(order))
	if err != nil {
		return coord.NodeAway{}, err
	}
	return reply.result()
}

// staysOut is [Engine.staysOut] within placeWait. One that nobody can tell it of is no reason to leave a node down.
func (f *FleetNodes) staysOut(ctx context.Context, node string) error {
	ctx, cancel := context.WithTimeout(ctx, placeWait)
	defer cancel()
	err := f.e.staysOut(ctx, node)
	if removed, is := errors.AsType[*NodeRemoved](err); is {
		return removed
	}
	if err != nil {
		log.WarnContext(ctx, "node_removal_unread", "node", node, "error", err.Error(),
			"detail", "whether somebody removed the node couldn't be read, and it finds that out as it starts")
	}
	return nil
}

// passOn has the process that answers for node, another one than this, answer what.
func (f *FleetNodes) passOn(ctx context.Context, node string, what nodeRequest) (nodeReply, error) {
	ctx, cancel := context.WithTimeout(ctx, NodeOrderWait())
	defer cancel()
	at, unread := f.whereIs(ctx, node)
	if says := at.doesAlready(what.order()); says != nil && unread == nil {
		return nodeReply{Entry: says}, nil
	}
	process, err := f.answering(ctx, node, at, unread)
	if err != nil {
		return nodeReply{}, err
	}
	return f.ask(ctx, node, process, what)
}

// whereIs is [Engine.whereIs] within placeWait.
func (f *FleetNodes) whereIs(ctx context.Context, node string) (whereabouts, error) {
	ctx, cancel := context.WithTimeout(ctx, placeWait)
	defer cancel()
	return f.e.whereIs(ctx, node)
}

// doesAlready is what the node says of itself where it does what order says and has nobody left
// to tell, and nil for any other.
func (w whereabouts) doesAlready(order NodeOrder) *coord.NodeAway {
	switch n := w.entry(); {
	case order.Op == NodeStop:
		return w.stopped
	case order.Op == NodeStart && n != nil && n.State == coord.AwayGone && n.Failed == nil:
		return n
	}
	return nil
}

// answering is the process that answers for node now, which is at: the one its presence names, or
// for a node that starts, drains, was stopped or whose engine failed, the one on the record. unread
// is what kept its presence from being read. THE RECORD IS GONE BY ALL THE SAME: no lease is read
// for sure while a list of streams is stopped, and a process that has ended answers nothing.
func (f *FleetNodes) answering(ctx context.Context, node string, at whereabouts, unread error) (process string, err error) {
	n := at.entry()
	switch {
	case at.stopped != nil && !at.stopped.Standing(f.e.FleetTime()):
		return "", fmt.Errorf("%w: %s is stopped, and nothing there answers any longer: start its service, "+
			"or its machine", ErrNodeNotRunning, node)
	case at.stopped != nil && at.stopped.Boot == "":
		return "", fmt.Errorf("%w (%s: its engine has only just ended)", ErrNodeStopping, node)
	case at.stopped != nil:
		return at.stopped.Boot, nil
	case n == nil && at.held != nil:
		return at.held.Owner, nil
	case n == nil:
		if process, heard := f.e.brokerProcess(ctx, node); heard {
			return process, nil
		}
		if unread != nil {
			return "", fmt.Errorf("%w: %w", ErrNodeNotAsked, unread)
		}
		return "", fmt.Errorf("%w: %s", ErrNodeNotRunning, node)
	case n.State != coord.AwayGone:
		return n.Boot, nil
	case n.Failed != nil:
		return "", fmt.Errorf("%w: the engine of %s failed, and what runs that node starts it again",
			ErrNodeNotRunning, node)
	}
	return "", fmt.Errorf("%w: %s restarts, and is down now", ErrNodeNotRunning, node)
}

// placeWait bounds what an order reads to find its node, the record and the lease, each asked again
// once. Its broker is asked next, and the node has the rest of [NodeOrderWait] to judge the order.
const placeWait = 4 * jsprovision.ReadTerm

// brokerProcess is the process whose member of the embedded broker answers for node.
//
// A NODE WITHOUT A PRESENCE MAY RUN ALL THE SAME: while a member's list of streams is stopped, that
// one before all, a claim of the lease can't be read back. A process whose engine runs no more
// takes no order. A member that is up and answers late is asked again, one the broker lost isn't.
func (e *Engine) brokerProcess(ctx context.Context, node string) (process string, heard bool) {
	b, ok := e.backends.Queue.(copyComparer)
	if !ok || e.backends.broker == nil {
		return "", false
	}
	group, err := e.backends.broker.MetaGroup()
	if err != nil || !slices.ContainsFunc(group.Peers, func(p jetstream.MetaPeer) bool {
		return p.Peer == raftpeer.IDOf(node) && !p.Offline
	}) {
		return "", false
	}
	ctx, cancel := context.WithTimeout(ctx, placeWait)
	defer cancel()
	for {
		// What keeps it from being told keeps the node from being found, and the caller says so.
		if others, err := b.OthersLack(ctx); err == nil && others.Heard[raftpeer.IDOf(node)] != "" {
			return others.Heard[raftpeer.IDOf(node)], true
		}
		select {
		case <-ctx.Done():
			return "", false
		case <-time.After(jsprovision.ReAsk):
		}
	}
}

// ask passes what to process, which answers for node, and reads its answer within ctx.
//
// WHAT NOBODY IS SUBSCRIBED TO REACHED NOBODY, so it is asked again for up to [nodeServedWait]:
// the record can say that a node takes orders before this node's broker has heard that it does.
// Past that the node wasn't told, unlike one that was and is silent.
func (f *FleetNodes) ask(ctx context.Context, node, process string, what nodeRequest) (nodeReply, error) {
	for until := time.Now().Add(nodeServedWait); ; {
		says, err := f.askOnce(ctx, node, process, what)
		if !errors.Is(err, queue.ErrNobodyServes) {
			return says, err
		}
		if time.Now().Before(until) {
			select {
			case <-time.After(nodeServedAgain):
				continue
			case <-ctx.Done():
			}
		}
		return nodeReply{}, fmt.Errorf("%w: no process of %s answers now", ErrNodeNotAsked, node)
	}
}

// askOnce is one such ask, or [queue.ErrNobodyServes].
func (f *FleetNodes) askOnce(ctx context.Context, node, process string, what nodeRequest) (nodeReply, error) {
	asked := time.Now()
	deadline, _ := ctx.Deadline()
	what.ID, what.Deadline, what.WaitMS = signedask.NewID(), deadline, signedask.WaitMS(deadline.Sub(asked))
	what.To, what.From = process, f.e.id
	body, err := f.e.nodeWire.SealRequest(what)
	if err != nil {
		return nodeReply{}, fmt.Errorf("%w: %w", ErrNodeNotAsked, err)
	}
	replies, err := f.e.backends.Queue.Ask(ctx, nodeOrderSubject(node), body, 1)
	switch {
	case err != nil:
		return nodeReply{}, fmt.Errorf("%w: ask %s: %w", ErrNodeNotAsked, node, err)
	case len(replies) == 0:
		return nodeReply{}, fmt.Errorf("%w: %s, within %s", ErrNodeUnanswered, node,
			time.Since(asked).Round(time.Second/10))
	}
	reply, why, err := f.e.nodeWire.OpenReply(replies[0], what.ID)
	switch {
	case err != nil:
		return nodeReply{}, fmt.Errorf("%w: %s answered with something unreadable: %w", ErrNodeUnanswered, node, err)
	case why != "":
		return nodeReply{}, fmt.Errorf("%w: %s answered, and %s", ErrNodeUnanswered, node, why)
	}
	return reply, nil
}
