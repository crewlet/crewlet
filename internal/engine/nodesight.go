package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// WHAT A NODE'S REMOVAL GOES BY IS WHAT IS SO NOW, as it is asked for and at every look after: where the node is, who else is there,
// what its broker keeps and who still counts it. So a step that was left behind comes round again where what it was about does, such as
// a stream that lands on the node after the last one has left it, and nothing has to be remembered from one look to the next.

// fleetSight is the fleet as it is now, as far as who may go from it turns on that.
type fleetSight struct {
	where fleetWhere
	self  placement.NodeProfile // the node that looks
	// needed is whether the company needs a node with a role.
	needed func(placement.NodeRole) bool
	// rows is what each node that keeps the company's data, or once did, says it has of it, and known every node that ever kept
	// a record. ONE WHOSE ROW CAN'T BE READ is among them with no place in any log: it keeps data and counts on each log that hasn't
	// evicted it. unread is those, and last what each of them last said, where this node ever read it.
	rows   []coord.NodePositions
	known  map[string]bool
	unread map[string]bool
	last   []coord.NodePositions
	// counted and evicted are by how many of the state logs each is counted and evicted, once whoever sees to a removal asked for that
	// ([Engine.countedByLogs]). A LOG OF WHICH NOBODY CAN TELL IT IS IN BOTH: a node is gone only once none counts it, and back only once
	// none may have it evicted.
	counted, evicted map[string]int
	// needs is in how many copies each node that runs has to have the streams kept.
	needs copiesNeeded
	// servers are the broker's, nil where it is one node's alone or somebody else's. streams are what it keeps, and data who has all of
	// each state log, once anybody asked for what one of the nodes has ([Engine.copiesOn]).
	servers *brokerMembers
	streams []jetstream.FleetStream
	// heardBy is the servers as the one that leads them sees them, read with the streams.
	heardBy jetstream.MetaGroup
	data    []logHolders
	// more is what those nodes had read that the logs don't hold, by id, read with data.
	more map[string]readMore
	// declines is why the node that looks leaves the removals to another ([Engine.declinesRemovals]), where whoever looks asked.
	declines declineReason
}

// fleetSight reads it, but for the streams, the data and whom the logs count: a node without the company's data goes by this too, and has
// none of its logs.
func (e *Engine) fleetSight(ctx context.Context) (*fleetSight, error) {
	out := &fleetSight{self: e.itself(), needed: e.roleNeeded, known: map[string]bool{}}
	var err error
	if out.where, err = e.whereAll(ctx); err != nil {
		return nil, err
	}
	if out.needs, err = e.copiesNeeded(ctx, out.where); err != nil {
		return nil, fmt.Errorf("engine: read what the nodes say of themselves: %w", err)
	}
	// A NODE WITHOUT THE COMPANY'S DATA says nothing of it, and is known by its other records.
	records, err := e.backends.Fleet.NodeRecords(ctx, coord.NodeRecordsRead{Positions: true, Unread: true, Clocks: true, CaptureStamps: true})
	if err != nil {
		return nil, fmt.Errorf("engine: read what the fleet keeps of its nodes: %w", err)
	}
	out.rows, out.unread = withUnread(records.Positions, records.Unread), map[string]bool{}
	for _, row := range out.rows {
		out.known[row.NodeID] = true
	}
	for _, row := range records.Unread {
		out.unread[row.NodeID] = true
	}
	if s, none := e.stateLogOf(); none == nil {
		out.last = s.lastSaid(idsOf(records.Unread))
	}
	for _, clock := range records.Clocks {
		out.known[clock.NodeID] = true
	}
	for _, stamp := range records.CaptureStamps {
		out.known[stamp.NodeID] = true
	}
	if out.servers, err = e.FleetBroker().members(ctx, nil, 0); err != nil {
		return nil, fmt.Errorf("engine: ask the broker's servers who they are: %w", err)
	}
	return out, nil
}

// countedByLogs has fleet hold whom the state logs count, and whom they evicted, as this node's own copies of them say, or a log itself
// where the copy falls short of it ([statelog.RowsFallShort]). EVICTED GOES BY THE LOGS ALONE: a node without a row is no less evicted.
func (e *Engine) countedByLogs(ctx context.Context, fleet *fleetSight) (err error) {
	logs := e.readEvictions(ctx)
	if fleet.counted, _, err = logs.waitingFor(fleet.rows); err != nil {
		return err
	}
	fleet.evicted = map[string]int{}
	for _, log := range logs {
		for _, node := range slices.Concat(slices.Collect(maps.Keys(log.evicted)), slices.Collect(maps.Keys(log.hides))) {
			fleet.evicted[node] = logs.on(node) + logs.untold(node)
		}
	}
	return nil
}

// copyMover is the broker, as a removal needs it: declared here by its caller and satisfied by the JetStream queue.
type copyMover interface {
	FleetStreams(ctx context.Context) ([]jetstream.FleetStream, error)
	MoveCopy(ctx context.Context, name, peer string) error
}

// copiesWait is the longest that [Engine.copiesOn] takes: a look at every stream, which ends however many of them have no leader, and then
// the servers' word. EACH HAS A WAIT OF ITS OWN: in one for both, a single stream that nobody leads leaves none for the other.
const copiesWait = jetstream.FleetLook + brokerReadWait

// copiesOn has fleet hold what turns on what the nodes with the ids have: who else has all of the company's data, what they had read that the
// logs don't hold, and the broker's streams as
// they are now, with what each server says of them until it is told whether what those nodes keep is anywhere else. A STATE LOG THAT NOBODY
// CAN READ keeps nothing else from being known, so that is asked for at the same time.
func (e *Engine) copiesOn(ctx context.Context, fleet *fleetSight, ids ...string) error {
	ctx, cancel := context.WithTimeout(ctx, copiesWait)
	defer cancel()
	logs, enough := context.WithTimeout(ctx, brokerReadWait) // One without a leader would be waited for to the end.
	defer enough()
	var data sync.WaitGroup
	defer data.Wait()
	var peers []string // of those that the broker counts
	keep := false
	for _, id := range ids {
		n := fleet.of(id, nil)
		if _, member := n.voter(); member {
			peers = append(peers, n.peer)
		}
		keep = keep || n.keepsData()
	}
	if keep {
		data.Go(func() { fleet.data = e.holdersOfData(logs, fleet.readable()) })
		data.Go(func() { fleet.more = e.readMoreOf(logs, fleet.said(), ids) })
	}
	broker, is := e.backends.Queue.(copyMover)
	if !is || len(peers) == 0 {
		return nil
	}
	all, err := removalsInOrder(ctx, e.backends.Fleet)
	if err != nil {
		return err
	}
	var heard sync.WaitGroup // Beside the look at the streams, which takes as long where it takes any time.
	var unheard error
	heard.Go(func() {
		fleet.heardBy, unheard = e.FleetBroker().heard(ctx, func(group jetstream.MetaGroup) bool {
			by := &fleetSight{heardBy: group}
			return !slices.ContainsFunc(ids, func(id string) bool { return !by.of(id, nil).left(goesWith(all, id)).Decides() })
		})
	})
	streams, err := broker.FleetStreams(ctx)
	heard.Wait()
	if err != nil && !errors.Is(unheard, jetstream.ErrNoMetaLeader) { // Which has the streams unread as well.
		return err
	}
	if unheard != nil {
		return fmt.Errorf("engine: ask which of the broker's servers run: %w", unheard)
	}
	servers, err := e.FleetBroker().membersUntil(ctx, streams, func(b *brokerMembers) bool {
		return !slices.ContainsFunc(streams, func(s jetstream.FleetStream) bool {
			return slices.ContainsFunc(peers, func(peer string) bool { return slices.Contains(s.On, peer) && b.unsure(s, peer) != "" })
		})
	})
	if err != nil {
		return fmt.Errorf("engine: ask the broker's servers what they hold: %w", err)
	}
	fleet.streams, fleet.servers = streams, servers
	return nil
}

// readable is the rows that can be read: what another one's node has now nobody can tell, whatever it said last.
func (f *fleetSight) readable() []coord.NodePositions {
	return slices.DeleteFunc(slices.Clone(f.rows), func(row coord.NodePositions) bool { return f.unread[row.NodeID] })
}

// said is those and what the others last said: what a node had read by then it had, whatever became of its row.
func (f *fleetSight) said() []coord.NodePositions { return slices.Concat(f.readable(), f.last) }

// nodeSight is one node of it.
type nodeSight struct {
	*fleetSight
	id, peer string
	// streams are those with a copy on the node and those that can't be read, the smallest first.
	streams []seenStream
	// lastOn is the agents that were on it last ([Engine.lastOn]), where whoever looks asked.
	lastOn map[string]bool
}

// of is the node with the id. seen is how its streams came along so far, by name: one that can't be read now is as it was seen last.
func (f *fleetSight) of(id string, seen map[string]seenStream) *nodeSight {
	out := &nodeSight{fleetSight: f, id: id, peer: raftpeer.IDOf(id)}
	for _, s := range f.streams {
		if s.Unread != nil || slices.Contains(s.On, out.peer) {
			is := seen[s.Name]
			if is.Name, is.Unread = s.Name, s.Unread; s.Unread == nil {
				is.FleetStream = s
			}
			out.streams = append(out.streams, is)
		}
	}
	slices.SortStableFunc(out.streams, func(a, b seenStream) int { return cmp.Compare(a.Bytes, b.Bytes) })
	return out
}

// voter is the node's server among the broker's, false where they don't count it.
func (n *nodeSight) voter() (jetstream.MetaPeer, bool) {
	if n.servers == nil {
		return jetstream.MetaPeer{}, false
	}
	i := slices.IndexFunc(n.servers.peers, func(p jetstream.MetaPeer) bool { return p.Peer == n.peer })
	if i < 0 {
		return jetstream.MetaPeer{}, false
	}
	return n.servers.peers[i], true
}

// there is whether the node runs, or is on its way down or back: its engine, or its broker alone.
func (n *nodeSight) there() bool {
	voter, member := n.voter()
	return n.heard() || member && !voter.Offline
}

// heard is that of its engine, and false for one that can't run it: what it has is there again only once somebody has put that right, as
// with any that is down. The broker's other servers take a few minutes to see that one of them is down which said nothing.
func (n *nodeSight) heard() bool {
	at, is := n.where.nodes[n.id]
	return is && !at.fails() || n.id == n.self.ID
}

// answers is whether a process of the node said so itself as the others were asked: its engine, or its broker's server. One that is only
// there may be down for minutes, until the broker's other servers see it.
func (n *nodeSight) answers() bool {
	if n.heard() || n.servers == nil {
		return n.heard()
	}
	_, says := n.servers.says[n.peer]
	return says
}

// unheard is what is to be said of the node while its broker is counted as running and its engine isn't heard, "" where that needs nobody.
func (n *nodeSight) unheard() string {
	_, stopped := n.where.stopped[n.id]
	switch {
	case stopped || !n.answers():
		return ""
	case n.where.nodes[n.id].fails():
		return n.id + " is starting once more after its engine failed, and goes once it has started or failed again"
	}
	return n.id + " says nothing any more, though its broker still runs: if it hangs, end it on its machine"
}

// heardOf is whether the fleet ever heard of the node, and gone whether it is out: it isn't there, and nothing counts it.
func (n *nodeSight) heardOf() bool {
	_, stopped := n.where.stopped[n.id]
	_, member := n.voter()
	return n.there() || stopped || member || n.known[n.id]
}

func (n *nodeSight) gone() bool {
	_, member := n.voter()
	return !n.there() && !member && n.counted[n.id] == 0
}

// goesDown is what the node says of its way down for good, nil where it isn't on it.
func (n *nodeSight) goesDown() *coord.NodeAway {
	if entry := n.where.nodes[n.id].entry(); entry != nil && entry.Reason == coord.AwayStop {
		return entry
	}
	return nil
}

// besides is every node but this one that takes work and stays, goes being those that are to go, this one among them. The one that looks
// does whether or not its presence has landed.
func (n *nodeSight) besides(goes map[string]bool) []placement.NodeProfile {
	out := n.where.atWorkBeside(n.id)
	if n.id != n.self.ID && !slices.ContainsFunc(out, func(p placement.NodeProfile) bool { return p.ID == n.self.ID }) {
		out = append(out, n.self)
	}
	return slices.DeleteFunc(out, func(p placement.NodeProfile) bool { return goes[p.ID] })
}

// keepsData is whether the node keeps the company's data, by its presence, or did once.
func (n *nodeSight) keepsData() bool {
	profile, there := n.profile()
	return there && profile.HoldsData() || slices.ContainsFunc(n.rows, func(row coord.NodePositions) bool { return row.NodeID == n.id })
}

// profile is what the node does as it takes work ([whereabouts.profile]).
func (n *nodeSight) profile() (placement.NodeProfile, bool) {
	if n.id == n.self.ID {
		return n.self, true
	}
	return n.where.nodes[n.id].profile(n.id)
}

// wentBefore is the nodes that nobody counts on once the one called id is gone: itself, and each whose removal is so far that it is
// not to join the others any more. Another that is to go after it stays until then.
func wentBefore(all []coord.NodeRemoval, id string) map[string]bool {
	went := map[string]bool{id: true}
	for _, is := range all {
		went[is.Node] = went[is.Node] || is.StaysOut
	}
	return went
}

// copiesThere is what is to be done about the copies on a node whose broker runs.
type copiesThere struct {
	// left is how many of them another server could keep, and bytes what these hold. stay is how many streams go on with fewer, since
	// every other server has one.
	left, stay int
	bytes      uint64
	ready      []string // the streams whose copy can go now, in the order they are to
	onItsWay   bool     // whether one is
	waits      string   // why one of them can't go yet, "" for none
}

// copies is that at now.
func (n *nodeSight) copies(now time.Time) (out copiesThere) {
	for _, s := range n.streams {
		if s.Unread != nil {
			out.waits = cmp.Or(out.waits, s.Name+" can't be read: "+s.Unread.Error())
			continue
		}
		moves := slices.Contains(s.Leave, n.peer)
		stays := !moves && len(s.On) > 1 && n.servers.takers(s.FleetStream) == 0
		var why string
		if stays {
			out.stay++
			why = n.servers.unsure(s.FleetStream, n.peer)
		} else {
			out.left++
			out.bytes += s.Bytes
			why = n.servers.holdsBack(s.FleetStream, n.peer)
		}
		switch {
		case moves && (!s.read || s.onItsWay(now)): // Whoever looks for the first time can't say that it isn't.
			out.onItsWay = true
		case moves:
			out.waits = cmp.Or(out.waits, fmt.Sprintf("another server is being given %s, and came no nearer for %s", s.Name,
				statelog.SpokenSpan(fleetSettingsQuiet)))
		case why != "":
			out.waits = cmp.Or(out.waits, s.Name+" can't leave it yet: "+why)
		case !stays:
			out.ready = append(out.ready, s.Name)
		}
	}
	return out
}

// lossesOnRecord is how many streams of each kind the record of a removal names, which has room for that and is said in an alarm. Whoever is
// to give them up is told each ([nodeSight.loses]).
const lossesOnRecord = 3

// lost is what may be gone for good with a node that is down, a clause on each: a stream with no other copy, one that nobody can read, which
// may be such a one, one whose other copies weren't compared with the node's, and the company's data. FROM WHEN IT WENT BY ITS OWN JUDGEMENT ONLY
// THE FIRST TWO CAN BE: it had nothing then that the others lacked ([Engine.keepsNothing]), and nothing but a stream made since is there alone.
// One that another server was seen to have is none of these while its servers choose which leads. shown is how many streams of each kind it names.
func (n *nodeSight) lost(went map[string]bool, itself bool, shown int) (what []words.Said) {
	var only, unread, unsure []words.Said
	first := ""
	if _, member := n.voter(); member { // Else no stream has a copy there any more.
		for _, s := range n.streams {
			switch {
			case s.Unread != nil && itself && slices.ContainsFunc(s.On, func(peer string) bool { return peer != n.peer }):
			case s.Unread != nil:
				unread = append(unread, words.Said(s.Name))
			case len(s.On) == 1:
				only = append(only, words.Said(s.Name))
			default:
				if why := n.servers.unsure(s.FleetStream, n.peer); why != "" {
					unsure, first = append(unsure, words.Said(s.Name)), cmp.Or(first, why)
				}
			}
		}
	}
	if len(only) > 0 {
		what = append(what, words.Said("nothing else has a copy of "+words.AndMore(only, shown)))
	}
	if len(unread) > 0 {
		what = append(what, words.Said(words.AndMore(unread, shown)+" can't be read, as if nothing else had a copy"))
	}
	if itself {
		return what
	}
	if len(unsure) > 0 {
		what = append(what, words.Said("whether what it had of "+words.AndMore(unsure, shown)+" is anywhere else can't be told: "+first))
	}
	if alone, _ := n.dataAlone(went); alone != "" {
		what = append(what, words.Said(alone))
	}
	if more := n.more[n.id].clause(shown); more != "" {
		what = append(what, words.Said(more))
	}
	return what
}

// answersFirst is what somebody has to answer on the node, which runs, before it goes: what becomes of more that it had read than the logs
// hold. "" for nothing. NOBODY ELSE CAN BE GIVEN THAT, so it isn't waited for as a copy is: a re-anchor there settles it, or the word that it
// may be lost, once the node is down.
func (n *nodeSight) answersFirst() string {
	more := n.more[n.id]
	why := more.clause(lossesOnRecord)
	if logs := len(more.logs) + len(more.asks); logs > 0 {
		why += ": re-anchor " + oneOf(logs, "that log", "those logs") + " on it, as `crewlet retention status` there says, or stop it " +
			"and remove it without that"
	}
	return why
}

// asking is the nodes that run and stay, and serve nothing of a log until somebody answers what becomes of more that they had read.
func (n *nodeSight) asking(went map[string]bool) (nodes []words.Said) {
	for _, row := range n.rows {
		asks := func(at coord.DomainPosition) bool { return at.Asks != nil && *at.Asks }
		if !went[row.NodeID] && n.where.nodes[row.NodeID].liveData() && slices.ContainsFunc(slices.Collect(maps.Values(row.Domains)), asks) {
			nodes = append(nodes, words.Said(row.NodeID))
		}
	}
	slices.Sort(nodes)
	return nodes
}

// mayHoldRemovals is whether a node that runs as p may hold the duty of the removals.
func mayHoldRemovals(p placement.NodeProfile) bool { return p.RunsWorkers() && p.HoldsData() }

// carriers is the nodes beside this one whose engine may see to the removals, by id: whether one leaves them to another now only that one
// knows ([Engine.declinesRemovals]). ONE THAT TAKES NO WORK TOO, drained or to go itself, since it goes on with that until it is down; and
// one that doesn't say what it does may be one.
func (n *nodeSight) carriers() (nodes []string) {
	for id, at := range n.where.nodes {
		if _, runs := at.engine(); !runs || id == n.id || id == n.self.ID {
			continue
		}
		if profile, said := at.profile(id); !said || mayHoldRemovals(profile) {
			nodes = append(nodes, id)
		}
	}
	if n.id != n.self.ID && mayHoldRemovals(n.self) { // Whether or not its presence has landed.
		nodes = append(nodes, n.self.ID)
	}
	slices.Sort(nodes)
	return nodes
}

// unseen says that nobody would see to it that this node, which is down, is gone, and what somebody has to do, "" where one may. A node that
// asks leaves that to another, which its row shows, and so may the one that looks. OF EVERY OTHER ONE IT ISN'T KNOWN, and the record says it
// once nobody took it ([nodeRemovalsDuty.saysNobodyDoes]).
func (n *nodeSight) unseen(went map[string]bool) string {
	if n.heard() {
		return ""
	}
	asking, may := n.asking(went), n.carriers()
	asks := func(node string) bool { return slices.Contains(asking, words.Said(node)) }
	open := slices.DeleteFunc(slices.Clone(may), asks)
	here := slices.Contains(open, n.self.ID) && n.declines.key != "" && !n.declines.lastResort
	switch {
	case len(may) == 0:
		return ""
	case len(open) == 0:
		asked := make([]words.Said, len(may))
		for i, node := range may {
			asked[i] = words.Said(node)
		}
		return fmt.Sprintf("Nobody sees to it yet: %s had read more of a log than that holds. Re-anchor what %s about, as `crewlet retention "+
			"status` there says, and it goes on.", words.And(asked), oneOf(len(asked), "it asks", "one of them asks"))
	case !here:
		return ""
	case len(open) == 1:
		return "Nobody sees to it yet: " + leavesRemovals(n.self.ID, n.declines) + "."
	}
	return fmt.Sprintf("Whether anybody sees to it can't be told yet: %s. Unless another one takes it, `crewlet fleet removals` says so "+
		"within a few minutes.", leavesRemovals(n.self.ID, n.declines))
}

// dataAlone is that no other node which runs and stays has all of the company's data where this one does, "" where another has, and whether
// that is known, or only can't be told. WHAT A NODE LACKS OF A LOG that was trimmed it can't read on from there: it has to be given another
// one's data as a whole, and only a node with all of it can.
//
// OF ONE WHOSE ROW CAN'T BE READ nobody can tell how much it has. So it may have all, where nobody who stays has, and it is never the one
// that has all beside a node that goes.
func (n *nodeSight) dataAlone(went map[string]bool) (why string, known bool) {
	if !n.keepsData() {
		return "", true
	}
	stays := func(id string) bool {
		return !went[id] && (id == n.self.ID && n.self.HoldsData() || n.where.nodes[id].liveData())
	}
	var untold []words.Said // that stay, and may have all
	for _, id := range slices.Sorted(maps.Keys(n.unread)) {
		if stays(id) {
			untold = append(untold, words.Said(id))
		}
	}
	for _, on := range n.data {
		switch {
		case slices.ContainsFunc(slices.Sorted(maps.Keys(on.nodes)), func(id string) bool { return on.nodes[id] && stays(id) }):
		case on.unread != nil:
			says := removalSays(on.unread)
			if log, is := errors.AsType[*logUnread](on.unread); is && log.unled() {
				says = "no server that leads the log of " + log.log + " answered"
			}
			why = cmp.Or(why, "whether another node has all of the company's data can't be told: "+says)
		case len(untold) > 0 && (on.nodes[n.id] || n.unread[n.id]):
			why = cmp.Or(why, "whether another node has all of the company's data can't be told: "+n.rowsUnread(untold))
		case on.nodes[n.id]:
			return "no other node that runs has all of the company's data", true
		case n.unread[n.id]:
			return "no other node that runs has all of the company's data, and how much " + n.id + " has can't be told: " +
				n.rowsUnread([]words.Said{words.Said(n.id)}), false
		}
	}
	return why, why == ""
}

// rowsUnread says that the rows of nodes can't be read, and what helps where one of them runs. One that is down writes its row as it starts.
func (n *nodeSight) rowsUnread(nodes []words.Said) string {
	why := fmt.Sprintf("the position register's %s of %s can't be read", oneOf(len(nodes), "row", "rows"), words.And(nodes))
	if slices.ContainsFunc(nodes, func(id words.Said) bool { return n.where.nodes[string(id)].liveData() }) {
		why += ", so upgrade " + n.self.ID + " if a newer build runs there"
	}
	return why
}

// rolesAlone is the node's roles that the company needs and no other node which stays has, but for those that its removal gives up. It is
// nil where others have each, and where nobody can say what the node does.
func (n *nodeSight) rolesAlone(is coord.NodeRemoval, went map[string]bool) *RolesNeedNode {
	profile, there := n.profile()
	if !there {
		return nil
	}
	alone, _ := errors.AsType[*RolesNeedNode](rolesSpared(profile, n.besides(went), neededBeside(n.needed, is), nil))
	return alone
}

// loses is what the company would be without for good once the node is gone too, and by which word it may go all the same: the roles that
// only it has while it runs, and what it alone has once it is down. What is has given up already is not among it.
func (n *nodeSight) loses(is coord.NodeRemoval, went map[string]bool) (loss coord.RemovalLoss, what []words.Said, roles []placement.NodeRole) {
	if !n.there() {
		if what = n.lost(went, is.Step.Left(), math.MaxInt); len(what) > 0 && !is.WithoutCopies {
			return coord.LosesCopies, what, nil
		}
		return "", nil, nil
	}
	if alone := n.rolesAlone(is, went); alone != nil {
		return coord.LosesRoles, []words.Said{words.Said(alone.Why())}, alone.Roles
	}
	return "", nil, nil
}

// removalDeed is one thing that is done for a node's removal.
type removalDeed string

const (
	removalMoves    removalDeed = "move"    // have another server take a stream's copy
	removalStops    removalDeed = "stop"    // tell the node to go down for good
	removalLeaves   removalDeed = "leave"   // have the broker's servers count it no more
	removalEvicts   removalDeed = "evict"   // have the state logs count it no more
	removalStarts   removalDeed = "start"   // tell what stands in for the node to start it
	removalRestarts removalDeed = "restart" // tell the node, which is on its way down, to come back
	removalReadmits removalDeed = "readmit" // have the state logs count it again
	removalDrops    removalDeed = "drop"    // take the removal off the record
)

// removalNext is what comes next for a node's removal: where it stands, and what is to be done or waited for.
type removalNext struct {
	step   coord.RemovalStep
	copies int
	deed   removalDeed
	// streams are those of which the server called peer is to give a copy up, in the order they are to go.
	streams []string
	peer    string
	// waits is what somebody has to see to first, "" where nothing needs anybody, and unless which loss goes past that, "" for none.
	waits  string
	unless coord.RemovalLoss
	// behind is the node whose removal comes first, "" for none, and runs whether a process of the node says that it does
	// ([nodeSight.answers]).
	behind string
	runs   bool
}

// next is what comes next at now for the node, whose removal stands as is does, and which was told last what told is. went are the nodes that
// nobody counts on once it is gone ([wentBefore]).
//
// ITS COPIES GO FIRST, WHILE IT RUNS, one at a time and the smallest first: each is read off the disks that the company works with, and no
// stream has fewer on the way. Only then does it go down, for what nothing else has a copy of then is lost with it.
func (n *nodeSight) next(is coord.NodeRemoval, told NodeOrder, went map[string]bool, now time.Time) removalNext {
	switch {
	case is.Step == coord.RemovalReturns:
		return n.returns()
	case n.there():
		return n.goes(is, told, went, n.copies(now))
	}
	if lost := n.lost(went, is.Step.Left(), lossesOnRecord); len(lost) > 0 && !is.WithoutCopies {
		out := removalNext{step: is.Step, copies: is.Copies, unless: coord.LosesCopies}
		if !is.Step.Left() {
			out.step = coord.RemovalMoves
		}
		back := "start it"
		if is.StaysOut { // It isn't to start as it is.
			back = "have it back"
		}
		out.waits = n.id + " is down, and " + words.And(lost) + ": " + back + ", or remove it without that"
		return out
	}
	if _, member := n.voter(); member {
		return removalNext{step: coord.RemovalLeaves, deed: removalLeaves}
	}
	if n.counted[n.id] > 0 {
		return removalNext{step: coord.RemovalLeaves, deed: removalEvicts}
	}
	return removalNext{step: coord.RemovalOut}
}

// goes is that for one that runs.
//
// WHAT THE OTHERS COULD NEVER GO ON WITHOUT IS ASKED AT EACH LOOK, and nothing is done until that is put right: another server may have gone
// down since the removal was asked for, or two nodes have been removed at one moment. WHAT IT ALONE HAS IS WAITED FOR, however the removal
// was asked for: as long as it runs, others can be given it.
func (n *nodeSight) goes(is coord.NodeRemoval, told NodeOrder, went map[string]bool, at copiesThere) removalNext {
	out := removalNext{step: is.Step, copies: at.left}
	never, roles, down := n.never(went), n.rolesAlone(is, went), n.goesDown()
	if is.Step.Left() {
		// SOMETHING OF IT RUNS AGAIN, or still does. Once its engine does it may have anything by now, and goes once more.
		out.step = coord.RemovalLeaves
		if _, runs := n.where.nodes[n.id].engine(); runs && down == nil {
			out.step = coord.RemovalMoves
		}
	}
	alone, known := n.dataAlone(went)
	switch {
	case down != nil && is.Step == coord.RemovalLeaves && down.Waits == "": // It judged that itself, and nothing holds it any more.
	case len(never) > 0:
		out.waits = strings.Join(never, "; ")
	case at.onItsWay:
	case len(at.ready) > 0:
		out.deed, out.streams, out.peer = removalMoves, at.ready, n.peer // Of what lands on it while it finishes its work too.
	case !n.heard():
		out.waits = n.unheard()
	case at.waits != "":
		out.waits = at.waits
	case alone != "":
		if out.waits = alone; known {
			out.waits += " yet: another has to be given it first, by one of its own version"
			if asking := n.asking(went); len(asking) > 0 {
				out.waits = fmt.Sprintf("%s yet: %s had read more of a log than that holds, so re-anchor that log there first, as `crewlet "+
					"retention status` there says", alone, words.And(asking))
			}
		}
	case n.answersFirst() != "":
		out.waits = n.answersFirst()
	case roles != nil:
		out.waits, out.unless = roles.Why()+": give another one that first, or remove "+n.id+" without it", coord.LosesRoles
	case down != nil && told == removalOrder(is, NodeStop):
		out.waits = strings.TrimSuffix(down.Waits, ".")
	default: // Once more where somebody has hurried it since, or it runs again.
		out.deed, out.step = removalStops, coord.RemovalStops
	}
	return out
}

// returns is that for one which somebody has back: what stands in for it starts it, and once it has caught up it is counted again.
//
// IT ISN'T OVER BEFORE THE NODE RUNS, though every log may count it: one that found itself removed as it started stays down until it is told
// otherwise, and what stands in for it may not have said so yet, or reach none of the others just now.
func (n *nodeSight) returns() removalNext {
	out, caught := removalNext{step: coord.RemovalReturns}, ""
	if n.evicted[n.id] > 0 {
		caught = ": it is counted again once it has caught up with the others"
	}
	_, runs := n.where.nodes[n.id].engine()
	stopped, is := n.where.stopped[n.id]
	stands := is && stopped.Standing(n.where.now)
	switch {
	case n.goesDown() != nil:
		// IT IS TO COME BACK INSTEAD, and not only not to go: it takes no work any more, and might wait for ever to be let go.
		out.deed = removalRestarts
	case stands && stopped.Boot != "":
		out.deed = removalStarts
	case stands: // Its engine has just ended, and what stands in for it takes the start once it answers.
	case n.heard() && n.evicted[n.id] > 0:
		out.deed = removalReadmits // Which the logs refuse until it has caught up.
	case runs || n.id == n.self.ID:
		out.deed = removalDrops
	case n.heard(): // It is on its way up.
	case n.where.nodes[n.id].fails():
		out.waits = n.id + " can't run its engine" + caught
	default:
		out.waits = "start " + n.id + " where it runs" + caught
	}
	return out
}
