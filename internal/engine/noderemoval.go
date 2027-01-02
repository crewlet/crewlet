package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/words"
)

// REMOVING A NODE FOR GOOD IS ONE REQUEST. What it comes to takes minutes and may have to wait for somebody, so the request is
// kept ([coord.NodeRemoval]), and one node sees to it (noderemovalduty.go): others are given the copies that the node keeps, it
// finishes its work and goes down, the broker and the state logs stop counting it, and it stays out until somebody has it back.
//
// IT IS JUDGED AS IT IS ASKED, by whichever node takes the request: what the others could never do without is refused then, not after
// half of it was done. What has only to be waited for is waited for, and said beforehand.

// NodeRemovals is how an operator removes a node and has one back.
type NodeRemovals struct{ e *Engine }

// NodeRemovals is it as this node reaches it.
func (e *Engine) NodeRemovals() *NodeRemovals { return &NodeRemovals{e: e} }

// NodeRemovalAsk is a node that somebody wants removed.
type NodeRemovalAsk struct {
	Node string
	// Now, WithoutRoles and WithoutCopies are [coord.NodeRemoval]'s. Of a node whose removal is under way each is added to it. ONLY A LOSS
	// THAT THERE IS GOES ON THE RECORD, since whoever asks is told of just that: one that comes about later is put to somebody again.
	Now, WithoutRoles, WithoutCopies bool
	// Check is to say what it comes to, and to remove nothing.
	Check bool
	By    iam.Actor
}

// NodeRemovalSaid is a removal as it stands, and what it comes to as it is asked for.
type NodeRemovalSaid struct {
	// Removal is it, or for one that is only checked what it would be.
	Removal NodeRemovalView `json:"removal"`
	// Again is that the node was being removed already, of which only the warnings say anything: what it goes without.
	Again bool `json:"again"`
	// Runs is that the node's engine does, which finishes its work before it goes. Any other is down already.
	Runs bool `json:"runs"`
	// Bytes is what the copies hold that others are to be given.
	Bytes uint64 `json:"bytes"`
	// Warnings are sentences on what whoever asks should know beforehand.
	Warnings []string `json:"warnings"`
}

// NodeRemovalView is a node's removal as the operator surfaces say it.
type NodeRemovalView struct {
	Node string            `json:"node"`
	Step coord.RemovalStep `json:"step"`

	// At is when it was asked for, and By, ByKind and OperatorID are who did, or who has since hurried it or had it go without something.
	By         string        `json:"by"`
	ByKind     iam.ActorKind `json:"by_kind"`
	OperatorID string        `json:"operator_id,omitempty"`
	At         time.Time     `json:"at"`

	// Now, WithoutCopies and StaysOut are [coord.NodeRemoval]'s, and WithoutRoles is that the company does without a role.
	Now           bool `json:"now"`
	WithoutRoles  bool `json:"without_roles"`
	WithoutCopies bool `json:"without_copies"`
	StaysOut      bool `json:"stays_out"`

	// Copies is how many streams have a copy there that others are still to be given.
	Copies int `json:"copies"`
	// Since is when it last came any further, Waits what it waits for since, in a sentence's words, and Unless which of the two
	// above has it go past that, where one does.
	Since  time.Time         `json:"since"`
	Waits  string            `json:"waits,omitempty"`
	Unless coord.RemovalLoss `json:"unless,omitempty"`
	// Behind is another node whose removal comes first.
	Behind string `json:"behind,omitempty"`
}

func viewOfRemoval(r coord.NodeRemoval) NodeRemovalView {
	return NodeRemovalView{Node: r.Node, Step: r.Step, By: r.By, ByKind: r.ByKind, OperatorID: r.OperatorID, At: r.At,
		Now: r.Now, WithoutRoles: r.WithoutRoles != "", WithoutCopies: r.WithoutCopies, StaysOut: r.StaysOut, Copies: r.Copies, Since: r.Since.Shown(),
		Waits: r.Waits, Unless: r.Unless, Behind: r.Behind}
}

var (
	// ErrNodeUnknown is an id that no node of the fleet was ever heard under.
	ErrNodeUnknown = errors.New("engine: no node of the fleet has that id")

	// ErrNodeNotRemoved is a node to have back that nobody removed.
	ErrNodeNotRemoved = errors.New("engine: nobody removed the node")

	// ErrRemovalMoved is a removal that something else changed each time it was asked for: ask again.
	ErrRemovalMoved = errors.New("engine: the node's removal changed meanwhile")

	// ErrRemovalUnanswered is a write that nobody answered, so that it may stand all the same.
	ErrRemovalUnanswered = errors.New("engine: whether the node's removal was kept isn't known")

	// ErrRemovalUnjudged is a removal of which nobody could tell whether the others can do with it.
	ErrRemovalUnjudged = errors.New("engine: whether the node can be removed couldn't be told")

	// ErrStillVotes is that where the fleet's store gives no answer and the broker counts the node: taking its vote out needs no store.
	ErrStillVotes = errors.New("engine: the broker counts the node still")

	// ErrRemovalUnread is a node to have back of which nobody could read whether it was removed.
	ErrRemovalUnread = errors.New("engine: whether the node was removed couldn't be read")
)

// RemovalRefused is a removal that the others could not do with.
type RemovalRefused struct {
	Node string `json:"node"`
	// Whys are sentences on what speaks against it, and Unless which loss goes past them, "" where none does.
	Whys   []string          `json:"whys"`
	Unless coord.RemovalLoss `json:"unless,omitempty"`
}

func (r *RemovalRefused) Error() string {
	return "engine: " + r.Node + " can't be removed: " + strings.Join(r.Whys, " ")
}

// All is every removal there is, in the order they were asked for.
func (r *NodeRemovals) All(ctx context.Context) ([]NodeRemovalView, error) {
	all, err := removalsInOrder(ctx, r.e.backends.Fleet)
	out := make([]NodeRemovalView, len(all))
	for i, removal := range all {
		out[i] = viewOfRemoval(removal)
	}
	return out, err
}

func removalsInOrder(ctx context.Context, records coord.NodeRemovals) ([]coord.NodeRemoval, error) {
	all, err := records.NodeRemovals(ctx)
	if err != nil {
		return nil, fmt.Errorf("engine: read which nodes were removed: %w", err)
	}
	slices.SortStableFunc(all, func(a, b coord.NodeRemoval) int { return a.At.Compare(b.At) })
	return all, nil
}

// nodeRemovalWait is how long a request about a node's removal takes at most. The broker's servers say who they are within
// [brokerReadWait], and what there is of the copies within [copiesWait]. The rest is the coordination store's: a few reads and a write,
// which take milliseconds unless its leader has just gone and another one is elected. Where it gives no answer, the broker's leader is asked
// for one heartbeat more.
const nodeRemovalWait = copiesWait + 3*brokerReadWait + jsprovision.ReAsk

// NodeRemovalWait is it, for whoever waits for the answer.
func NodeRemovalWait() time.Duration { return nodeRemovalWait }

// removalTries is how often a removal is asked for anew where the record has moved: the duty writes how far one has come, up to once a
// second, and a request that reads and judges meanwhile takes about as long.
const removalTries = 5

// unlessMoved is what ask gives, asked again where the record moved meanwhile.
func unlessMoved[T any](ask func() (T, error)) (out T, err error) {
	for range removalTries {
		if out, err = ask(); !errors.Is(err, ErrRemovalMoved) {
			break
		}
	}
	return out, err
}

// Remove judges ask and has the fleet see to it. Refused it is a [*RemovalRefused] or one of the errors above.
func (r *NodeRemovals) Remove(ctx context.Context, ask NodeRemovalAsk) (NodeRemovalSaid, error) {
	most, done := context.WithTimeout(ctx, nodeRemovalWait)
	defer done()
	ctx, cancel := context.WithTimeout(most, nodeRemovalWait-jsprovision.ReAsk)
	defer cancel()
	said, err := unlessMoved(func() (NodeRemovalSaid, error) { return r.remove(ctx, ask) })
	if broker := r.e.backends.broker; errors.Is(err, coord.ErrUnavailable) && broker != nil {
		// THE STORE IS IN THE BROKER, so what helps is another thing where that has no leader either: no server can be taken out of it then.
		group, unled := broker.Heard(most)
		switch {
		case errors.Is(unled, jetstream.ErrNoMetaLeader):
			err = fmt.Errorf("%w: %w", err, unled)
		case group.Counts(raftpeer.IDOf(ask.Node)):
			err = fmt.Errorf("%w: %w", ErrStillVotes, err)
		}
	}
	return said, err
}

func (r *NodeRemovals) remove(ctx context.Context, ask NodeRemovalAsk) (NodeRemovalSaid, error) {
	all, err := removalsInOrder(ctx, r.e.backends.Fleet)
	if err != nil {
		return NodeRemovalSaid{}, fmt.Errorf("%w: %w", ErrRemovalUnjudged, err)
	}
	var is coord.NodeRemoval
	if i := slices.IndexFunc(all, func(other coord.NodeRemoval) bool { return other.Node == ask.Node }); i >= 0 {
		is = all[i]
	}
	if is.Version != 0 && is.Step != coord.RemovalReturns {
		return r.again(ctx, all, is, ask)
	}
	n, err := r.sees(ctx, ask.Node)
	if err != nil {
		return NodeRemovalSaid{}, err
	}
	clock := r.e.FleetTime().Pinned()
	at := coord.CutAt(clock)
	is = coord.NodeRemoval{Node: ask.Node, By: ask.By.Name, ByKind: ask.By.Kind, OperatorID: ask.By.OperatorID, At: at, Now: ask.Now,
		OpID: newRemovalOp(at), Step: coord.RemovalMoves, Since: clock.Started(), Extra: is.Extra, Version: is.Version}
	out, is, err := n.judged(all, is, ask, r.e.Company().Seats(), at)
	if err != nil {
		return NodeRemovalSaid{}, err
	}
	out.Removal, err = r.keeps(ctx, is, ask.Check)
	return out, err
}

// sees is the node called id among the others as they stand now, or [ErrRemovalUnjudged].
func (r *NodeRemovals) sees(ctx context.Context, id string) (*nodeSight, error) {
	fleet, err := r.e.fleetSight(ctx)
	if err == nil {
		err = r.e.copiesOn(ctx, fleet, id)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRemovalUnjudged, err)
	}
	fleet.declines = r.e.declinesRemovals(ctx)
	if s, none := r.e.stateLogOf(); none == nil {
		for _, domain := range logsThatCount() {
			if running := s.Domain(domain); running != nil {
				if bad, stands := running.runner.StandsAt(); stands {
					fleet.standAt = append(fleet.standAt, bad.At.String())
				}
			}
		}
	}
	n := fleet.of(id, nil)
	if n.lastOn, err = r.e.lastOn(ctx, id, r.e.Company().Seats()); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRemovalUnjudged, err)
	}
	return n, nil
}

// again is a removal that is under way, which ask may hurry, or have go without something. Who does either is who it is done for from there
// on: the node's own log and the evictions name them for what they had it go past.
func (r *NodeRemovals) again(ctx context.Context, all []coord.NodeRemoval, was coord.NodeRemoval, ask NodeRemovalAsk) (NodeRemovalSaid, error) {
	out := NodeRemovalSaid{Removal: viewOfRemoval(was), Again: true, Warnings: []string{}}
	is := was
	is.Now = is.Now || ask.Now
	if ask.WithoutRoles || ask.WithoutCopies {
		n, err := r.sees(ctx, ask.Node)
		if err != nil {
			return NodeRemovalSaid{}, err
		}
		var said []string
		goes := goesWith(all, ask.Node)
		is, said, _ = n.givesUp(is, ask, goes)
		out.Warnings = append(out.Warnings, said...)
		if unseen := n.unseen(goes); unseen != "" && was.Step != coord.RemovalOut {
			out.Warnings = append(out.Warnings, unseen)
		}
	}
	roles, copies := is.WithoutRoles != was.WithoutRoles, is.WithoutCopies != was.WithoutCopies
	if is.Now == was.Now && !roles && !copies {
		return out, nil
	}
	is.By, is.ByKind, is.OperatorID = ask.By.Name, ask.By.Kind, ask.By.OperatorID
	if roles && is.Unless == coord.LosesRoles || copies {
		// It goes on from here, and has nothing to wait for that anybody knows of. ONLY OF A NODE THAT IS DOWN are copies given up, so
		// what else the record says may be from while it ran, as that somebody has to stop it.
		is.Waits, is.Unless, is.Since = "", "", r.e.FleetTime().Started()
	}
	var err error
	out.Removal, err = r.keeps(ctx, is, ask.Check)
	return out, err
}

// Readmit has a removed node back. It may run at once, and is counted again once it has caught up with the others.
func (r *NodeRemovals) Readmit(ctx context.Context, node string, by iam.Actor) (NodeRemovalView, error) {
	ctx, cancel := context.WithTimeout(ctx, nodeRemovalWait)
	defer cancel()
	return unlessMoved(func() (NodeRemovalView, error) { return r.readmit(ctx, node, by) })
}

func (r *NodeRemovals) readmit(ctx context.Context, node string, by iam.Actor) (NodeRemovalView, error) {
	is, found, err := r.e.backends.Fleet.NodeRemoval(ctx, node)
	switch {
	case err != nil:
		return NodeRemovalView{}, fmt.Errorf("%w: %w", ErrRemovalUnread, err)
	case !found:
		return NodeRemovalView{}, ErrNodeNotRemoved
	case is.Step == coord.RemovalReturns:
		return viewOfRemoval(is), nil
	}
	clock := r.e.FleetTime().Pinned()
	is.By, is.ByKind, is.OperatorID, is.At = by.Name, by.Kind, by.OperatorID, coord.CutAt(clock)
	is.OpID, is.Now, is.WithoutRoles, is.WithoutCopies, is.StaysOut = newRemovalOp(is.At), false, "", false, false
	is.Step, is.Since, is.Copies = coord.RemovalReturns, clock.Started(), 0
	is.Waits, is.Unless, is.Behind = "", "", ""
	return r.keeps(ctx, is, false)
}

// keeps has the record say next, for whoever has the duty to see to, or where it is only a check says what it would be.
func (r *NodeRemovals) keeps(ctx context.Context, next coord.NodeRemoval, check bool) (NodeRemovalView, error) {
	if check {
		return viewOfRemoval(next), nil
	}
	kept, ok, err := r.e.backends.Fleet.SetNodeRemoval(ctx, next)
	switch {
	case errors.Is(err, coord.ErrInvalidNodeRemoval):
		return NodeRemovalView{}, fmt.Errorf("engine: keep the removal of %s: %w", next.Node, err)
	case err != nil:
		return NodeRemovalView{}, fmt.Errorf("%w: %w", ErrRemovalUnanswered, err)
	case !ok:
		return NodeRemovalView{}, ErrRemovalMoved
	}
	log.WarnContext(ctx, "node_removal_asked", "node", kept.Node, "step", string(kept.Step), "now", kept.Now, "without_roles", kept.WithoutRoles,
		"without_copies", kept.WithoutCopies, "by", kept.By, "by_kind", string(kept.ByKind), "operator_id", kept.OperatorID)
	return viewOfRemoval(kept), nil
}

// judged is what the removal that is would be, asked for as ask is, comes to at now, with it as it would go on the record, or a
// [*RemovalRefused]. all are the removals there are, and seats the company's agents'.
func (n *nodeSight) judged(all []coord.NodeRemoval, is coord.NodeRemoval, ask NodeRemovalAsk, seats []placement.Seat, now time.Time) (NodeRemovalSaid,
	coord.NodeRemoval, error) {

	if !n.heardOf() {
		return NodeRemovalSaid{}, is, ErrNodeUnknown
	}
	goes := goesWith(all, n.id)
	if never := n.never(goes); len(never) > 0 {
		whys := make([]string, len(never))
		for i, why := range never {
			whys[i] = sentence(why)
		}
		return NodeRemovalSaid{}, is, &RemovalRefused{Node: n.id, Whys: whys}
	}
	is, said, refused := n.givesUp(is, ask, goes)
	if refused != nil {
		return NodeRemovalSaid{}, is, refused
	}
	out := n.foreseen(goes, seats, now)
	is.Copies = out.Removal.Copies
	out.Removal = viewOfRemoval(is)
	out.Warnings = append(said, out.Warnings...)
	return out, is, nil
}

// saysRead is whether a node's row says how far it had read any log, and when it wrote that.
func saysRead(row coord.NodePositions) bool {
	return !row.At.IsZero() && slices.ContainsFunc(slices.Collect(maps.Values(row.Domains)), func(at coord.DomainPosition) bool { return at.Stood.Seq > 0 })
}

// goesWith is the nodes that count as gone where somebody asks for the removal of the one called id: itself, and all others that go.
func goesWith(all []coord.NodeRemoval, id string) map[string]bool {
	goes := removedBy(all)
	goes[id] = true
	return goes
}

// removedBy is whether each node that all is of goes or went, by its id: one that somebody has back doesn't.
func removedBy(all []coord.NodeRemoval) map[string]bool {
	goes := make(map[string]bool, len(all)+1)
	for _, is := range all {
		goes[is.Node] = is.Step != coord.RemovalReturns
	}
	return goes
}

// lastOn is the agents whose lease last named the node called id, by handle: who waits for it where no other is signed in for them
// ([placement.Plan.Waits]).
func (e *Engine) lastOn(ctx context.Context, id string, seats []placement.Seat) (map[string]bool, error) {
	named, err := e.backends.Coord.PreferredNodes(ctx, coord.ClassSeat)
	if err != nil {
		return nil, fmt.Errorf("engine: read which node each agent was on: %w", err)
	}
	out := map[string]bool{}
	for _, seat := range seats {
		out[seat.Handle] = named[coord.SeatResource(seat.ID)] == id
	}
	return out, nil
}

// givesUp is is with what ask has the company do without from then on, which is the one loss that there is and nothing else, and refused what
// speaks against it where ask doesn't give that up. said names what is lost, thing by thing, and answers whoever would give up what isn't.
func (n *nodeSight) givesUp(is coord.NodeRemoval, ask NodeRemovalAsk, goes map[string]bool) (then coord.NodeRemoval, said []string, refused *RemovalRefused) {
	loss, what, roles := n.loses(is, goes)
	if ask.WithoutRoles && loss != coord.LosesRoles && is.WithoutRoles == "" {
		said = append(said, "No role is given up: the removal of "+n.id+" doesn't wait for one.")
	}
	// ONE THAT RUNS AND ASKS is told what it waits for, and how to go without that ([nodeSight.answersFirst]).
	if asks := n.there() && n.answersFirst() != ""; ask.WithoutCopies && loss != coord.LosesCopies && !is.WithoutCopies && !asks {
		held := "the others have all that " + n.id + " has"
		switch {
		case n.answers():
			held = n.id + " runs, and what only it has is given to the others first"
		case n.there():
			held = "the broker's servers take some minutes to see that " + n.id + " is down, and only then can anybody say what is lost with it"
		}
		said = append(said, "No copy is given up: "+held+".")
	}
	gives := ask.WithoutRoles && loss == coord.LosesRoles || ask.WithoutCopies && loss == coord.LosesCopies
	var lost []string
	for _, clause := range what {
		switch one := string(clause); {
		case loss == coord.LosesCopies:
			lost = append(lost, n.id+" is down, and "+one+".")
		case gives:
			lost = append(lost, sentence(one+", and the company does without from then on"))
		default:
			lost = append(lost, sentence(one))
		}
	}
	switch {
	case loss != "" && !gives:
		return is, said, &RemovalRefused{Node: n.id, Whys: lost, Unless: loss}
	case loss == coord.LosesRoles:
		for _, role := range roles { // Beside those that it does without already.
			is.WithoutRoles = strings.TrimPrefix(is.WithoutRoles+","+string(role), ",")
		}
	case loss == coord.LosesCopies:
		is.WithoutCopies = true
		lost = append(lost, "Whatever only "+n.id+" has is lost for good then.")
	}
	return is, append(lost, said...), nil
}

// sentence is clause, which begins with a word of our own, by itself.
func sentence(clause string) string { return strings.ToUpper(clause[:1]) + clause[1:] + "." }

// left is the broker's servers, by their leader's word, once the node is gone, and before it the others of goes.
func (n *nodeSight) left(goes map[string]bool) jetstream.Left {
	group := jetstream.MetaGroup{Peers: slices.Clone(n.heardBy.Peers)}
	for node, is := range goes {
		if is && node != n.id {
			group.Peers = slices.DeleteFunc(group.Peers, func(p jetstream.MetaPeer) bool { return p.Peer == raftpeer.IDOf(node) })
		}
	}
	return group.LeftBy(n.peer)
}

// cantDecide is why the broker's servers could decide nothing without the one called goes, which leaves left, in a clause, "" where they
// could. name is what each of them is called.
func cantDecide(goes string, left jetstream.Left, name func(jetstream.MetaPeer) string) string {
	down := peersNamed(left.Down, name)
	switch {
	case left.Decides():
		return ""
	case len(left.Stay) < 2:
		return oneOf(len(left.Stay), "one node", "no node") + " would be left to keep the company's data, and it takes two at least: add " +
			"another one first"
	}
	return fmt.Sprintf("too few of the broker's servers would run to decide anything without %s while %s %s down: start %s, or remove %s first",
		goes, words.And(down), oneOf(len(down), "is", "are"), oneOf(len(down), "it", "them"), oneOf(len(down), "it", "them"))
}

// peersNamed is what each of peers is called.
func peersNamed(peers []jetstream.MetaPeer, name func(jetstream.MetaPeer) string) []words.Said {
	out := make([]words.Said, len(peers))
	for i, p := range peers {
		out[i] = words.Said(name(p))
	}
	return out
}

// never is what speaks against the node's removal however it is asked for, a clause on each: without the node nothing would go on that
// could finish it, or undo it.
func (n *nodeSight) never(goes map[string]bool) (whys []string) {
	stays := n.besides(goes)
	if _, member := n.voter(); member {
		left := n.left(goes)
		if why := cantDecide(n.id, left, n.servers.name); why != "" {
			whys = append(whys, why)
		}
		// THE STREAMS COME DOWN TO THE SERVERS THERE ARE ([fleetSettingsDuty.fits]), and a node that goes by more couldn't start again.
		if rests, _ := n.needs.over(len(left.Stay), goes); rests != nil {
			whys = append(whys, fmt.Sprintf("each stream would be kept in %s, and %s: add another node first, or take `stream.sync` out of %s",
				words.Count(len(left.Stay), "copy", "copies"), rests.Why(), oneOr(rests.Nodes, "its file", "their files")))
		}
	} else if data := func(p placement.NodeProfile) bool { return p.HoldsData() }; n.keepsData() && !slices.ContainsFunc(stays, data) {
		whys = append(whys, "no other node keeps the company's data")
	}
	if !slices.ContainsFunc(stays, func(p placement.NodeProfile) bool { return p.RunsWorkers() }) {
		whys = append(whys, `no other node that takes work has the role "workers", and one is needed to see to it`)
	}
	return whys
}

// bound are the agents of seats that the node serves best once those of goes are gone. stop are those that nothing runs any more then, and
// that this one may run: by its id, or by labels or something of its machine's that no other has. refused are those that run on another
// all the same, where nothing signs their models in: this one is signed in for them, or holds no presence now and they wait for it. Of such
// a one nothing says more than that and its id.
func (n *nodeSight) bound(goes map[string]bool, seats []placement.Seat) (stop, refused []words.Said) {
	plan, here := placement.Over(seats, n.besides(goes)), placement.Plan{}
	profile, there := n.profile()
	if there {
		here = placement.Over(seats, []placement.NodeProfile{profile})
	}
	for _, seat := range seats {
		best := plan.Best(seat.Handle)
		better := here.Best(seat.Handle) < best
		switch agent := words.Said(seat.Handle); {
		case best == placement.Unfit && (better || seat.Placement.Node == n.id):
			stop = append(stop, agent)
		case best == placement.Unsigned && (better || !there && n.lastOn[seat.Handle] && plan.Waits(seat, n.id)):
			refused = append(refused, agent)
		}
	}
	return stop, refused
}

// boundNamed is how many agents a check names that would stop with the node, or be refused without it. Each may be given another placement,
// so it is a list to go through, and a company may have hundreds.
const boundNamed = 20

// foreseen is what it comes to, for whoever is to know beforehand.
func (n *nodeSight) foreseen(goes map[string]bool, seats []placement.Seat, now time.Time) NodeRemovalSaid {
	_, runs := n.where.nodes[n.id].engine()
	out := NodeRemovalSaid{Runs: runs || n.id == n.self.ID, Warnings: []string{}} // The one that looks does.
	if n.there() {
		at := n.copies(now)
		out.Removal.Copies, out.Bytes = at.left, at.bytes
		alone, _ := n.dataAlone(goes)
		for _, waits := range []string{at.waits, alone, n.answersFirst()} {
			if waits != "" {
				out.Warnings = append(out.Warnings, "It has to wait for something first: "+waits+".")
			}
		}
		if at.stay > 0 {
			out.Warnings = append(out.Warnings, fmt.Sprintf("%s with one copy less until there is another server, since every other one "+
				"has a copy already.", words.Count(at.stay, "stream goes on", "streams go on")))
		}
	}
	if unseen := n.unseen(goes); unseen != "" {
		out.Warnings = append(out.Warnings, unseen)
	}
	if _, member := n.voter(); member {
		stay := peersNamed(n.left(goes).Stay, n.servers.name)
		if len(stay) == 2 {
			out.Warnings = append(out.Warnings, fmt.Sprintf("Only %s are left to keep the company's data then, and nothing can be changed while "+
				"either is down.", words.And(stay)))
		}
		if _, unsaid := n.needs.over(len(stay), goes); len(unsaid) > 0 && len(stay) < config.SyncWindowCopies {
			out.Warnings = append(out.Warnings, syncUnsaid(unsaid)+".")
		}
	}
	stop, refused := n.bound(goes, seats)
	if len(stop) > 0 {
		out.Warnings = append(out.Warnings, fmt.Sprintf("No other node that takes work can run %s: give %s another placement first, or another "+
			"node what %s, or %s with this one.", words.AndMore(stop, boundNamed), oneOf(len(stop), "it", "them"),
			oneOf(len(stop), "it needs", "they need"), oneOf(len(stop), "it stops", "they stop")))
	}
	if len(refused) > 0 {
		out.Warnings = append(out.Warnings, fmt.Sprintf("No other node that takes work is signed in for %s: sign one in first, or the turns %s "+
			"without this one are refused.", words.AndMore(refused, boundNamed), oneOf(len(refused), "it takes", "they take")))
	}
	if !n.there() {
		said := n.said()
		switch i := slices.IndexFunc(said, func(row coord.NodePositions) bool { return row.NodeID == n.id }); {
		case i >= 0 && saysRead(said[i]):
			out.Warnings = append(out.Warnings, "What it had read of the logs is known by its report of "+said[i].At.UTC().Format(time.RFC3339)+
				": whatever it read after that and they don't hold is lost with it.")
		case i < 0 && n.unread[n.id]:
			out.Warnings = append(out.Warnings, "Whether it had read anything that the logs don't hold can't be told, since its row in the "+
				"position register can't be read: whatever that is is lost with it.")
		}
	}
	if len(n.standAt) > 0 && n.keepsData() {
		out.Warnings = append(out.Warnings, fmt.Sprintf("This node can't get past %s, and only a data node that can sees to the removal. Where "+
			"none can, evict %s by hand once it is down: `crewlet retention evict %s -confirm %s`. The removal ends once a data node that "+
			"isn't stuck there sees to it.", words.And(n.standAt), n.id, n.id, n.id))
	}
	if n.keepsData() {
		out.Warnings = append(out.Warnings, "Its own records are kept there alone, and can't be shown any more once it is gone: what its "+
			"agents' turns did step by step, what people did through it, when its schedules ran, and earlier versions of the company's settings "+
			"that were saved there. What the turns cost and what they changed stays. A backup made on it before keeps them.")
	}
	return out
}
