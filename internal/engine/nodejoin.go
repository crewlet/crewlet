package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/crewlet/crewlet/internal/api/operator"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/keyring"
	"github.com/crewlet/crewlet/internal/nodejoin"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/words"
)

// A SERVER JOINS WITH A CODE. Somebody makes one here and pastes it on the machine, sees which machine asks with it, and says yes.
// Why the two ends can trust each other, and what a code does for somebody who only read it, is internal/nodejoin's to say.
//
// WHICHEVER NODE A REQUEST REACHES ANSWERS IT, from the record that they share ([coord.NodeJoin]) and the keys that they all have, so
// nothing of a join is in one node's memory. One that no code signed is turned away before anything is read for it.

const (
	// joinOpens is how long a code waits for its machine. Whoever makes one pastes it in the next minutes, or starts a machine with it.
	joinOpens = time.Hour
	// joinAsks is how long a machine waits for somebody: one that asks in the evening is let in the next morning.
	joinAsks = 24 * time.Hour
	// joinComes is how long a machine that was let in has to come for its settings, for which it asks every few seconds.
	joinComes = time.Hour
	// joinStarts is how long it is given them again, should it have lost them, and is shown as about to start.
	joinStarts = 24 * time.Hour
	// joinHearsNo is how long one that wasn't is told so.
	joinHearsNo = 10 * time.Minute

	// maxNodeJoins is how many may be under way at once. Every node that shows them reads them all.
	maxNodeJoins = 50

	// joinTries is how often one is read again that somebody else moved meanwhile.
	joinTries = 5

	// nodeJoinWait is how long a request takes at most: it reads what there is, writes, and reads that again, each of which takes
	// milliseconds unless the store's leader has just gone.
	nodeJoinWait = 3 * brokerReadWait
)

var (
	// ErrNoJoin is a code that nobody made, or that is over.
	ErrNoJoin = errors.New("engine: there is no such code, or it is over")
	// ErrJoinUsed is that another machine asked with the code already.
	ErrJoinUsed = errors.New("engine: another machine asked with that code")
	// ErrJoinNotWaiting is that no machine waits to be let in with it: none has asked yet, or somebody decided.
	ErrJoinNotWaiting = errors.New("engine: no machine waits to be let in with that code")
	// ErrJoinNodeID is an id that no node can have.
	ErrJoinNodeID = errors.New("engine: no node can have that id")
	// ErrJoinNodeTaken is one that another has, had or is about to have.
	ErrJoinNodeTaken = errors.New("engine: another node has that id, or had it")
	// ErrJoinTooMany is that [maxNodeJoins] are under way.
	ErrJoinTooMany = fmt.Errorf("engine: %d servers are joining already", maxNodeJoins)
	// ErrJoinUnanswered is that the fleet's store gave no answer, so that what was asked for may stand all the same.
	ErrJoinUnanswered = errors.New("engine: whether that was kept isn't known")
)

// NodeJoins is how servers join the fleet.
type NodeJoins struct{ e *Engine }

// NodeJoins is it as this node reaches it.
func (e *Engine) NodeJoins() *NodeJoins { return &NodeJoins{e: e} }

// NodeJoinView is a server that joins, as the operator surfaces say it.
type NodeJoinView struct {
	// ID is that of its code, which shows nobody the code.
	ID   string        `json:"id"`
	Step nodejoin.Step `json:"step"`

	// By, ByKind and OperatorID are who made the code, or has decided since, and At is when.
	By         string        `json:"by"`
	ByKind     iam.ActorKind `json:"by_kind"`
	OperatorID string        `json:"operator_id,omitempty"`
	At         time.Time     `json:"at"`
	// Until is when it is over by itself.
	Until time.Time `json:"until"`

	// Machine is what the one that asked says of itself, which nobody checked, From the address that it asked from, AskedAt when it
	// first did, and Characters those that it shows too, by which a person knows it again.
	Machine    *nodejoin.Machine `json:"machine,omitempty"`
	From       string            `json:"from,omitempty"`
	AskedAt    *time.Time        `json:"asked_at,omitempty"`
	Characters string            `json:"characters,omitempty"`

	// Node is the id that it was let in under, or while it waits one that is free, where that could be told.
	Node string `json:"node,omitempty"`
}

func viewOfJoin(is coord.NodeJoin) NodeJoinView {
	out := NodeJoinView{ID: is.ID, Step: is.Step, By: is.By, ByKind: is.ByKind, OperatorID: is.OperatorID, At: is.At, Until: is.Until.Shown(),
		Machine: is.Machine, From: is.From, Node: is.Node}
	if is.Step != nodejoin.Open {
		out.AskedAt, out.Characters = new(is.AskedAt.Shown()), nodejoin.Characters(is.Key)
	}
	return out
}

// All is every server that joins, in the order their codes were made. One that runs has joined, and is a node like any other.
func (j *NodeJoins) All(ctx context.Context) ([]NodeJoinView, error) {
	live, err := j.live(ctx)
	if err != nil {
		return nil, err
	}
	starting := func(is coord.NodeJoin) bool { return is.Step == nodejoin.Given }
	if slices.ContainsFunc(live, starting) {
		there, err := j.e.presences(ctx)
		if err != nil {
			return nil, fmt.Errorf("engine: read which nodes run: %w", err)
		}
		runs := map[string]bool{}
		for _, lease := range there {
			if id, is := coord.NodeID(lease.Resource); is {
				runs[id] = true
			}
		}
		live = slices.DeleteFunc(live, func(is coord.NodeJoin) bool { return starting(is) && runs[is.Node] })
	}
	out := make([]NodeJoinView, len(live))
	for i, is := range live {
		out[i] = viewOfJoin(is)
	}
	if slices.ContainsFunc(live, waitsToJoin) {
		j.proposes(ctx, live, out)
	}
	return out, nil
}

// waitsToJoin is whether a machine asked and waits for somebody to let it in.
func waitsToJoin(is coord.NodeJoin) bool { return is.Step == nodejoin.Asked }

// Waiting is every server that waits for somebody to let it in. EVERY ADMINISTRATOR'S BROWSER ASKS THIS EACH MINUTE, so it reads the joins
// alone: the id that [NodeJoins.All] proposes takes a read of the whole fleet.
func (j *NodeJoins) Waiting(ctx context.Context) ([]NodeJoinView, error) {
	live, err := j.live(ctx)
	if err != nil {
		return nil, err
	}
	var out []NodeJoinView
	for _, is := range live {
		if waitsToJoin(is) {
			out = append(out, viewOfJoin(is))
		}
	}
	return out, nil
}

// live is the joins that aren't over.
func (j *NodeJoins) live(ctx context.Context) ([]coord.NodeJoin, error) {
	all, err := j.e.backends.Fleet.NodeJoins(ctx)
	if err != nil {
		return nil, fmt.Errorf("engine: read which servers join: %w", err)
	}
	clock := j.e.FleetTime()
	all = slices.DeleteFunc(all, func(is coord.NodeJoin) bool { return is.Until.Passed(clock) })
	slices.SortStableFunc(all, func(a, b coord.NodeJoin) int { return a.At.Compare(b.At) })
	return all, nil
}

// proposes puts an id that is free beside each machine that waits, made of its name. Where nobody can tell which are, whoever lets it in
// writes one.
func (j *NodeJoins) proposes(ctx context.Context, live []coord.NodeJoin, out []NodeJoinView) {
	taken, err := j.taken(ctx, live)
	if err != nil {
		log.WarnContext(ctx, "node_join_ids_unread", "error", err)
		return
	}
	for i := range out {
		if out[i].Step != nodejoin.Asked {
			continue
		}
		name := nodejoin.IDFor(out[i].Machine.Name)
		id := name
		for n := 2; !config.ValidNodeID(id) || taken(id) || slices.ContainsFunc(out[:i], func(o NodeJoinView) bool { return o.Node == id }); n++ {
			id = name + "-" + strconv.Itoa(n)
		}
		out[i].Node = id
	}
}

// taken says which ids a node has, had, or is about to have that one of live was let in under.
func (j *NodeJoins) taken(ctx context.Context, live []coord.NodeJoin) (func(id string) bool, error) {
	fleet, err := j.e.fleetSight(ctx)
	if err != nil {
		return nil, err
	}
	removed, err := removalsInOrder(ctx, j.e.backends.Fleet)
	if err != nil {
		return nil, err
	}
	return func(id string) bool {
		return fleet.of(id, nil).heardOf() || slices.ContainsFunc(removed, func(r coord.NodeRemoval) bool { return r.Node == id }) ||
			slices.ContainsFunc(live, func(is coord.NodeJoin) bool { return is.Node == id })
	}, nil
}

// NodeJoinStarted is a code that was just made.
type NodeJoinStarted struct {
	Join NodeJoinView `json:"join"`
	// Command is the line to run on that machine. It asks at Address with Code, which is the whole of it: NOBODY CAN READ EITHER AGAIN.
	Command string `json:"command"`
	// Installs is the processor of the Linux machines that Command installs Crewlet on, as `uname -m` says it. Without one, Command is for a
	// machine that has Crewlet.
	Installs string `json:"installs,omitempty"`
	Address  string `json:"address"`
	Code     string `json:"code"`
	// Warnings are sentences on what keeps a machine from joining with it.
	Warnings []string `json:"warnings"`
}

// Start makes a code for one machine.
func (j *NodeJoins) Start(ctx context.Context, by iam.Actor) (NodeJoinStarted, error) {
	ctx, cancel := context.WithTimeout(ctx, nodeJoinWait)
	defer cancel()
	boot := j.e.boot
	if _, err := settingsFor("server", boot, nodejoin.Wants{Address: boot.API.ExternalURL, Dir: "/var/lib/crewlet",
		Port: config.DefaultAPIPort}); err != nil {
		return NodeJoinStarted{}, err // It would be refused only on the machine.
	}
	here, err := j.e.onlyHere()
	if err != nil {
		return NodeJoinStarted{}, err
	}
	live, err := j.live(ctx)
	switch {
	case err != nil:
		return NodeJoinStarted{}, fmt.Errorf("%w: %w", ErrJoinUnanswered, err)
	case len(live) >= maxNodeJoins:
		return NodeJoinStarted{}, ErrJoinTooMany
	}
	keys, clock := j.e.joinCodes.Get(), j.e.FleetTime().Pinned()
	for range joinTries {
		code := nodejoin.CodeOf(nodejoin.NewID(), keys.ByTag[keys.Active])
		kept, ok, err := j.e.backends.Fleet.SetNodeJoin(ctx, coord.NodeJoin{ID: code.ID(), By: by.Name, ByKind: by.Kind,
			OperatorID: by.OperatorID, At: coord.CutAt(clock), Step: nodejoin.Open, Until: clock.DeadlineIn(joinOpens)})
		switch {
		case errors.Is(err, coord.ErrInvalidNodeJoin):
			return NodeJoinStarted{}, err
		case err != nil:
			return NodeJoinStarted{}, fmt.Errorf("%w: %w", ErrJoinUnanswered, err)
		case ok:
			log.InfoContext(ctx, "node_join_code_made", "join", kept.ID, "by", kept.By, "by_kind", string(kept.ByKind), "operator_id",
				kept.OperatorID)
			made := NodeJoinStarted{Join: viewOfJoin(kept), Code: code.Text(), Address: boot.API.ExternalURL,
				Command:  "crewlet join " + shellword.Word(boot.API.ExternalURL) + " " + code.Text(),
				Warnings: joinWarnings(j.e.backends.Over(boot), here, j.e.everyAgentPinned())}
			if programs, err := j.e.joinPrograms(); err != nil {
				log.InfoContext(ctx, "node_join_gives_no_program", "join", kept.ID, "error", err)
			} else {
				made.Command, made.Installs = programs.Line(made.Address, made.Code), programs.Machine
			}
			return made, nil
		}
	}
	return NodeJoinStarted{}, fmt.Errorf("%w: no id was free for the code", ErrJoinUnanswered)
}

// onlyHere are the variables that the company's settings read and that this machine's own environment has for them, the company's secret
// store having none of them. Each node reads such a one where it runs, and a new machine has it nowhere.
func (e *Engine) onlyHere() ([]string, error) {
	c := e.Company()
	if c == nil {
		return nil, nil
	}
	refs, err := c.Config.References()
	if err != nil {
		return nil, err
	}
	var stored map[string]string
	if view := e.env.Load(); view != nil {
		stored = view.values
	}
	return slices.DeleteFunc(slices.Sorted(maps.Keys(refs.Total)), func(name string) bool {
		_, everywhere := stored[name]
		_, set := e.environment().Lookup(name)
		return everywhere || !set
	}), nil
}

// everyAgentPinned is whether the company has agents and each goes only to a node with a name or labels that its role asks for.
func (e *Engine) everyAgentPinned() bool {
	c := e.Company()
	if c == nil {
		return false
	}
	seats := c.Seats()
	return len(seats) > 0 && !slices.ContainsFunc(seats, func(s placement.Seat) bool { return s.Placement.IsAnywhere() })
}

// joinWarnings is what of b keeps a machine from joining, or the node that it becomes from its work, and that nobody sees there; here
// are the variables that it won't have ([Engine.onlyHere]), and pinned is whether no agent may go to just any node.
func joinWarnings(b *config.Bootstrap, here []string, pinned bool) []string {
	out := []string{}
	if httpx.LoopbackURL(b.API.ExternalURL) {
		out = append(out, fmt.Sprintf("No other machine reaches %s, which api.external_url names. Set it to the address that others open "+
			"the dashboard at.", b.API.ExternalURL))
	}
	if files := b.Store.Objects; files.BackendOrDefault() == config.ObjectBackendS3 && files.S3.AccessKeyID == "" {
		out = append(out, "The company's files are in a bucket that this server signs in to with what its own machine has. The new one needs "+
			"a sign-in of its own there.")
	}
	if len(here) > 0 {
		out = append(out, fmt.Sprintf("The company's settings read %s from this server's own environment, which the new one doesn't have. "+
			"Store them under Settings › Secrets, where every server finds them.", words.And(here)))
	}
	if pinned {
		out = append(out, "Every agent is pinned to a node or to labels, so none goes to the new server until it has that name, or those labels "+
			"in its settings.")
	}
	return out
}

// Approve lets the machine in that waits with the code id, as the node called node. Done again it changes nothing.
func (j *NodeJoins) Approve(ctx context.Context, id, node string, by iam.Actor) (NodeJoinView, error) {
	if !config.ValidNodeID(node) {
		return NodeJoinView{}, ErrJoinNodeID
	}
	return j.moves(ctx, id, func(ctx context.Context, is coord.NodeJoin) (NodeJoinView, error) {
		switch {
		case (is.Step == nodejoin.Approved || is.Step == nodejoin.Given) && is.Node == node:
			return viewOfJoin(is), nil
		case is.Step != nodejoin.Asked:
			return NodeJoinView{}, ErrJoinNotWaiting
		}
		if err := j.free(ctx, node); err != nil {
			return NodeJoinView{}, err
		}
		next := j.decided(is, by, nodejoin.Approved, joinComes)
		next.Node = node
		kept, err := j.keeps(ctx, next)
		if err != nil {
			return NodeJoinView{}, err
		}
		// TWO MACHINES LET IN UNDER ONE ID AT ONCE each found it free. Each looks again once its own is written, so the later one sees the
		// other's, and waits again.
		if err := j.first(ctx, kept); err != nil {
			is.Version = kept.Version
			if _, back := j.keeps(ctx, is); back != nil {
				log.WarnContext(ctx, "node_join_stays_approved", "join", kept.ID, "node", kept.Node, "why", err, "error", back)
			}
			return NodeJoinView{}, err
		}
		log.WarnContext(ctx, "node_join_approved", "join", kept.ID, "node", kept.Node, "from", kept.From, "by", kept.By, "by_kind",
			string(kept.ByKind), "operator_id", kept.OperatorID)
		return viewOfJoin(kept), nil
	})
}

// free refuses an id that a node has, had or is about to have.
func (j *NodeJoins) free(ctx context.Context, node string) error {
	live, err := j.live(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrJoinUnanswered, err)
	}
	taken, err := j.taken(ctx, live)
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", ErrJoinUnanswered, err)
	case taken(node):
		return ErrJoinNodeTaken
	}
	return nil
}

// first refuses a join that was let in under the id that an earlier one has.
func (j *NodeJoins) first(ctx context.Context, kept coord.NodeJoin) error {
	live, err := j.live(ctx)
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", ErrJoinUnanswered, err)
	case slices.ContainsFunc(live, func(is coord.NodeJoin) bool { return is.Node == kept.Node && is.Version < kept.Version }):
		return ErrJoinNodeTaken
	}
	return nil
}

// End ends the join with the code id wherever it stands, and gives it as it stood. A machine that waits, or was let in and hasn't come
// for its settings, hears no. FROM ONE THAT HAS THEM NOTHING IS TAKEN BACK: it has the company's keys.
func (j *NodeJoins) End(ctx context.Context, id string, by iam.Actor) (NodeJoinView, error) {
	return j.moves(ctx, id, func(ctx context.Context, is coord.NodeJoin) (NodeJoinView, error) {
		var err error
		switch is.Step {
		case nodejoin.Refused:
			return viewOfJoin(is), nil
		case nodejoin.Asked, nodejoin.Approved:
			next := j.decided(is, by, nodejoin.Refused, joinHearsNo)
			next.Node = ""
			_, err = j.keeps(ctx, next)
		default:
			var ok bool
			if ok, err = j.e.backends.Fleet.DropNodeJoin(ctx, id, is.Version); err != nil {
				err = fmt.Errorf("%w: %w", ErrJoinUnanswered, err)
			} else if !ok {
				err = errJoinMoved
			}
		}
		if err != nil {
			return NodeJoinView{}, err
		}
		log.WarnContext(ctx, "node_join_ended", "join", is.ID, "was", string(is.Step), "node", is.Node, "by", by.Name, "by_kind",
			string(by.Kind), "operator_id", by.OperatorID)
		return viewOfJoin(is), nil
	})
}

// errJoinMoved is that somebody else moved the record since it was read.
var errJoinMoved = errors.New("engine: the join changed meanwhile")

// moves is what change gives of the join with the code id, asked again where that moved meanwhile. IT GOES ON WHEN WHOEVER ASKED HAS GONE:
// what it writes in two steps is not left at the first.
func (j *NodeJoins) moves(ctx context.Context, id string, change func(context.Context, coord.NodeJoin) (NodeJoinView, error),
) (out NodeJoinView, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), nodeJoinWait)
	defer cancel()
	for range joinTries {
		is, err := j.read(ctx, id)
		if err != nil {
			return NodeJoinView{}, err
		}
		if out, err = change(ctx, is); !errors.Is(err, errJoinMoved) {
			return out, err
		}
	}
	return NodeJoinView{}, fmt.Errorf("%w: %w", ErrJoinUnanswered, errJoinMoved)
}

// read is the join with the code id, or [ErrNoJoin] where there is none any more.
func (j *NodeJoins) read(ctx context.Context, id string) (coord.NodeJoin, error) {
	if !nodejoin.ValidID(id) {
		return coord.NodeJoin{}, ErrNoJoin
	}
	is, found, err := j.e.backends.Fleet.NodeJoin(ctx, id)
	switch {
	case err != nil:
		return coord.NodeJoin{}, fmt.Errorf("%w: %w", ErrJoinUnanswered, err)
	case !found || is.Until.Passed(j.e.FleetTime()):
		return coord.NodeJoin{}, ErrNoJoin
	}
	return is, nil
}

// decided is the join at the step that by has it at, for so long.
func (j *NodeJoins) decided(is coord.NodeJoin, by iam.Actor, step nodejoin.Step, lasts time.Duration) coord.NodeJoin {
	clock := j.e.FleetTime().Pinned()
	is.By, is.ByKind, is.OperatorID, is.At = by.Name, by.Kind, by.OperatorID, coord.CutAt(clock)
	is.Step, is.Until = step, clock.DeadlineIn(lasts)
	return is
}

// keeps writes the join as it is to be from now on, or gives [errJoinMoved].
func (j *NodeJoins) keeps(ctx context.Context, next coord.NodeJoin) (coord.NodeJoin, error) {
	kept, ok, err := j.e.backends.Fleet.SetNodeJoin(ctx, next)
	switch {
	case errors.Is(err, coord.ErrInvalidNodeJoin):
		return coord.NodeJoin{}, err
	case err != nil:
		return coord.NodeJoin{}, fmt.Errorf("%w: %w", ErrJoinUnanswered, err)
	case !ok:
		return coord.NodeJoin{}, errJoinMoved
	}
	return kept, nil
}

// NodeJoinAsk is a request of a machine, as it crossed.
type NodeJoinAsk struct {
	// ID is that of the code it goes by, and Signature what it signed the rest with ([nodejoin.Code.Asks]).
	ID, Signature string
	Method, Path  string
	Body          []byte
	// From is the address that it came from.
	From string
}

// NodeJoinReply is what a machine hears, or beside an error only what signs the refusal: the code that it asked with, and the signature of that
// request, "" where no code of the company's made it.
type NodeJoinReply struct {
	Answer nodejoin.Answer
	Code   nodejoin.Code
	Asked  string
}

// Signs is the company's signature on an answer with this status and body, "" where no code of the company's asked: whoever that is
// couldn't tell it from another's.
func (r NodeJoinReply) Signs(status int, body []byte) string {
	if r.Asked == "" {
		return ""
	}
	return r.Code.Answers(r.Asked, status, body)
}

// Hear answers a machine.
func (j *NodeJoins) Hear(ctx context.Context, ask NodeJoinAsk) (NodeJoinReply, error) {
	code, ok := j.signedWith(ask)
	if !ok {
		return NodeJoinReply{}, ErrNoJoin
	}
	out := NodeJoinReply{Code: code, Asked: ask.Signature}
	var said nodejoin.Ask
	if err := json.Unmarshal(ask.Body, &said); err != nil {
		return out, fmt.Errorf("%w: %w", nodejoin.ErrNoAsk, err)
	}
	if err := said.Validate(); err != nil {
		return out, err
	}
	is, err := j.moves(ctx, ask.ID, func(ctx context.Context, is coord.NodeJoin) (NodeJoinView, error) {
		if is.Step != nodejoin.Open && !bytes.Equal(is.Key, said.Key) {
			return NodeJoinView{}, ErrJoinUsed
		}
		var err error
		switch is.Step {
		case nodejoin.Open:
			is, err = j.asks(ctx, is, said, ask.From)
		case nodejoin.Approved, nodejoin.Given:
			is, out.Answer.Sealed, err = j.gives(ctx, is, said, ask.From)
		case nodejoin.Asked, nodejoin.Refused:
		default:
			err = fmt.Errorf("%w: a later build has the join at %q", ErrJoinUnanswered, is.Step)
		}
		return viewOfJoin(is), err
	})
	if err != nil {
		out.Answer = nodejoin.Answer{}
		return out, err
	}
	if out.Answer.Step = is.Step; is.Step == nodejoin.Given {
		out.Answer.Node = is.Node
	}
	return out, nil
}

// signedWith is the code that signed ask, false where none of the company's did. A CODE IS KNOWN AGAIN BY ANY KEY that this node has, since
// the company may have gone on to another since it was made.
func (j *NodeJoins) signedWith(ask NodeJoinAsk) (nodejoin.Code, bool) {
	if !nodejoin.ValidID(ask.ID) {
		return nodejoin.Code{}, false
	}
	for _, key := range j.e.joinCodes.Get().ByTag {
		if code := nodejoin.CodeOf(ask.ID, key); nodejoin.Signed(ask.Signature, code.Asks(ask.Method, ask.Path, ask.Body)) {
			return code, true
		}
	}
	return nodejoin.Code{}, false
}

// asks keeps the machine that said so as the one that the code is for from now on. What its settings are to be written for is judged now,
// by writing them, and its memory by what a node with them keeps: a person would let in a machine that can't be given any, or can't run
// with them.
func (j *NodeJoins) asks(ctx context.Context, is coord.NodeJoin, said nodejoin.Ask, from string) (coord.NodeJoin, error) {
	settings, err := settingsFor("server", j.e.boot, said.Wants)
	if err == nil {
		err = j.e.holdsCompany(settings, said.Machine)
	}
	if err != nil {
		return is, err
	}
	clock := j.e.FleetTime().Pinned()
	is.Step, is.Until, is.AskedAt = nodejoin.Asked, clock.DeadlineIn(joinAsks), clock.Started()
	is.Key, is.Machine, is.From = said.Key, &said.Machine, from
	kept, err := j.keeps(ctx, is)
	if err == nil {
		log.InfoContext(ctx, "node_join_asked", "join", kept.ID, "machine", kept.Machine.Name, "from", kept.From)
	}
	return kept, err
}

// gives is the settings for the machine alone, which asks at from. THE RECORDS SAY SO FIRST, or it gets none: whoever ends the join after that
// hears that they are out, and the event log has each time that the company's keys left it, whoever asks afterwards.
func (j *NodeJoins) gives(ctx context.Context, is coord.NodeJoin, said nodejoin.Ask, from string) (coord.NodeJoin, []byte, error) {
	settings, err := settingsFor(is.Node, j.e.boot, said.Wants)
	if err != nil {
		return is, nil, err
	}
	plain, err := json.Marshal(settings)
	if err != nil {
		return is, nil, fmt.Errorf("engine: encode the settings of a server that joins: %w", err)
	}
	sealed, err := nodejoin.Seal(said.Key, is.ID, plain)
	if err != nil {
		return is, nil, fmt.Errorf("engine: seal the settings of a server that joins: %w", err)
	}
	if is.Step == nodejoin.Approved {
		is.Step, is.Until = nodejoin.Given, j.e.FleetTime().DeadlineIn(joinStarts)
		if is, err = j.keeps(ctx, is); err != nil {
			return is, nil, err
		}
	}
	if err := operator.Publish(ctx, j.e.backends.Queue, types.NewNodeJoinActed(types.NodeJoinActed{ActorName: fleetSettingsAuthor.Name,
		ActorKind: string(fleetSettingsAuthor.Kind), Action: types.NodeJoinGive, Join: is.ID, Node: is.Node, Machine: is.Machine.Name, Remote: from,
		Outcome: types.AuditApplied})); err != nil {
		return is, nil, fmt.Errorf("%w: put on record that a server is given its settings: %w", ErrJoinUnanswered, err)
	}
	log.WarnContext(ctx, "node_join_settings_given", "join", is.ID, "node", is.Node, "machine", is.Machine.Name, "to", from)
	return is, sealed, nil
}

// codesOf is the keys that codes are made of ([nodejoin.CodeOf]).
func codesOf(ring runtoken.Source) (*keyring.Derived[runtoken.Material, runtoken.DomainKeys], error) {
	return keyring.Derive(ring, func(m runtoken.Material) (runtoken.DomainKeys, error) {
		if !m.Usable() {
			return runtoken.DomainKeys{}, errors.New("engine: no key to make a server's code of")
		}
		return runtoken.KeysIn("node-join", m), nil
	})
}
