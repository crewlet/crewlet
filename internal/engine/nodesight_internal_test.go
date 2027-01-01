package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// everyRole is what a data node of a removal's cases does.
var everyRole = []placement.NodeRole{placement.RoleData, placement.RoleIngress, placement.RoleSeats, placement.RoleWorkers}

// dataLogs are the state logs of a removal's cases.
var dataLogs = []string{"chat", "kb", "tracker"}

// seenFleet is a fleet as node-a sees it. Its data nodes are fleetServers, each with every role, one of the broker's servers and all of
// dataLogs, each of which counts it, but where a case has it otherwise.
type seenFleet struct {
	data    []string
	seats   []string                        // that do nothing but run seats
	roles   map[string][]placement.NodeRole // of a data node that hasn't all of them
	labels  map[string]map[string]string    // of a data node that has some
	without map[string][]placement.Thing    // of what the agents need, a data node's machine
	away    map[string]coord.NodeAway       // what a node says of its way down or back
	stopped []string                        // that somebody had stopped, and what stands in for them says so
	silent  []string                        // that are down, without a word of why
	fails   []string                        // whose engines can't run, and whose servers are down with that
	tries   []string                        // whose engines failed, and start once more with their servers up already
	hangs   []string                        // whose engines say nothing any more, while their servers answer
	untold  []string                        // whose entries don't say what they do
	unseen  []string                        // whose servers are down, which all but their leader haven't seen yet
	unheld  []string                        // that run, and whose presence hasn't landed
	rowless []string                        // of the data nodes, that no log counts yet, since they wrote no row
	heardOf []string                        // of which nothing is left but a record that isn't a row
	left    []string                        // that the broker counts no more
	counted map[string]int                  // by how many state logs, where it isn't all of them
	evicted map[string]int
	lacks   map[string][]string // by state log, the nodes that haven't all of it
	unread  map[string]error    // by state log, why nobody could tell who has
	more    map[string]readMore // what a node had read that the logs don't hold
	badRows map[string]bool     // whose rows can't be read, and whether node-a had read them before
	asks    []string            // the nodes that serve nothing of a log until somebody answers them
	leaves  declineReason       // why node-a leaves the removals to another
	report  time.Time           // when each wrote its row, where a case goes by that
	stood   uint64              // how far it had read then
	needed  []placement.NodeRole
	streams []jetstream.FleetStream
	copies  map[string]map[string]shortcopy.Copy // by stream and server, where that isn't known to be whole
	servers map[string]shortcopy.Member          // what one says of its store, where it has a limit
	needs   copiesNeeded
}

// sight is that fleet, read.
func (f seenFleet) sight() *fleetSight {
	if f.data == nil {
		f.data = fleetServers
	}
	self := member(f.data[0], everyRole...)
	self.Lacks = f.without[self.ID]
	out := &fleetSight{declines: f.leaves, self: self, streams: f.streams, needs: f.needs, evicted: map[string]int{}, more: f.more,
		known: map[string]bool{}, unread: map[string]bool{}, counted: map[string]int{},
		needed: func(role placement.NodeRole) bool { return slices.Contains(f.needed, role) },
		where:  fleetWhere{nodes: map[string]whereabouts{}, stopped: map[string]coord.NodeAway{}, now: clockHere()}}
	for _, node := range f.heardOf {
		out.known[node] = true
	}
	for _, name := range dataLogs {
		has := map[string]bool{}
		for _, node := range f.data {
			_, bad := f.badRows[node]
			has[node] = f.unread[name] == nil && !slices.Contains(f.lacks[name], node) && !slices.Contains(f.rowless, node) && !bad
		}
		out.data = append(out.data, logHolders{log: name, nodes: has, unread: f.unread[name]})
	}
	down := func(node string) bool {
		return slices.Contains(f.stopped, node) || slices.Contains(f.silent, node) || slices.Contains(f.fails, node)
	}
	stands := func(profile placement.NodeProfile) {
		at := whereabouts{held: &coord.Lease{Resource: coord.NodeResource(profile.ID), Owner: testBoot(profile.ID), Meta: profile.Meta()}}
		says := func(entry coord.NodeAway) {
			if !slices.Contains(f.untold, profile.ID) {
				entry.Roles = profile.Roles.String()
			}
			at = whereabouts{away: &entry}
		}
		if away, is := f.away[profile.ID]; is {
			says(away)
		}
		fails, tries := slices.Contains(f.fails, profile.ID), slices.Contains(f.tries, profile.ID)
		if failed := isAway(profile.ID, coord.AwayFailed); fails || tries {
			if tries {
				failed.State = coord.AwayStarting
			}
			says(failed)
		}
		if fails || !down(profile.ID) && !slices.Contains(f.unheld, profile.ID) && !slices.Contains(f.hangs, profile.ID) {
			out.where.nodes[profile.ID] = at
		}
	}
	for _, node := range f.seats {
		stands(placement.NodeProfile{ID: node, Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf})
	}
	for _, node := range f.stopped {
		out.where.stopped[node] = isStopped(node)
	}
	group := groupOf(f.data...)
	var says []shortcopy.Member
	for i, node := range f.data {
		roles, some := f.roles[node]
		if !some {
			roles = everyRole
		}
		profile := member(node, roles...)
		profile.Labels, profile.Lacks = f.labels[node], f.without[node]
		stands(profile)
		if out.evicted[node] = f.evicted[node]; !slices.Contains(f.rowless, node) {
			asks := map[string]coord.DomainPosition{"chat": {Asks: new(false)}, "kb": {Asks: new(slices.Contains(f.asks, node))}, "tracker": {Stood: coord.StoodIn{Seq: f.stood}}}
			row := coord.NodePositions{NodeID: node, At: f.report, Domains: asks}
			out.known[node], out.counted[node] = true, len(dataLogs)
			if last, bad := f.badRows[node]; bad {
				out.unread[node] = true
				if row = (coord.NodePositions{NodeID: node}); last {
					out.last = append(out.last, coord.NodePositions{NodeID: node, At: f.report, Domains: asks})
				}
			}
			out.rows = append(out.rows, row)
		}
		if counted, is := f.counted[node]; is {
			out.counted[node] = counted
		}
		group.Peers[i].Offline = down(node) && !slices.Contains(f.unseen, node)
		one, limited := f.servers[node]
		if !limited {
			one = shortcopy.Member{Limit: -1}
		}
		one.Node, one.Copies = node, map[string]shortcopy.Copy{}
		for _, s := range f.streams {
			if slices.Contains(s.On, raftpeer.IDOf(node)) {
				one.Copies[s.Name] = shortcopy.Copy{Last: s.Last, Bytes: s.Bytes, Whole: true}
			}
			if copied, is := f.copies[s.Name][node]; is {
				one.Copies[s.Name] = copied
			}
		}
		if !down(node) || slices.Contains(f.hangs, node) {
			says = append(says, one)
		}
	}
	group.Peers = slices.DeleteFunc(group.Peers, func(p jetstream.MetaPeer) bool { return slices.Contains(f.left, p.Name) })
	out.servers = membersOf(group.Peers, says, f.streams)
	out.heardBy = ledBy(group, slices.DeleteFunc(slices.Clone(f.unseen), func(node string) bool { return slices.Contains(f.hangs, node) })...)
	return out
}

// keptOn is a stream of so many bytes with a whole copy on each of servers, the first of which leads it.
func keptOn(name string, bytes uint64, servers ...string) jetstream.FleetStream {
	return jetstream.FleetStream{Name: name, Copies: len(servers), Sure: len(servers), Has: len(servers), Full: len(servers),
		Last: 100, Bytes: bytes, On: peersOf(servers...)}
}

// goesFrom is s once the server to is being given the copy that node keeps. It is on both until that is done, as the broker has it.
func goesFrom(node, to string, s jetstream.FleetStream) jetstream.FleetStream {
	s.Moving, s.Leave, s.Behind = true, peersOf(node), []string{to}
	s.On = append(slices.Clone(s.On), peersOf(to)...)
	return s
}

// finishes is node on its way down for good, with what it waits for.
func finishes(node, waits string) map[string]coord.NodeAway {
	entry := ordered(node, "1", coord.AwayStop)
	entry.Waits = waits
	return map[string]coord.NodeAway{node: entry}
}

// WHAT COMES NEXT FOR A REMOVAL FOLLOWS FROM WHAT IS SO, wherever it stands: a node gives its copies away while it runs, one at a time and
// the smallest first, then goes down, and only one that is down is counted no more. A step that was left behind comes round again. WHAT
// THE OTHERS COULD NOT GO ON WITHOUT, AND WHAT ONLY THE NODE HAS, IS WAITED FOR AT EVERY STEP, and only the word for just that goes past it.
//
// Mutations: take the largest first; have two go at once; stop a node that still has a copy which another could take, or one whose other
// copies aren't known to be whole; call one that is moving one that nobody else can take; go by what a holder before this one told it; stop
// once and never again; take one off the broker that is only not heard, or with the only copy of anything; keep the copies of one that is only
// not heard, or say nothing of it, or say it of one that is down; leave out the logs; let one that runs again stay, or go as it did before,
// whatever it has since, or as one that judged that itself; ask what the others need as it is asked for alone; let either loss go past the
// other, past a role that nobody was told of, or past what one that runs has; have one that is out start again as it is; have one that went by
// itself wait; pass what it had read that no log holds, or go past that by the word for its roles; take one whose engine can't run for one that runs, or say nothing as that starts once more; know roles only while it takes work;
// take one whose row can't be read for one that has none of the data, or another for one that has all of it or surely hasn't.
func TestWhatComesNextForANodeThatGoes(t *testing.T) {
	t.Parallel()
	now := time.Now()
	const goes = "node-c"
	stops := func(is coord.NodeRemoval) NodeOrder { return removalOrder(is, NodeStop) }
	small, large := keptOn("SMALL", 10, goes), keptOn("LARGE", 500, goes)
	const (
		hangs  = "node-c says nothing any more, though its broker still runs: if it hangs, end it on its machine"
		alone  = "no other node that runs has all of the company's data yet: another has to be given it first, by one of its own version"
		start  = ": start it, or remove it without that"
		badRow = "no other node that runs has all of the company's data, and how much node-c has can't be told: the position register's row of " +
			"node-c can't be read"
		read = "it had read CREWLET_KB_LOG up to record 90 of generation 1, which the log doesn't hold"
		role = `no other node that takes work has the role "ingress": give another one that first, or remove node-c without it`
	)
	readOn := func(logs ...words.Said) map[string]readMore { return map[string]readMore{goes: {logs: logs}} }
	oneLog := readOn("CREWLET_KB_LOG up to record 90 of generation 1")
	chosen := keptOn("CHOSEN", 10, goes, "node-a") // Its servers choose a leader now, and it was read before.
	chosen.Unread = errors.New("no leader")
	onlyIngress := seenFleet{needed: []placement.NodeRole{placement.RoleIngress}, roles: map[string][]placement.NodeRole{
		"node-a": {placement.RoleData, placement.RoleWorkers}, "node-b": {placement.RoleData, placement.RoleSeats}}}
	finishing := onlyIngress
	finishing.away = finishes(goes, "ceo still works there.")
	mailToo := onlyIngress
	mailToo.needed = []placement.NodeRole{placement.RoleIngress, placement.RoleMail}
	mailToo.roles = map[string][]placement.NodeRole{goes: append(slices.Clone(everyRole), placement.RoleMail)}
	maps.Copy(mailToo.roles, onlyIngress.roles)
	toStart := onlyIngress // Its engine was down, and what stands in for that says only that it comes.
	toStart.away, toStart.untold = map[string]coord.NodeAway{goes: isAway(goes, coord.AwayGone)}, []string{goes}
	starting := isAway(goes, coord.AwayStarting)
	for name, tc := range map[string]struct {
		fleet  seenFleet
		step   coord.RemovalStep
		again  bool // whether it was out before, and goes a second time
		gives  []coord.RemovalLoss
		went   []string // before it
		hurry  bool     // since it was told
		told   bool
		nearer time.Duration // how long ago what goes last came nearer
		want   removalNext
	}{
		"its smallest copy goes first": {fleet: seenFleet{streams: []jetstream.FleetStream{large, small}}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalMoves, copies: 2, deed: removalMoves, streams: []string{"SMALL", "LARGE"}, peer: raftpeer.IDOf(goes)}},
		"one at a time": {fleet: seenFleet{streams: []jetstream.FleetStream{large, goesFrom(goes, "node-b", small)}}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalMoves, copies: 2}},
		"one that nobody else is left to take once it is moved": {fleet: seenFleet{streams: []jetstream.FleetStream{
			goesFrom(goes, "node-b", keptOn("TWO", 10, goes, "node-a"))}}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalMoves, copies: 1}},
		"one that comes no nearer": {fleet: seenFleet{streams: []jetstream.FleetStream{goesFrom(goes, "node-b", small)}}, step: coord.RemovalMoves,
			nearer: 2 * fleetSettingsQuiet, want: removalNext{step: coord.RemovalMoves, copies: 1,
				waits: "another server is being given SMALL, and came no nearer for " + statelog.SpokenSpan(fleetSettingsQuiet)}},
		"what it waits for doesn't keep the next one back": {fleet: seenFleet{streams: []jetstream.FleetStream{goesFrom(goes, "node-b", small), large}},
			step: coord.RemovalMoves, nearer: 2 * fleetSettingsQuiet,
			want: removalNext{step: coord.RemovalMoves, copies: 2, deed: removalMoves, streams: []string{"LARGE"}, peer: raftpeer.IDOf(goes)}},
		"one that no other has the room for": {fleet: seenFleet{streams: []jetstream.FleetStream{small},
			servers: map[string]shortcopy.Member{"node-b": {Limit: 10, Stored: 9}}}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalMoves, copies: 1, waits: "SMALL can't leave it yet: node-b may store 10 B, and one more copy would " +
				"leave less than a tenth of that free: " + moreRoom}},
		"the same, whatever it may go without": {fleet: seenFleet{streams: []jetstream.FleetStream{small},
			servers: map[string]shortcopy.Member{"node-b": {Limit: 10, Stored: 9}}}, step: coord.RemovalMoves, gives: coord.RemovalLosses,
			want: removalNext{step: coord.RemovalMoves, copies: 1, waits: "SMALL can't leave it yet: node-b may store 10 B, and one more copy would " +
				"leave less than a tenth of that free: " + moreRoom}},
		"its only copy, while every other server's store is off": {fleet: seenFleet{streams: []jetstream.FleetStream{small},
			servers: map[string]shortcopy.Member{"node-a": {Limit: -1, Off: true}, "node-b": {Limit: -1, Off: true}}}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalMoves, copies: 1, deed: removalMoves, streams: []string{"SMALL"}, peer: raftpeer.IDOf(goes)}},
		"one that can't be read": {fleet: seenFleet{streams: []jetstream.FleetStream{{Name: "LOST", Unread: errors.New("no leader")}}},
			step: coord.RemovalMoves, want: removalNext{step: coord.RemovalMoves, waits: "LOST can't be read: no leader"}},
		"one that every other server has": {fleet: seenFleet{streams: []jetstream.FleetStream{keptOn("ALL", 10, fleetServers...)}},
			step: coord.RemovalMoves, want: removalNext{step: coord.RemovalStops, deed: removalStops}},
		"the same, whose other copies may lack something": {fleet: seenFleet{streams: []jetstream.FleetStream{keptOn("ALL", 10, fleetServers...)},
			copies: map[string]map[string]shortcopy.Copy{"ALL": {"node-b": {Last: 100}}}}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalMoves, waits: "ALL can't leave it yet: node-b's copy isn't known to hold all that the others do, and " +
				"could be the one that stays (if that goes on, let the work pause for a minute)"}},
		"another server went down since": {fleet: seenFleet{silent: []string{"node-b"}, streams: []jetstream.FleetStream{small}},
			step: coord.RemovalMoves, gives: coord.RemovalLosses,
			want: removalNext{step: coord.RemovalMoves, copies: 1, waits: "too few of the broker's servers would run to decide anything without node-c " +
				"while node-b is down: start it, or remove it first"}},
		"another one that is needed went before it": {step: coord.RemovalStops, went: []string{"node-b"},
			want: removalNext{step: coord.RemovalStops, waits: "one node would be left to keep the company's data, and it takes two at least: " +
				"add another one first"}},
		"the only one with all of the data": {fleet: seenFleet{lacks: map[string][]string{"kb": {"node-a", "node-b"}}}, step: coord.RemovalMoves,
			gives: coord.RemovalLosses, want: removalNext{step: coord.RemovalMoves, waits: alone}},
		"the other with all of the data went before it": {fleet: seenFleet{data: []string{"node-a", "node-b", goes, "node-d"},
			lacks: map[string][]string{"kb": {"node-a", "node-b"}}}, step: coord.RemovalMoves, went: []string{"node-d"},
			want: removalNext{step: coord.RemovalMoves, waits: alone}},
		"the other with all of the data is down": {fleet: seenFleet{data: []string{"node-a", "node-b", goes, "node-d", "node-e"}, silent: []string{"node-d"},
			lacks: map[string][]string{"kb": {"node-a", "node-b", "node-e"}}}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalMoves, waits: alone}},
		"another one has all of the data": {fleet: seenFleet{lacks: map[string][]string{"kb": {"node-a"}, "chat": {"node-b"}}}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalStops, deed: removalStops}},
		"it lacks some of it as the others do": {fleet: seenFleet{lacks: map[string][]string{"kb": fleetServers}}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalStops, deed: removalStops}},
		"it keeps none of the data, and nobody can tell who has all of it": {fleet: seenFleet{data: []string{"node-a", "node-b", "node-d"},
			seats: []string{goes}, unread: map[string]error{"kb": errors.New("engine: no answer")}}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalStops, deed: removalStops}},
		"whoever looks has all of the data, and its presence hasn't landed": {fleet: seenFleet{unheld: []string{"node-a"},
			lacks: map[string][]string{"kb": {"node-b"}}}, step: coord.RemovalMoves, want: removalNext{step: coord.RemovalStops, deed: removalStops}},
		"nobody can tell who has all of the data": {fleet: seenFleet{unread: map[string]error{"kb": errors.New("engine: no answer")}}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalMoves, waits: "whether another node has all of the company's data can't be told: no answer"}},
		"nobody leads the log of some of the data": {fleet: seenFleet{unread: map[string]error{"kb": &logUnread{log: "kb", err: fmt.Errorf("ask: %w", jsapi.ErrLeaderless)}}},
			step: coord.RemovalMoves, want: removalNext{step: coord.RemovalMoves,
				waits: "whether another node has all of the company's data can't be told: no server that leads the log of kb answered"}},
		"nobody answers for the log of some of the data": {fleet: seenFleet{unread: map[string]error{"kb": &logUnread{log: "kb", err: context.DeadlineExceeded}}},
			step: coord.RemovalMoves, want: removalNext{step: coord.RemovalMoves,
				waits: "whether another node has all of the company's data can't be told: no server that leads the log of kb answered"}},
		"its row can't be read, and another has all of the data": {fleet: seenFleet{badRows: map[string]bool{goes: true},
			lacks: map[string][]string{"kb": {"node-a"}}}, step: coord.RemovalMoves, want: removalNext{step: coord.RemovalStops, deed: removalStops}},
		"its row can't be read, and no other has all of the data": {fleet: seenFleet{badRows: map[string]bool{goes: true},
			lacks: map[string][]string{"kb": {"node-a", "node-b"}}}, step: coord.RemovalMoves, gives: coord.RemovalLosses,
			want: removalNext{step: coord.RemovalMoves, waits: badRow + ", so upgrade node-a if a newer build runs there"}},
		"it is down with a row that can't be read, and another has all of the data": {fleet: seenFleet{badRows: map[string]bool{goes: false},
			silent: []string{goes}}, step: coord.RemovalMoves, want: removalNext{step: coord.RemovalLeaves, deed: removalLeaves}},
		"the same with a row that can't be read, once the broker counts it no more": {fleet: seenFleet{badRows: map[string]bool{goes: false}, silent: []string{goes},
			left: []string{goes}}, step: coord.RemovalLeaves, want: removalNext{step: coord.RemovalLeaves, deed: removalEvicts}},
		"it is down with a row that can't be read, and no other has all of the data": {fleet: seenFleet{badRows: map[string]bool{goes: false},
			silent: []string{goes}, lacks: map[string][]string{"kb": {"node-a", "node-b"}}}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalMoves, unless: coord.LosesCopies, waits: "node-c is down, and " + badRow + start}},
		"the same, without that": {fleet: seenFleet{badRows: map[string]bool{goes: false}, silent: []string{goes},
			lacks: map[string][]string{"kb": {"node-a", "node-b"}}}, step: coord.RemovalMoves, gives: []coord.RemovalLoss{coord.LosesCopies},
			want: removalNext{step: coord.RemovalLeaves, deed: removalLeaves}},
		"another that may have all of the data has a row that can't be read": {fleet: seenFleet{badRows: map[string]bool{"node-b": true},
			lacks: map[string][]string{"kb": {"node-a"}}}, step: coord.RemovalMoves, want: removalNext{step: coord.RemovalMoves,
			waits: "whether another node has all of the company's data can't be told: the position register's row of node-b can't be read, so " +
				"upgrade node-a if a newer build runs there"}},
		"the same of one that is down": {fleet: seenFleet{data: []string{"node-a", "node-b", goes, "node-d", "node-e"}, silent: []string{"node-b"},
			badRows: map[string]bool{"node-b": true}, lacks: map[string][]string{"kb": {"node-a", "node-d", "node-e"}}}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalMoves, waits: alone}},
		"another's row can't be read, and a third has all of the data": {fleet: seenFleet{badRows: map[string]bool{"node-b": true}}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalStops, deed: removalStops}},
		"the only one with a role that is needed": {fleet: onlyIngress, step: coord.RemovalMoves, gives: []coord.RemovalLoss{coord.LosesCopies},
			want: removalNext{step: coord.RemovalMoves, unless: coord.LosesRoles, waits: role}},
		"the last with a role, without it": {fleet: onlyIngress, step: coord.RemovalMoves, gives: []coord.RemovalLoss{coord.LosesRoles},
			want: removalNext{step: coord.RemovalStops, deed: removalStops}},
		"the last with a role, on its way down": {fleet: finishing, step: coord.RemovalStops, told: true,
			want: removalNext{step: coord.RemovalStops, unless: coord.LosesRoles, waits: role}},
		"the same, without it": {fleet: finishing, step: coord.RemovalStops, told: true, gives: []coord.RemovalLoss{coord.LosesRoles},
			want: removalNext{step: coord.RemovalStops, waits: "ceo still works there"}},
		"it is to start, and nobody says as what": {fleet: toStart, step: coord.RemovalMoves, want: removalNext{step: coord.RemovalStops, deed: removalStops}},
		"the last with another role since": {fleet: mailToo, step: coord.RemovalMoves, gives: []coord.RemovalLoss{coord.LosesRoles},
			want: removalNext{step: coord.RemovalMoves, unless: coord.LosesRoles, waits: `no other node that takes work has the role "mail": ` +
				"give another one that first, or remove node-c without it"}},
		"two that wait": {fleet: seenFleet{streams: []jetstream.FleetStream{{Name: "LOST", Unread: errors.New("no leader")}, small},
			servers: map[string]shortcopy.Member{"node-b": {Limit: 10, Stored: 9}}}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalMoves, copies: 1, waits: "LOST can't be read: no leader"}},
		"it has nothing": {step: coord.RemovalMoves, want: removalNext{step: coord.RemovalStops, deed: removalStops}},
		"its own presence hasn't landed": {fleet: seenFleet{data: []string{goes, "node-a", "node-b"}, unheld: []string{goes}}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalStops, deed: removalStops}},
		"it finishes its work": {fleet: seenFleet{away: finishes(goes, "ceo still works there.")}, step: coord.RemovalStops, told: true,
			want: removalNext{step: coord.RemovalStops, waits: "ceo still works there"}},
		"hurried since": {fleet: seenFleet{away: finishes(goes, "ceo still works there.")}, step: coord.RemovalStops, told: true, hurry: true,
			want: removalNext{step: coord.RemovalStops, deed: removalStops}},
		"told by a holder before this one": {fleet: seenFleet{away: finishes(goes, "ceo still works there.")}, step: coord.RemovalStops,
			want: removalNext{step: coord.RemovalStops, deed: removalStops}},
		"on its way down for a restart": {fleet: seenFleet{away: map[string]coord.NodeAway{goes: isAway(goes, coord.AwayDraining)}},
			step: coord.RemovalStops, told: true, want: removalNext{step: coord.RemovalStops, deed: removalStops}},
		"a copy lands on it while it finishes": {fleet: seenFleet{away: finishes(goes, "ceo still works there."), streams: []jetstream.FleetStream{small}},
			step: coord.RemovalStops, told: true,
			want: removalNext{step: coord.RemovalStops, copies: 1, deed: removalMoves, streams: []string{"SMALL"}, peer: raftpeer.IDOf(goes)}},
		"one that can't leave it as it finishes": {fleet: seenFleet{away: finishes(goes, "ceo still works there."),
			streams: []jetstream.FleetStream{small}, servers: map[string]shortcopy.Member{"node-b": {Limit: 10, Stored: 9}}},
			step: coord.RemovalStops, told: true, want: removalNext{step: coord.RemovalStops, copies: 1, waits: "SMALL can't leave it yet: node-b may " +
				"store 10 B, and one more copy would leave less than a tenth of that free: " + moreRoom}},
		"it goes, by its own judgement": {fleet: seenFleet{away: finishes(goes, ""), streams: []jetstream.FleetStream{{Name: "LOST", Unread: errors.New("no leader")}}},
			step: coord.RemovalLeaves, want: removalNext{step: coord.RemovalLeaves}},
		"it was to go, and a copy that lands on it holds it": {fleet: seenFleet{away: finishes(goes, "another server is still to be given its copy of 1 stream."),
			streams: []jetstream.FleetStream{small}}, step: coord.RemovalLeaves,
			want: removalNext{step: coord.RemovalLeaves, copies: 1, deed: removalMoves, streams: []string{"SMALL"}, peer: raftpeer.IDOf(goes)}},
		"down, which the broker hasn't seen": {fleet: seenFleet{silent: []string{goes}, unseen: []string{goes}}, step: coord.RemovalStops, told: true,
			want: removalNext{step: coord.RemovalStops}},
		"stopped, which the broker hasn't seen": {fleet: seenFleet{stopped: []string{goes}, unseen: []string{goes}}, step: coord.RemovalStops, told: true,
			want: removalNext{step: coord.RemovalStops}},
		"stopped just now, and its broker's server still answers": {fleet: seenFleet{stopped: []string{goes}, unseen: []string{goes}, hangs: []string{goes}},
			step: coord.RemovalStops, told: true, want: removalNext{step: coord.RemovalStops}},
		"it was out, and its broker alone runs": {fleet: seenFleet{hangs: []string{goes}, counted: map[string]int{goes: 0}},
			step: coord.RemovalOut, want: removalNext{step: coord.RemovalLeaves, waits: hangs}},
		"its engine can't run, which the broker hasn't seen": {fleet: seenFleet{fails: []string{goes}, unseen: []string{goes}}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalMoves}},
		"its engine starts once more": {fleet: seenFleet{tries: []string{goes}}, step: coord.RemovalMoves, want: removalNext{step: coord.RemovalMoves,
			waits: "node-c is starting once more after its engine failed, and goes once it has started or failed again"}},
		"its engine can't run": {fleet: seenFleet{fails: []string{goes}}, step: coord.RemovalMoves, want: removalNext{step: coord.RemovalLeaves, deed: removalLeaves}},
		"its engine can't run, with the only copy": {fleet: seenFleet{fails: []string{goes}, streams: []jetstream.FleetStream{small}}, step: coord.RemovalStops,
			want: removalNext{step: coord.RemovalMoves, unless: coord.LosesCopies, waits: "node-c is down, and nothing else has a copy of SMALL" + start}},
		"its broker alone runs, with a copy": {fleet: seenFleet{hangs: []string{goes}, streams: []jetstream.FleetStream{small}},
			step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalMoves, copies: 1, deed: removalMoves, streams: []string{"SMALL"}, peer: raftpeer.IDOf(goes)}},
		"its broker alone runs, with a copy that can't go": {fleet: seenFleet{hangs: []string{goes},
			streams: []jetstream.FleetStream{small}, servers: map[string]shortcopy.Member{"node-b": {Limit: 10, Stored: 9}}},
			step: coord.RemovalMoves, want: removalNext{step: coord.RemovalMoves, copies: 1, waits: hangs}},
		"down":                         {fleet: seenFleet{stopped: []string{goes}}, step: coord.RemovalStops, want: removalNext{step: coord.RemovalLeaves, deed: removalLeaves}},
		"down without anybody's order": {fleet: seenFleet{silent: []string{goes}}, step: coord.RemovalMoves, want: removalNext{step: coord.RemovalLeaves, deed: removalLeaves}},
		"down with the only copy": {fleet: seenFleet{silent: []string{goes}, streams: []jetstream.FleetStream{small}}, step: coord.RemovalStops,
			want: removalNext{step: coord.RemovalMoves, unless: coord.LosesCopies, waits: "node-c is down, and nothing else has a copy of SMALL" + start}},
		"down with the only copy, without it": {fleet: seenFleet{silent: []string{goes}, streams: []jetstream.FleetStream{small}}, step: coord.RemovalMoves,
			gives: []coord.RemovalLoss{coord.LosesCopies}, want: removalNext{step: coord.RemovalLeaves, deed: removalLeaves}},
		"the same, by the word for its roles": {fleet: seenFleet{silent: []string{goes}, streams: []jetstream.FleetStream{small}}, step: coord.RemovalMoves,
			gives: []coord.RemovalLoss{coord.LosesRoles},
			want:  removalNext{step: coord.RemovalMoves, unless: coord.LosesCopies, waits: "node-c is down, and nothing else has a copy of SMALL" + start}},
		"down with more than the record has room to name": {fleet: seenFleet{silent: []string{goes}, streams: []jetstream.FleetStream{keptOn("A", 1, goes),
			keptOn("B", 1, goes), keptOn("C", 1, goes), keptOn("D", 1, goes), keptOn("E", 1, goes)}}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalMoves, unless: coord.LosesCopies,
				waits: "node-c is down, and nothing else has a copy of A, B, C and 2 more" + start}},
		"down with the only copy, having run once more": {fleet: seenFleet{silent: []string{goes}, streams: []jetstream.FleetStream{small}}, step: coord.RemovalStops,
			again: true, want: removalNext{step: coord.RemovalMoves, unless: coord.LosesCopies, waits: "node-c is down, and nothing else has a copy of SMALL: " +
				"have it back, or remove it without that"}},
		"down with the only copy, made since it went": {fleet: seenFleet{stopped: []string{goes}, streams: []jetstream.FleetStream{small}}, step: coord.RemovalLeaves,
			want: removalNext{step: coord.RemovalLeaves, unless: coord.LosesCopies, waits: "node-c is down, and nothing else has a copy of SMALL: " +
				"have it back, or remove it without that"}},
		"down as it was given another's copy": {fleet: seenFleet{silent: []string{goes}, streams: []jetstream.FleetStream{
			goesFrom("node-b", goes, keptOn("A", 10, "node-b"))}}, step: coord.RemovalMoves, want: removalNext{step: coord.RemovalLeaves, deed: removalLeaves}},
		"down with one that nobody can read": {fleet: seenFleet{silent: []string{goes}, streams: []jetstream.FleetStream{{Name: "LOST", Unread: errors.New("no leader")}}},
			step: coord.RemovalStops, want: removalNext{step: coord.RemovalMoves, unless: coord.LosesCopies,
				waits: "node-c is down, and LOST can't be read, as if nothing else had a copy" + start}},
		"down by itself, with one that nobody can read yet and others had": {fleet: seenFleet{stopped: []string{goes}, streams: []jetstream.FleetStream{chosen}},
			step: coord.RemovalLeaves, want: removalNext{step: coord.RemovalLeaves, deed: removalLeaves}},
		"down without a word, with the same": {fleet: seenFleet{silent: []string{goes}, streams: []jetstream.FleetStream{chosen}},
			step: coord.RemovalStops, want: removalNext{step: coord.RemovalMoves, unless: coord.LosesCopies,
				waits: "node-c is down, and CHOSEN can't be read, as if nothing else had a copy" + start}},
		"down with one whose other copy may lack something": {fleet: seenFleet{silent: []string{goes}, streams: []jetstream.FleetStream{keptOn("TWO", 10, "node-a", goes)},
			copies: map[string]map[string]shortcopy.Copy{"TWO": {"node-a": {Last: 100}}}}, step: coord.RemovalStops,
			want: removalNext{step: coord.RemovalMoves, unless: coord.LosesCopies, waits: "node-c is down, and whether what it had of TWO is anywhere else can't be told: " +
				"node-a's copy isn't known to hold all that the others do, and could be the one that stays (which may not be known while node-c is away)" + start}},
		"down by itself, with the same": {fleet: seenFleet{stopped: []string{goes}, streams: []jetstream.FleetStream{keptOn("TWO", 10, "node-a", goes)},
			copies: map[string]map[string]shortcopy.Copy{"TWO": {"node-a": {Last: 100}}}}, step: coord.RemovalLeaves,
			want: removalNext{step: coord.RemovalLeaves, deed: removalLeaves}},
		"down with all of the data, which nobody else has": {fleet: seenFleet{silent: []string{goes}, left: []string{goes},
			lacks: map[string][]string{"kb": {"node-a", "node-b"}}}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalMoves, unless: coord.LosesCopies, waits: "node-c is down, and no other node that runs has all of the company's data" + start}},
		"down with that and the only copy": {fleet: seenFleet{silent: []string{goes}, streams: []jetstream.FleetStream{small},
			lacks: map[string][]string{"kb": {"node-a", "node-b"}}}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalMoves, unless: coord.LosesCopies, waits: "node-c is down, and nothing else has a copy of SMALL and no other node that " +
				"runs has all of the company's data" + start}},
		"down by itself, with all of the data": {fleet: seenFleet{stopped: []string{goes}, lacks: map[string][]string{"kb": {"node-a", "node-b"}}},
			step: coord.RemovalLeaves, want: removalNext{step: coord.RemovalLeaves, deed: removalLeaves}},
		"it had read more than the logs hold": {fleet: seenFleet{more: oneLog, asks: []string{goes}}, step: coord.RemovalMoves, gives: coord.RemovalLosses,
			want: removalNext{step: coord.RemovalMoves, waits: read + ": re-anchor that log on it, as `crewlet retention status` there says, or stop it and " +
				"remove it without that"}},
		"the same of two logs": {fleet: seenFleet{more: readOn("A up to record 1 of generation 0", "B up to record 2 of generation 0")}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalMoves, waits: "it had read A up to record 1 of generation 0 and B up to record 2 of generation 0, which those " +
				"logs don't hold: re-anchor those logs on it, as `crewlet retention status` there says, or stop it and remove it without that"}},
		"it asks, and names no record": {fleet: seenFleet{more: map[string]readMore{goes: {asks: []words.Said{"A"}}}}, step: coord.RemovalMoves,
			gives: coord.RemovalLosses, want: removalNext{step: coord.RemovalMoves, waits: "it asks what becomes of what it had read of A: re-anchor that " +
				"log on it, as `crewlet retention status` there says, or stop it and remove it without that"}},
		"it names one, and asks about others": {fleet: seenFleet{more: map[string]readMore{goes: {logs: oneLog[goes].logs, asks: []words.Said{"A", "B"}}}},
			step: coord.RemovalMoves, want: removalNext{step: coord.RemovalMoves, waits: read + ", and it asks what becomes of what it had read of A and B: " +
				"re-anchor those logs on it, as `crewlet retention status` there says, or stop it and remove it without that"}},
		"down, and it asked, and named no record": {fleet: seenFleet{silent: []string{goes}, more: map[string]readMore{goes: {asks: []words.Said{"A"}}}},
			step: coord.RemovalMoves, want: removalNext{step: coord.RemovalMoves, unless: coord.LosesCopies,
				waits: "node-c is down, and it asks what becomes of what it had read of A" + start}},
		"nobody can tell whether it had read more": {fleet: seenFleet{more: map[string]readMore{goes: {unread: errors.New("engine: no answer")}}}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalMoves, waits: "whether it had read more of a log than that holds can't be told: no answer"}},
		"another had read more than the logs hold": {fleet: seenFleet{more: map[string]readMore{"node-a": oneLog[goes]}}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalStops, deed: removalStops}},
		"the others serve nothing until somebody answers them": {fleet: seenFleet{lacks: map[string][]string{"kb": {"node-a", "node-b"}}, asks: []string{"node-a", "node-b"}},
			step: coord.RemovalMoves, want: removalNext{step: coord.RemovalMoves, waits: "no other node that runs has all of the company's data yet: node-a and " +
				"node-b had read more of a log than that holds, so re-anchor that log there first, as `crewlet retention status` there says"}},
		"one of the others does, and one that went before it": {fleet: seenFleet{data: []string{"node-a", "node-b", goes, "node-d"},
			lacks: map[string][]string{"kb": {"node-a", "node-b", "node-d"}}, asks: []string{"node-a", "node-d"}}, step: coord.RemovalMoves, went: []string{"node-d"},
			want: removalNext{step: coord.RemovalMoves, waits: "no other node that runs has all of the company's data yet: node-a had read more of a log " +
				"than that holds, so re-anchor that log there first, as `crewlet retention status` there says"}},
		"down, and had read more than the logs hold": {fleet: seenFleet{silent: []string{goes}, more: oneLog}, step: coord.RemovalMoves,
			gives: []coord.RemovalLoss{coord.LosesRoles}, want: removalNext{step: coord.RemovalMoves, unless: coord.LosesCopies, waits: "node-c is down, and " + read + start}},
		"the same, once the broker counts it no more": {fleet: seenFleet{silent: []string{goes}, left: []string{goes}, more: oneLog}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalMoves, unless: coord.LosesCopies, waits: "node-c is down, and " + read + start}},
		"down, and had read more, without that": {fleet: seenFleet{silent: []string{goes}, more: oneLog}, step: coord.RemovalMoves, gives: []coord.RemovalLoss{coord.LosesCopies},
			want: removalNext{step: coord.RemovalLeaves, deed: removalLeaves}},
		"down, and nobody can tell whether it had read more": {fleet: seenFleet{silent: []string{goes}, more: map[string]readMore{goes: {unread: errors.New("engine: no answer")}}},
			step: coord.RemovalMoves, want: removalNext{step: coord.RemovalMoves, unless: coord.LosesCopies,
				waits: "node-c is down, and whether it had read more of a log than that holds can't be told: no answer" + start}},
		"down by itself, and had read more": {fleet: seenFleet{stopped: []string{goes}, more: oneLog}, step: coord.RemovalLeaves,
			want: removalNext{step: coord.RemovalLeaves, deed: removalLeaves}},
		"down while the others are too few": {fleet: seenFleet{silent: []string{goes, "node-b"}}, step: coord.RemovalMoves,
			want: removalNext{step: coord.RemovalLeaves, deed: removalLeaves}},
		"the broker counts it no more": {fleet: seenFleet{stopped: []string{goes}, left: []string{goes}}, step: coord.RemovalLeaves,
			want: removalNext{step: coord.RemovalLeaves, deed: removalEvicts}},
		"the broker counts it no more, and nobody can read a stream": {fleet: seenFleet{stopped: []string{goes}, left: []string{goes},
			streams: []jetstream.FleetStream{{Name: "LOST", Unread: errors.New("no leader")}}}, step: coord.RemovalLeaves,
			want: removalNext{step: coord.RemovalLeaves, deed: removalEvicts}},
		"one log still counts it": {fleet: seenFleet{stopped: []string{goes}, left: []string{goes}, counted: map[string]int{goes: 1}}, step: coord.RemovalOut,
			want: removalNext{step: coord.RemovalLeaves, deed: removalEvicts}},
		"nothing counts it": {fleet: seenFleet{stopped: []string{goes}, left: []string{goes}, counted: map[string]int{goes: 0}}, step: coord.RemovalLeaves,
			want: removalNext{step: coord.RemovalOut}},
		"it was out, and runs": {fleet: seenFleet{counted: map[string]int{goes: 0}}, step: coord.RemovalOut,
			want: removalNext{step: coord.RemovalStops, deed: removalStops}},
		"it was out, and runs with the only copy of something": {fleet: seenFleet{streams: []jetstream.FleetStream{small}}, step: coord.RemovalOut,
			want: removalNext{step: coord.RemovalMoves, copies: 1, deed: removalMoves, streams: []string{"SMALL"}, peer: raftpeer.IDOf(goes)}},
		"it went, and runs again as the only one with the data": {fleet: seenFleet{lacks: map[string][]string{"kb": {"node-a", "node-b"}}},
			step: coord.RemovalLeaves, want: removalNext{step: coord.RemovalMoves, waits: alone}},
		"it was out, and starts": {fleet: seenFleet{away: map[string]coord.NodeAway{goes: starting}}, step: coord.RemovalOut,
			want: removalNext{step: coord.RemovalStops, deed: removalStops}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			is := coord.NodeRemoval{Node: goes, Step: tc.step, By: "ada", WithoutCopies: slices.Contains(tc.gives, coord.LosesCopies),
				StaysOut: tc.again || tc.step.Left()}
			if slices.Contains(tc.gives, coord.LosesRoles) {
				is.WithoutRoles = "ingress"
			}
			told := NodeOrder{}
			if tc.told {
				told = stops(is)
			}
			is.Now = tc.hurry
			seen := map[string]seenStream{}
			for i, s := range tc.fleet.streams {
				seen[s.Name] = seenStream{FleetStream: s, read: len(s.On) > 0, nearer: now.Add(-tc.nearer)}
				if s.Unread != nil { // Then that is all the broker says of it now.
					tc.fleet.streams[i] = jetstream.FleetStream{Name: s.Name, Unread: s.Unread}
				}
			}
			went := map[string]bool{goes: true}
			for _, node := range tc.went {
				went[node] = true
			}
			if got := tc.fleet.sight().of(goes, seen).next(is, told, went, now); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("next comes\n\t%+v, want\n\t%+v", got, tc.want)
			}
		})
	}
}

// ONE THAT COMES BACK IS STARTED BY WHAT STANDS IN FOR IT, AND COUNTED ONCE IT RUNS: a node on its way down is told to restart, one that
// nothing answers for has to be started where it runs, and the removal is over once the node runs and no log has it evicted. NOT BEFORE IT RUNS:
// where its engine has just ended nobody is there yet to take the start, and one that is on its way up may have found itself removed.
//
// Mutations: leave one alone that still goes down, or start it, or be done with it; tell it again once it says that it restarts; tell a node to
// start that nothing answers for, or answered for long ago; be done with one that doesn't run; have the logs count one that doesn't, whatever its
// broker's servers think; end it while a log has it evicted still; have somebody start one that can't run its engine; say of one that every log
// counts that it has to catch up.
func TestWhatComesNextForANodeThatComesBack(t *testing.T) {
	t.Parallel()
	const back = "node-c"
	evicted := map[string]int{back: 3}
	const caught = ": it is counted again once it has caught up with the others"
	starts, fails := removalNext{waits: "start node-c where it runs" + caught}, removalNext{waits: "node-c can't run its engine" + caught}
	startsOnly, failsOnly := removalNext{waits: "start node-c where it runs"}, removalNext{waits: "node-c can't run its engine"}
	for name, tc := range map[string]struct {
		fleet  seenFleet
		just   bool // whether nothing answers for it yet where it is stopped
		lapsed bool // whether nothing does any more
		want   removalNext
	}{
		"on its way down":             {fleet: seenFleet{away: finishes(back, "ceo still works there."), evicted: evicted}, want: removalNext{deed: removalRestarts}},
		"the same, never let go":      {fleet: seenFleet{away: finishes(back, "ceo still works there.")}, want: removalNext{deed: removalRestarts}},
		"on its way down to restart":  {fleet: seenFleet{away: map[string]coord.NodeAway{back: isAway(back, coord.AwayDraining)}}, want: removalNext{deed: removalDrops}},
		"down to restart":             {fleet: seenFleet{away: map[string]coord.NodeAway{back: isAway(back, coord.AwayGone)}}},
		"starting":                    {fleet: seenFleet{away: map[string]coord.NodeAway{back: isAway(back, coord.AwayStarting)}}},
		"down to restart, let go":     {fleet: seenFleet{away: map[string]coord.NodeAway{back: isAway(back, coord.AwayGone)}, evicted: evicted}, want: removalNext{deed: removalReadmits}},
		"the one that looks":          {fleet: seenFleet{data: []string{back, "node-a", "node-b"}, unheld: []string{back}}, want: removalNext{deed: removalDrops}},
		"stopped":                     {fleet: seenFleet{stopped: []string{back}, evicted: evicted}, want: removalNext{deed: removalStarts}},
		"stopped just now":            {fleet: seenFleet{stopped: []string{back}, evicted: evicted}, just: true},
		"stopped by what runs it":     {fleet: seenFleet{stopped: []string{back}, evicted: evicted}, just: true, lapsed: true, want: starts},
		"stopped, its machine too":    {fleet: seenFleet{stopped: []string{back}, evicted: evicted}, lapsed: true, want: starts},
		"stopped so, never let go":    {fleet: seenFleet{stopped: []string{back}}, lapsed: true, want: startsOnly},
		"down":                        {fleet: seenFleet{silent: []string{back}, evicted: evicted}, want: starts},
		"down, which nobody has seen": {fleet: seenFleet{silent: []string{back}, unseen: []string{back}, evicted: evicted}, want: starts},
		"its engine can't run":        {fleet: seenFleet{fails: []string{back}, evicted: evicted}, want: fails},
		"it starts once more":         {fleet: seenFleet{tries: []string{back}, evicted: evicted}, want: fails},
		"it can't run, never let go":  {fleet: seenFleet{fails: []string{back}}, want: failsOnly},
		"runs":                        {fleet: seenFleet{evicted: evicted}, want: removalNext{deed: removalReadmits}},
		"one log lacks it":            {fleet: seenFleet{evicted: map[string]int{back: 1}}, want: removalNext{deed: removalReadmits}},
		"every log counts it":         {want: removalNext{deed: removalDrops}},
		"it was never let go":         {fleet: seenFleet{silent: []string{back}}, want: startsOnly},
		"stopped, never let go":       {fleet: seenFleet{stopped: []string{back}}, want: removalNext{deed: removalStarts}},
		"just now, never let go":      {fleet: seenFleet{stopped: []string{back}}, just: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet := tc.fleet.sight()
			if entry, is := fleet.where.stopped[back]; is {
				if tc.just {
					entry.Boot = ""
				}
				if tc.lapsed {
					entry.Until = clockHere().DeadlineIn(-time.Minute)
				}
				fleet.where.stopped[back] = entry
			}
			tc.want.step = coord.RemovalReturns
			got := fleet.of(back, nil).next(coord.NodeRemoval{Node: back, Step: coord.RemovalReturns}, NodeOrder{}, map[string]bool{back: true}, time.Now())
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("next comes\n\t%+v, want\n\t%+v", got, tc.want)
			}
		})
	}
}

// WHAT THE NODE THAT LOOKS IS WITHOUT IS KNOWN OF IT whether or not its presence has landed, since it judges itself by what it sees here.
//
// Mutation: take it for one with all that the agents need.
func TestAFleetsSightKnowsWhatTheNodeThatLooksLacks(t *testing.T) {
	t.Parallel()
	e, _ := askedFleet(t)
	lacks := []placement.Thing{placement.ProgramThing.Named("codex")}
	e.lacks.latest.Store(&seatLacks{lacks: lacks})
	if fleet, err := e.fleetSight(t.Context()); err != nil || !slices.Equal(fleet.self.Lacks, lacks) {
		t.Errorf("it finds itself without %v (%v), want %v", fleet.self.Lacks, err, lacks)
	}
}

// A REMOVAL IS REFUSED AS IT IS ASKED WHERE THE OTHERS COULD NOT GO ON: the broker needs two servers at least and more than half of them
// running, and somebody has to be left who sees to it. WHAT ONLY THE NODE DOES OR HAS IS NAMED, and is given up by its own word alone, which
// is kept only where there is something to give up, beside what was given up before. Those that are to go before it count as gone, and one that
// somebody has back doesn't.
//
// Mutations: count the node itself as one that stays; count one that goes before it, or not one that comes back; let a loss go past what
// nothing could finish or undo, or past the other one; go past one without naming it, or naming only some of it; keep one that there isn't, or
// forget one that was given up before; refuse one that is down, or can't run its engine, for what it did, or say that it runs; know a role only of
// one that takes work; let one go by whose copies another goes, or keep one for its own sake; leave a warning out; name an agent that another node may run, that none may or that goes with another one, or none that the
// node's labels alone take, or by its placement alone or whatever a machine is without; name one as refused that another node is signed in for, or that none is and that waits for no node, or none that this one is signed in for or that waits for it; not know one that only a clock tells of; say nothing of what one had read whose row can't be read, or say that
// nobody knows where the row was read before; say that nobody sees to it where one may that was drained, is to go itself, or doesn't say what it
// does, or keep that quiet for one whose engine doesn't run.
func TestWhatRemovingANodeComesTo(t *testing.T) {
	t.Parallel()
	const goes = "node-c"
	four := []string{"node-a", "node-b", goes, "node-d"}
	record := func(node string, step coord.RemovalStep) coord.NodeRemoval {
		return coord.NodeRemoval{Node: node, Step: step}
	}
	const (
		few   = `Only node-a and node-b are left to keep the company's data then, and nothing can be changed while either is down.`
		steps = "Its own records are kept there alone, and can't be shown any more once it is gone: what its agents' turns did step by step, what " +
			"people did through it, when its schedules ran, and earlier versions of the company's settings that were saved there. What the turns " +
			"cost and what they changed stays. A backup made on it before keeps them."
		alone   = "One node would be left to keep the company's data, and it takes two at least: add another one first."
		refused = "No other node that takes work is signed in for writer: sign one in first, or the turns it takes without this one are refused."
		gitlet  = `No other node that takes work has the role "gitlet"`
	)
	onlyIt := map[string]map[string]string{goes: {"gpu": "yes", "zone": "eu"}, "node-a": {"zone": "eu"}, "node-b": {"gpu": "no"}}
	agents := []placement.Seat{
		{Handle: "anywhere"},
		{Handle: "bound", Placement: placement.SeatPlacement{Node: goes}},
		{Handle: "elsewhere", Placement: placement.SeatPlacement{Node: "node-b"}},
		{Handle: "labelled", Placement: placement.SeatPlacement{Labels: map[string]string{"gpu": "yes"}}},
		{Handle: "nowhere", Placement: placement.SeatPlacement{Node: "node-x"}},
		{Handle: "zoned", Placement: placement.SeatPlacement{Labels: map[string]string{"zone": "eu"}}}}
	// One of whose agents writes code, and another uses a tool and a sign-in, which it can do without.
	codex := []placement.Thing{placement.ProgramThing.Named("codex"), placement.ProgramThing.Named("npx"), placement.SignInThing.Named("plan")}
	withoutCodex := map[string][]placement.Thing{"node-a": codex, "node-b": codex, "node-d": codex}
	writes := workSignedBy(codex[2])
	writes.Tools = codex[1:2]
	coders := []placement.Seat{{Handle: "coder", Needs: workIn(codex[0])}, {Handle: "writer", Needs: writes}}
	var many []placement.Seat
	for i := range boundNamed + 2 {
		many = append(many, placement.Seat{Handle: fmt.Sprintf("agent%d", i+1), Placement: placement.SeatPlacement{Node: goes}})
	}
	only := func(names ...string) (streams []jetstream.FleetStream) {
		for _, name := range names {
			streams = append(streams, keptOn(name, 1, goes))
		}
		return streams
	}
	twoRoles := map[string][]placement.NodeRole{goes: {placement.RoleData, placement.RoleGitlet, placement.RoleMail},
		"node-a": {placement.RoleData, placement.RoleWorkers}, "node-b": {placement.RoleData}, "node-d": {placement.RoleData}}
	both := []placement.NodeRole{placement.RoleMail, placement.RoleGitlet}
	kbRead := map[string]readMore{goes: {logs: []words.Said{"KB up to record 90 of generation 1"}}}
	copyOut := copyDeclineReason(t.Context(), nodeRemovalsDecline, func(context.Context, ...string) (string, bool) { return "tracker", true }, nil)
	const outOfService = "node-a leaves it to another one, since its copy of the tracker log is out of service, and `crewlet retention status` " +
		"there says what to do"
	drained := seenFleet{data: four, roles: map[string][]placement.NodeRole{goes: {placement.RoleData, placement.RoleGitlet}},
		needed: []placement.NodeRole{placement.RoleGitlet}, away: map[string]coord.NodeAway{goes: isAway(goes, coord.AwayDrained)}}
	failing := drained
	failing.away, failing.tries = nil, []string{goes}
	for name, tc := range map[string]struct {
		fleet  seenFleet
		node   string // goes where it is ""
		all    []coord.NodeRemoval
		gives  []coord.RemovalLoss
		gave   string // the roles that were given up before
		seats  []placement.Seat
		lastOn []string // the agents that were on it last
		copies int
		bytes  uint64
		down   bool
		warns  []string
		up     coord.RemovalLoss // what goes on the record of gives
		roles  string            // which are given up then
		whys   []string
		unless coord.RemovalLoss // which loss would go past those
		err    error
	}{
		"one of four": {fleet: seenFleet{data: four}, warns: []string{steps}},
		"one of three, with copies": {fleet: seenFleet{streams: []jetstream.FleetStream{keptOn("A", 10, goes), keptOn("B", 30, "node-a", goes),
			keptOn("ALL", 5, fleetServers...)}}, copies: 2, bytes: 40,
			warns: []string{"1 stream goes on with one copy less until there is another server, since every other one has a copy already.", few, steps}},
		"one that has to wait first": {fleet: seenFleet{data: four, streams: []jetstream.FleetStream{keptOn("A", 10, goes)},
			servers: map[string]shortcopy.Member{"node-b": {Limit: 5, Reserved: 9}}}, copies: 1, bytes: 10,
			warns: []string{"It has to wait for something first: A can't leave it yet: node-b may store 5 B, less than the 9 B that its " +
				"streams may take together: " + moreRoom + ".", steps}},
		"one whose copy goes already": {fleet: seenFleet{data: four, streams: []jetstream.FleetStream{goesFrom(goes, "node-b", keptOn("A", 10, goes))}}, copies: 1, bytes: 10,
			warns: []string{steps}},
		"one that agents are bound to": {fleet: seenFleet{data: four, labels: onlyIt}, seats: agents, warns: []string{
			"No other node that takes work can run bound and labelled: give them another placement first, or another node what they need, " +
				"or they stop with this one.", steps}},
		"the same, after the other they may run on": {fleet: seenFleet{data: append(four, "node-e"), labels: onlyIt}, seats: agents,
			all: []coord.NodeRemoval{record("node-a", coord.RemovalMoves)}, warns: []string{"No other node that takes work can run bound, labelled " +
				"and zoned: give them another placement first, or another node what they need, or they stop with this one.", steps}},
		"the same, once it is down": {fleet: seenFleet{data: four, labels: onlyIt, stopped: []string{goes}}, seats: agents, down: true, warns: []string{
			"No other node that takes work can run bound: give it another placement first, or another node what it needs, or it stops " +
				"with this one.", steps}},
		"one whose machine alone has what its agents need": {fleet: seenFleet{data: four, without: withoutCodex}, seats: coders, warns: []string{
			"No other node that takes work can run coder: give it another placement first, or another node what it needs, or it stops " +
				"with this one.", refused, steps}},
		"the same, where none has it": {fleet: seenFleet{data: four, without: map[string][]placement.Thing{"node-a": codex, "node-b": codex, "node-d": codex, goes: codex}},
			seats: coders, lastOn: []string{"writer"}, warns: []string{steps}},
		"one that is down, which an agent waits for": {fleet: seenFleet{data: four, without: withoutCodex, stopped: []string{goes}}, seats: coders,
			lastOn: []string{"writer"}, down: true, warns: []string{refused, steps}},
		"the same, where it was on another": {fleet: seenFleet{data: four, without: withoutCodex, stopped: []string{goes}}, seats: coders,
			down: true, warns: []string{steps}},
		"the same, where another is signed in": {fleet: seenFleet{data: four, without: map[string][]placement.Thing{"node-a": codex, "node-b": codex},
			stopped: []string{goes}}, seats: coders, lastOn: []string{"writer"}, down: true, warns: []string{steps}},
		"the same, of the one that is asked": {node: "node-a", fleet: seenFleet{data: four, without: map[string][]placement.Thing{"node-a": codex, "node-b": codex, goes: codex,
			"node-d": codex}}, seats: coders, warns: []string{steps}},
		"one that more agents are bound to than are named": {fleet: seenFleet{data: four}, seats: many, warns: []string{"No other node that takes work can run " +
			"agent1, agent2, agent3, agent4, agent5, agent6, agent7, agent8, agent9, agent10, agent11, agent12, agent13, agent14, agent15, agent16, " +
			"agent17, agent18, agent19, agent20 and 2 more: give them another placement first, or another node what they need, or they " +
			"stop with this one.", steps}},
		"one of two":                 {fleet: seenFleet{data: []string{"node-a", goes}}, whys: []string{alone}},
		"one of two, whatever goes":  {fleet: seenFleet{data: []string{"node-a", goes}}, gives: coord.RemovalLosses, whys: []string{alone}},
		"one of three after another": {all: []coord.NodeRemoval{record("node-b", coord.RemovalMoves)}, whys: []string{alone}},
		"while another comes back":   {all: []coord.NodeRemoval{record("node-b", coord.RemovalReturns)}, warns: []string{few, steps}},
		"again, while it comes back": {fleet: seenFleet{data: []string{"node-a", goes}}, all: []coord.NodeRemoval{record(goes, coord.RemovalReturns)},
			whys: []string{alone}},
		"while another is down": {fleet: seenFleet{silent: []string{"node-b"}},
			whys: []string{`Too few of the broker's servers would run to decide anything without node-c while node-b is down: start it, or remove it first.`}},
		"one of four while another is down": {fleet: seenFleet{data: four, silent: []string{"node-b"}},
			whys: []string{`Too few of the broker's servers would run to decide anything without node-c while node-b is down: start it, or remove it first.`}},
		"one of three, by whose copies the others go": {fleet: seenFleet{needs: copiesNeeded{"node-a": 3, "node-b": 3, goes: 3}}, whys: []string{
			`Each stream would be kept in 2 copies, and "node-a" and "node-b" acknowledge a write before it is on the disk ` + "(`stream.sync`), which loses " +
				"nothing only while each stream is kept in at least 3 copies: add another node first, or take `stream.sync` out of their files."}},
		"one of three, by whose copies it alone goes": {fleet: seenFleet{needs: copiesNeeded{"node-a": 0, "node-b": 0, goes: 3}}, warns: []string{few, steps}},
		"one of three, where another hasn't said that": {fleet: seenFleet{needs: copiesNeeded{"node-a": 0, "node-b": copiesUnsaid, goes: copiesUnsaid}},
			warns: []string{few, `"node-b" hasn't said whether a write is on the disk there before it is acknowledged. ` + "Where it isn't (`stream.sync` is a " +
				"time), fewer than 3 copies of each stream can lose one, so look at that first.", steps}},
		"one of four, by three of whose copies another goes": {fleet: seenFleet{data: four, needs: copiesNeeded{"node-a": 3, "node-b": copiesUnsaid}},
			warns: []string{steps}},
		"the last that keeps data": {fleet: seenFleet{data: []string{"node-a", goes}, left: []string{goes},
			roles: map[string][]placement.NodeRole{"node-a": {placement.RoleSeats, placement.RoleWorkers}}},
			whys: []string{"No other node keeps the company's data."}},
		"the other that sees to it goes before it": {fleet: seenFleet{data: four, roles: map[string][]placement.NodeRole{
			"node-a": {placement.RoleData}, "node-d": {placement.RoleData}}}, all: []coord.NodeRemoval{record("node-b", coord.RemovalMoves)},
			whys: []string{`No other node that takes work has the role "workers", and one is needed to see to it.`}},
		"seen to by one whose presence hasn't landed": {fleet: seenFleet{unheld: []string{"node-a"},
			roles: map[string][]placement.NodeRole{"node-b": {placement.RoleData}}}, warns: []string{few, steps}},
		"the last that sees to it": {fleet: seenFleet{data: []string{goes, "node-a", "node-b"},
			roles: map[string][]placement.NodeRole{"node-a": {placement.RoleData}, "node-b": {placement.RoleData}}},
			whys: []string{`No other node that takes work has the role "workers", and one is needed to see to it.`}},
		"the last with a role that is needed": {fleet: seenFleet{data: four, roles: map[string][]placement.NodeRole{
			"node-b": {placement.RoleData, placement.RoleWorkers}, "node-d": {placement.RoleData}, goes: {placement.RoleData, placement.RoleGitlet}},
			needed: []placement.NodeRole{placement.RoleGitlet}}, unless: coord.LosesRoles, whys: []string{gitlet + "."}},
		"the same, by the word for its copies": {fleet: seenFleet{data: four, roles: map[string][]placement.NodeRole{goes: {placement.RoleData, placement.RoleGitlet}},
			needed: []placement.NodeRole{placement.RoleGitlet}}, gives: []coord.RemovalLoss{coord.LosesCopies}, unless: coord.LosesRoles, whys: []string{gitlet + "."}},
		"the last with a role, without it": {fleet: seenFleet{data: four, roles: map[string][]placement.NodeRole{goes: {placement.RoleData, placement.RoleGitlet}},
			needed: []placement.NodeRole{placement.RoleGitlet}}, gives: []coord.RemovalLoss{coord.LosesRoles}, up: coord.LosesRoles, roles: "gitlet",
			warns: []string{gitlet + ", and the company does without from then on.", steps}},
		"the last with a role, once it was drained": {fleet: drained, unless: coord.LosesRoles, whys: []string{gitlet + "."}},
		"the same, without it": {fleet: drained, gives: []coord.RemovalLoss{coord.LosesRoles}, up: coord.LosesRoles, roles: "gitlet",
			warns: []string{gitlet + ", and the company does without from then on.", steps}},
		"the last with a role, whose engine can't run": {fleet: failing, down: true, warns: []string{steps}},
		"without two roles": {fleet: seenFleet{data: four, roles: twoRoles, needed: both}, gives: []coord.RemovalLoss{coord.LosesRoles}, up: coord.LosesRoles,
			roles: "gitlet,mail", warns: []string{`No other node that takes work has the roles "gitlet" or "mail", and the company does without from then on.`, steps}},
		"without one, once another is given up": {fleet: seenFleet{data: four, roles: twoRoles, needed: both}, gave: "mail", gives: []coord.RemovalLoss{coord.LosesRoles},
			up: coord.LosesRoles, roles: "mail,gitlet", warns: []string{gitlet + ", and the company does without from then on.", steps}},
		"with one, once another is given up": {fleet: seenFleet{data: four, roles: twoRoles, needed: both}, gave: "mail", unless: coord.LosesRoles,
			whys: []string{gitlet + "."}},
		"without what is given up already": {fleet: seenFleet{data: four, roles: twoRoles, needed: both}, gave: "gitlet,mail",
			gives: []coord.RemovalLoss{coord.LosesRoles}, up: coord.LosesRoles, roles: "gitlet,mail", warns: []string{steps}},
		"without what others have": {fleet: seenFleet{data: four}, gives: coord.RemovalLosses, warns: []string{"No role is given up: the removal of node-c " +
			"doesn't wait for one.", "No copy is given up: node-c runs, and what only it has is given to the others first.", steps}},
		"asked of itself, with no presence yet": {fleet: seenFleet{data: []string{goes, "node-a", "node-b", "node-d"}, unheld: []string{goes},
			roles:  map[string][]placement.NodeRole{"node-a": {placement.RoleData, placement.RoleWorkers}, "node-b": {placement.RoleData}, "node-d": {placement.RoleData}},
			needed: []placement.NodeRole{placement.RoleIngress}}, unless: coord.LosesRoles, whys: []string{`No other node that takes work has the role "ingress".`}},
		"the only one with all of the data": {fleet: seenFleet{data: four, lacks: map[string][]string{"kb": {"node-a", "node-b", "node-d"}}},
			warns: []string{"It has to wait for something first: no other node that runs has all of the company's data.", steps}},
		"the same, with others for all that it does": {fleet: seenFleet{data: []string{goes, "node-a", "node-b", "node-d"}, unheld: []string{goes}}, warns: []string{steps}},
		"one that is down":                           {fleet: seenFleet{data: four, stopped: []string{goes}}, down: true, warns: []string{steps}},
		"one that the logs alone count":              {fleet: seenFleet{data: four, silent: []string{goes}, left: []string{goes}}, down: true, warns: []string{steps}},
		"one that the broker alone counts":           {fleet: seenFleet{data: four, silent: []string{goes}, rowless: []string{goes}}, down: true},
		"one that has written nothing yet":           {fleet: seenFleet{data: four, rowless: []string{goes}}, warns: []string{steps}},
		"one that had read more than a log holds": {fleet: seenFleet{data: four, more: kbRead}, warns: []string{"It has to wait for something first: it had read " +
			"KB up to record 90 of generation 1, which the log doesn't hold: re-anchor that log on it, as `crewlet retention status` there says, or stop it " +
			"and remove it without that.", steps}},
		"one that is down, and had read more than a log holds": {fleet: seenFleet{data: four, silent: []string{goes}, more: kbRead},
			whys: []string{`node-c is down, and it had read KB up to record 90 of generation 1, which the log doesn't hold.`}, unless: coord.LosesCopies},
		"the same, without that": {fleet: seenFleet{data: four, silent: []string{goes}, more: kbRead, stood: 90, report: time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)},
			gives: []coord.RemovalLoss{coord.LosesCopies}, up: coord.LosesCopies, down: true, warns: []string{
				"node-c is down, and it had read KB up to record 90 of generation 1, which the log doesn't hold.", "Whatever only node-c has is lost for good then.",
				"What it had read of the logs is known by its report of 2031-04-02T03:00:00Z: whatever it read after that and they don't hold is lost with it.", steps}},
		"the same, while it runs and asks": {fleet: seenFleet{data: four, more: kbRead}, gives: []coord.RemovalLoss{coord.LosesCopies}, warns: []string{
			"It has to wait for something first: it had read KB up to record 90 of generation 1, which the log doesn't hold: re-anchor that log on it, as " +
				"`crewlet retention status` there says, or stop it and remove it without that.", steps}},
		"one that is down, and whose row says nothing of what it had read": {fleet: seenFleet{data: four, silent: []string{goes},
			report: time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)}, down: true, warns: []string{steps}},
		"one that is down, while whoever sees to it asks": {fleet: seenFleet{data: four, silent: []string{goes}, asks: []string{"node-a", "node-b", "node-d"}},
			down: true, warns: []string{"Nobody sees to it yet: node-a, node-b and node-d had read more of a log than that holds. Re-anchor what one of them " +
				"asks about, as `crewlet retention status` there says, and it goes on.", steps}},
		"the same, where only one could see to it": {fleet: seenFleet{data: four, silent: []string{goes}, asks: []string{"node-a", "node-b"},
			roles: map[string][]placement.NodeRole{"node-b": {placement.RoleData}, "node-d": {placement.RoleData}}}, down: true,
			warns: []string{"Nobody sees to it yet: node-a had read more of a log than that holds. Re-anchor what it asks about, as `crewlet retention status` " +
				"there says, and it goes on.", steps}},
		"one that is down, while one of the others asks": {fleet: seenFleet{data: four, silent: []string{goes}, asks: []string{"node-a", "node-b"}},
			down: true, warns: []string{steps}},
		"one that is down, while the only one that could see to it leaves it": {fleet: seenFleet{data: four, silent: []string{goes}, leaves: copyOut,
			roles: map[string][]placement.NodeRole{"node-b": {placement.RoleData}, "node-d": {placement.RoleData}}}, down: true,
			warns: []string{"Nobody sees to it yet: " + outOfService + ".", steps}},
		"the same, where the others ask": {fleet: seenFleet{data: four, silent: []string{goes}, leaves: copyOut, asks: []string{"node-b", "node-d"}},
			down: true, warns: []string{"Nobody sees to it yet: " + outOfService + ".", steps}},
		"the same, where of another one it isn't known": {fleet: seenFleet{data: four, silent: []string{goes}, leaves: copyOut, asks: []string{"node-b"}},
			down: true, warns: []string{"Whether anybody sees to it can't be told yet: " + outOfService + ". Unless another one takes it, `crewlet fleet " +
				"removals` says so within a few minutes.", steps}},
		"the same, where another one that was drained may": {fleet: seenFleet{data: four, silent: []string{goes}, leaves: copyOut,
			roles: map[string][]placement.NodeRole{"node-b": {placement.RoleData}}, away: map[string]coord.NodeAway{"node-d": isAway("node-d", coord.AwayDrained)}},
			down: true, warns: []string{"Whether anybody sees to it can't be told yet: " + outOfService + ". Unless another one takes it, `crewlet fleet " +
				"removals` says so within a few minutes.", steps}},
		"the same, where one that is to go itself may": {fleet: seenFleet{data: append(slices.Clone(four), "node-e"), silent: []string{goes}, leaves: copyOut,
			roles: map[string][]placement.NodeRole{"node-b": {placement.RoleData}, "node-e": {placement.RoleData}}},
			all: []coord.NodeRemoval{record("node-d", coord.RemovalMoves)}, down: true, warns: []string{"Whether anybody sees to it can't be told yet: " +
				outOfService + ". Unless another one takes it, `crewlet fleet removals` says so within a few minutes.", steps}},
		"the same, where a drained one doesn't say what it does": {fleet: seenFleet{data: four, silent: []string{goes}, leaves: copyOut, untold: []string{"node-d"},
			roles: map[string][]placement.NodeRole{"node-b": {placement.RoleData}}, away: map[string]coord.NodeAway{"node-d": isAway("node-d", coord.AwayDrained)}},
			down: true, warns: []string{"Whether anybody sees to it can't be told yet: " + outOfService + ". Unless another one takes it, `crewlet fleet " +
				"removals` says so within a few minutes.", steps}},
		"the same, where the engine of another one can't run": {fleet: seenFleet{data: append(slices.Clone(four), "node-e"), silent: []string{goes}, leaves: copyOut,
			roles: map[string][]placement.NodeRole{"node-b": {placement.RoleData}, "node-e": {placement.RoleData}}, fails: []string{"node-d"}},
			down: true, warns: []string{"Nobody sees to it yet: " + outOfService + ".", steps}},
		"one that runs, while the one that is asked leaves it": {fleet: seenFleet{data: four, leaves: copyOut}, warns: []string{steps}},
		"one that runs, while the others ask":                  {fleet: seenFleet{data: four, asks: []string{"node-a", "node-b", "node-d"}}, warns: []string{steps}},
		"one that is down, and last said what it had read in a row that can't be read any more": {fleet: seenFleet{data: four, silent: []string{goes},
			badRows: map[string]bool{goes: true}, stood: 90, report: time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)}, down: true,
			warns: []string{"What it had read of the logs is known by its report of 2031-04-02T03:00:00Z: whatever it read after that and they don't " +
				"hold is lost with it.", steps}},
		"one that is down, and last said that it had read nothing": {fleet: seenFleet{data: four, silent: []string{goes},
			badRows: map[string]bool{goes: true}}, down: true, warns: []string{steps}},
		"one that is down, whose row was never read": {fleet: seenFleet{data: four, silent: []string{goes}, badRows: map[string]bool{goes: false}},
			down: true, warns: []string{"Whether it had read anything that the logs don't hold can't be told, since its row in the position register " +
				"can't be read: whatever that is is lost with it.", steps}},
		"one that runs with such a row":              {fleet: seenFleet{data: four, badRows: map[string]bool{goes: false}}, warns: []string{steps}},
		"one that runs says itself what it had read": {fleet: seenFleet{data: four, stood: 90, report: time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)}, warns: []string{steps}},
		"one that is down with the only copy": {fleet: seenFleet{data: four, silent: []string{goes}, streams: []jetstream.FleetStream{keptOn("A", 10, goes)}},
			whys: []string{`node-c is down, and nothing else has a copy of A.`}, unless: coord.LosesCopies},
		"one that is down with more than the record names": {fleet: seenFleet{data: four, silent: []string{goes}, streams: only("A", "B", "C", "D", "E")},
			whys: []string{`node-c is down, and nothing else has a copy of A, B, C, D and E.`}, unless: coord.LosesCopies},
		"one whose engine can't run, with the only copy": {fleet: seenFleet{data: four, fails: []string{goes}, streams: only("A")},
			whys: []string{`node-c is down, and nothing else has a copy of A.`}, unless: coord.LosesCopies},
		"one whose engine can't run": {fleet: seenFleet{data: four, fails: []string{goes}}, down: true, warns: []string{steps}},
		"the same, by the word for its roles": {fleet: seenFleet{data: four, silent: []string{goes}, streams: []jetstream.FleetStream{keptOn("A", 10, goes)}},
			gives: []coord.RemovalLoss{coord.LosesRoles}, whys: []string{`node-c is down, and nothing else has a copy of A.`}, unless: coord.LosesCopies},
		"down with the only copy, without it": {fleet: seenFleet{data: four, silent: []string{goes}, streams: []jetstream.FleetStream{keptOn("A", 10, goes)},
			lacks: map[string][]string{"kb": {"node-a", "node-b", "node-d"}}}, gives: []coord.RemovalLoss{coord.LosesCopies}, up: coord.LosesCopies, down: true,
			warns: []string{"node-c is down, and nothing else has a copy of A.", "node-c is down, and no other node that runs has all of the company's data.",
				"Whatever only node-c has is lost for good then.", steps}},
		"one that is down, without what others have": {fleet: seenFleet{data: four, silent: []string{goes}}, gives: coord.RemovalLosses, down: true,
			warns: []string{"No role is given up: the removal of node-c doesn't wait for one.", "No copy is given up: the others have all that node-c has.", steps}},
		"the same, which the broker hasn't seen": {fleet: seenFleet{data: four, silent: []string{goes}, unseen: []string{goes}},
			gives: []coord.RemovalLoss{coord.LosesCopies}, down: true, warns: []string{"No copy is given up: the broker's servers take some minutes to see " +
				"that node-c is down, and only then can anybody say what is lost with it.", steps}},
		"one whose broker alone runs, without what others have": {fleet: seenFleet{data: four, hangs: []string{goes}},
			gives: []coord.RemovalLoss{coord.LosesCopies}, down: true, warns: []string{"No copy is given up: node-c runs, and what only it has is given to " +
				"the others first.", steps}},
		"one that only ran seats":       {fleet: seenFleet{seats: []string{"node-s"}, stopped: []string{"node-s"}}, node: "node-s", down: true},
		"one that ran seats, and died":  {fleet: seenFleet{heardOf: []string{"node-s"}}, node: "node-s", down: true},
		"one that only runs seats":      {fleet: seenFleet{seats: []string{"node-s"}}, node: "node-s", warns: []string{}},
		"one that nobody ever heard of": {node: "node-x", err: ErrNodeUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			node := goes
			if tc.node != "" {
				node = tc.node
			}
			ask := NodeRemovalAsk{Node: node, WithoutRoles: slices.Contains(tc.gives, coord.LosesRoles), WithoutCopies: slices.Contains(tc.gives, coord.LosesCopies)}
			seen := tc.fleet.sight().of(node, nil)
			seen.lastOn = map[string]bool{}
			for _, agent := range tc.lastOn {
				seen.lastOn[agent] = true
			}
			said, is, err := seen.judged(tc.all, coord.NodeRemoval{Node: node, Step: coord.RemovalMoves, WithoutRoles: tc.gave}, ask, tc.seats, time.Now())
			if tc.whys != nil {
				tc.err = &RemovalRefused{Node: node, Whys: tc.whys, Unless: tc.unless}
			}
			if !reflect.DeepEqual(err, tc.err) {
				t.Fatalf("it is judged %+v (%v), want %v", said, err, tc.err)
			}
			if err != nil {
				return
			}
			if said.Removal.Copies != tc.copies || said.Bytes != tc.bytes || said.Runs == tc.down || !slices.Equal(said.Warnings, tc.warns) {
				t.Errorf("it comes to %d copies of %d bytes, runs: %v, and is warned of %q, want %d, %d, %v and %q", said.Removal.Copies, said.Bytes,
					said.Runs, said.Warnings, tc.copies, tc.bytes, !tc.down, tc.warns)
			}
			if said.Removal.WithoutRoles != (tc.up == coord.LosesRoles) || said.Removal.WithoutCopies != (tc.up == coord.LosesCopies) {
				t.Errorf("without its roles: %v, without its copies: %v, want only %q", said.Removal.WithoutRoles, said.Removal.WithoutCopies, tc.up)
			}
			if is.WithoutRoles != tc.roles || is.WithoutCopies != said.Removal.WithoutCopies || is.Copies != tc.copies {
				t.Errorf("the record gives up the roles %q, want %q: %+v", is.WithoutRoles, tc.roles, is)
			}
		})
	}
}
